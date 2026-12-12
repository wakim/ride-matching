package activities

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/valkey-io/valkey-go"
	"go.temporal.io/sdk/temporal"

	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/outbox"
	"ridematching/internal/platform/valkeyx"
)

// Non-retryable error types: ride.ErrTypeDriverTaken ("ErrDriverTaken"), ride.ErrTypeFenceLost
// ("ErrFenceLost") and ride.ErrTypeInvalidState ("ErrInvalidState", impossible transition in the database;
// temporal.md, CHANGES.md C07), all from internal/contracts/ride.

type Config struct {
	LockTTL      time.Duration // LOCK_TTL_MS (30 s)
	DriverStale  time.Duration // DRIVER_STALE_S (30 s)
	WriteTimeout time.Duration // 5 s: ReserveDriver write timeout after a debug pause
}

type Clock interface{ Now() time.Time }
type RealClock struct{}

func (RealClock) Now() time.Time { return time.Now() }

// PauseGate: Wait blocks while debug:pause_until_ms (Valkey) is in the future and returns true
// if it blocked. Only ReserveDriver calls it (between the lock and the UPDATE; temporal.md#debug-pause).
// Implemented by *Gate (pause.go).
type PauseGate interface {
	Wait(ctx context.Context) (waited bool)
}

type Metrics struct {
	LockDenied    prometheus.Counter       // rm_worker_lock_denied_total
	LockErrors    prometheus.Counter       // rm_worker_lock_errors_total
	FenceLost     prometheus.Counter       // rm_worker_fence_lost_total
	FencedNoop    *prometheus.CounterVec   // rm_worker_fenced_noop_total{activity}
	Offers        *prometheus.CounterVec   // rm_worker_offers_total{result}
	Reserve       *prometheus.CounterVec   // rm_worker_reserve_total{result}
	Idempotent    *prometheus.CounterVec   // rm_worker_activity_idempotent_total{activity}
	InvalidState  *prometheus.CounterVec   // rm_worker_invalid_state_total{activity}
	Candidates    prometheus.Histogram     // rm_worker_candidates
	MatchingSec   *prometheus.HistogramVec // rm_ride_matching_seconds{result}
	PauseActive   prometheus.Gauge         // rm_worker_pause_active (ReserveDriver stopped at the pause point in this pod)
	PauseBlocked  prometheus.Counter       // rm_worker_pause_blocked_total (ReserveDriver that stopped at the pause point)
	RidesFinished *prometheus.CounterVec   // rm_rides_finished_total{status}
	FareCents     prometheus.Histogram     // rm_ride_fare_cents
	Payments      prometheus.Counter       // rm_payments_captured_total
}

// NewMetrics registers everything in reg (the worker wraps reg with the service label).
// Buckets: Candidates 0,1,2,3,5,10; MatchingSec 1,2,5,10,20,30,60,120,300;
// FareCents 500,1000,1500,2000,3000,5000,8000,12000.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		LockDenied: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_worker_lock_denied_total", Help: "Driver lock held by another ride.",
		}),
		LockErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_worker_lock_errors_total", Help: "Valkey lock or release errors (fail-open).",
		}),
		FenceLost: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_worker_fence_lost_total", Help: "ConfirmRide writes that affected 0 rows.",
		}),
		FencedNoop: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_worker_fenced_noop_total", Help: "Fence-conditioned releases that affected 0 rows.",
		}, []string{"activity"}),
		Offers: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_worker_offers_total", Help: "Offer outcomes.",
		}, []string{"result"}),
		Reserve: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_worker_reserve_total", Help: "ReserveDriver outcomes.",
		}, []string{"result"}),
		Idempotent: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_worker_activity_idempotent_total", Help: "Activities whose effect was already applied.",
		}, []string{"activity"}),
		InvalidState: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_worker_invalid_state_total", Help: "Impossible database transitions found by an activity.",
		}, []string{"activity"}),
		Candidates: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "rm_worker_candidates", Help: "Number of candidates returned by FindCandidates.",
			Buckets: []float64{0, 1, 2, 3, 5, 10},
		}),
		MatchingSec: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "rm_ride_matching_seconds", Help: "Time from ride creation to a matching outcome.",
			Buckets: []float64{1, 2, 5, 10, 20, 30, 60, 120, 300},
		}, []string{"result"}),
		PauseActive: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "rm_worker_pause_active", Help: "ReserveDriver attempts stopped at the debug pause point in this pod.",
		}),
		PauseBlocked: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_worker_pause_blocked_total", Help: "ReserveDriver attempts stopped at the debug pause point.",
		}),
		RidesFinished: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_rides_finished_total", Help: "Finished rides by final status.",
		}, []string{"status"}),
		FareCents: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "rm_ride_fare_cents", Help: "Fare charged per completed ride, in cents.",
			Buckets: []float64{500, 1000, 1500, 2000, 3000, 5000, 8000, 12000},
		}),
		Payments: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_payments_captured_total", Help: "Mock payments captured.",
		}),
	}
	reg.MustRegister(
		m.LockDenied, m.LockErrors, m.FenceLost, m.FencedNoop, m.Offers, m.Reserve,
		m.Idempotent, m.InvalidState, m.Candidates, m.MatchingSec, m.PauseActive,
		m.PauseBlocked, m.RidesFinished, m.FareCents, m.Payments,
	)
	return m
}

type Activities struct {
	DB     *pgxpool.Pool
	Valkey valkey.Client
	Clock  Clock
	Pause  PauseGate
	Cfg    Config
	Log    *slog.Logger
	M      *Metrics
}

func New(db *pgxpool.Pool, vk valkey.Client, clock Clock, pause PauseGate, cfg Config,
	log *slog.Logger, m *Metrics) *Activities {
	if cfg.WriteTimeout == 0 {
		cfg.WriteTimeout = 5 * time.Second
	}
	return &Activities{DB: db, Valkey: vk, Clock: clock, Pause: pause, Cfg: cfg, Log: log, M: m}
}

func (a *Activities) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, a.DB, fn)
}

// emit increments rides.version and inserts the event into the outbox with that version (same transaction).
func (a *Activities) emit(ctx context.Context, tx pgx.Tx, rideID, typ string, payload any) (int, error) {
	var v int
	if err := tx.QueryRow(ctx,
		`UPDATE rides SET version = version + 1, updated_at = now() WHERE id = $1 RETURNING version`,
		rideID).Scan(&v); err != nil {
		return 0, fmt.Errorf("bump version %s: %w", rideID, err)
	}
	return v, a.insertEvent(ctx, tx, rideID, typ, v, payload)
}

// insertEvent writes the envelope with the already-known version (used directly only by CreateRide, version=1).
func (a *Activities) insertEvent(ctx context.Context, tx pgx.Tx, rideID, typ string, version int, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", typ, err)
	}
	// F02's outbox.Insert also returns the created_at stored by Postgres; the
	// stable block only needs the error here (occurred_at comes from the outbox).
	_, err = outbox.Insert(ctx, tx, events.Envelope{
		EventID: uuid.NewString(), Type: events.EventType(typ), RideID: rideID, Version: version,
		OccurredAt: a.Clock.Now().UTC(), Payload: raw, // adjust to the exact types from F02
	})
	return err
}

// lockKey delegates to the key builder from F02 (valkey.md).
func lockKey(driverID int) string { return valkeyx.KeyDriverLock(driverID) }

// source of release_lock.lua exported by valkeyx (F02); EVALSHA with fallback to EVAL.
// F02 embeds the script as a file (valkeyx/scripts/release_lock.lua) instead of
// exporting its source, so the literal is mirrored here to keep the stable
// valkey.NewLuaScript shape of this block. Keep both copies in sync.
const releaseLockLua = `-- KEYS[1] = lock:driver:{id}, ARGV[1] = ride_id
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('DEL', KEYS[1])
end
return 0`

var releaseLockScript = valkey.NewLuaScript(releaseLockLua)

// releaseLock is best effort: an error only generates a log and a metric (Valkey is not the source of truth).
func (a *Activities) releaseLock(ctx context.Context, driverID int, rideID string) {
	err := releaseLockScript.Exec(ctx, a.Valkey, []string{lockKey(driverID)}, []string{rideID}).Error()
	if err != nil {
		a.M.LockErrors.Inc()
		a.Log.WarnContext(ctx, "release lock", "driver_id", driverID, "ride_id", rideID, "err", err)
	}
}

func nonRetryable(typ, msg string) error {
	return temporal.NewNonRetryableApplicationError(msg, typ, nil)
}
