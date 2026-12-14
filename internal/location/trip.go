package location

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	pgxv5 "github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/valkey-io/valkey-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"ridematching/internal/contracts/events"
	"ridematching/internal/contracts/ride"
	"ridematching/internal/platform/httpx"
	rmpgx "ridematching/internal/platform/pgx"
	"ridematching/internal/platform/temporalx"
	"ridematching/internal/platform/valkeyx"
)

const (
	tripTTL            = 6 * time.Hour
	updateTimeout      = 10 * time.Second
	updateRetryInitial = 200 * time.Millisecond
	updateRetryMax     = 5 * time.Second
	retryLogInterval   = time.Second
)

// TripProcessor implements TripHandler: it applies driver positions on a ride to trip:{ride_id} and sends
// the arrived/complete Updates to the workflow. It is safe for concurrent
// calls: B02 gives each partition its own call, and the only shared state is
// the (concurrency-safe) Valkey/Temporal/Postgres clients and the metrics.
type TripProcessor struct {
	vk      valkey.Client
	scripts *valkeyx.Scripts
	rides   RideStore
	updater RideUpdater
	cfg     TripConfig
	m       *tripMetrics
	log     *slog.Logger

	// closer is set by NewTripHandlerFromDeps; Processor.Run calls Close().
	closer func() error

	lastRetryLog atomic.Int64
}

var (
	_ TripHandler = (*TripProcessor)(nil)
	_ io.Closer   = (*TripProcessor)(nil)
)

// NewTripHandler wires a handler to already-created dependencies. The Lua
// scripts are embedded by valkeyx and loaded (SCRIPT LOAD) here, at startup;
// execution uses EVALSHA with EVAL fallback.
func NewTripHandler(vk valkey.Client, rides RideStore, updater RideUpdater, cfg TripConfig, m *tripMetrics, log *slog.Logger) (*TripProcessor, error) {
	if vk == nil {
		return nil, errors.New("location: nil valkey client")
	}
	if rides == nil {
		return nil, errors.New("location: nil ride store")
	}
	if updater == nil {
		return nil, errors.New("location: nil ride updater")
	}
	if m == nil {
		m = newTripMetrics(prometheus.NewRegistry())
	}
	if log == nil {
		log = slog.Default()
	}
	scripts, err := valkeyx.LoadScripts(context.Background(), vk)
	if err != nil {
		return nil, fmt.Errorf("location: load scripts: %w", err)
	}
	return &TripProcessor{
		vk:      vk,
		scripts: scripts,
		rides:   rides,
		updater: updater,
		cfg:     cfg,
		m:       m,
		log:     log,
	}, nil
}

// NewTripHandlerFromDeps is the constructor used by main's marked line. It
// creates the Postgres pool and the Temporal client, registers readiness
// checks and builds the handler. Close() (called by Processor.Run) releases
// both clients.
func NewTripHandlerFromDeps(d TripDeps) (TripHandler, error) {
	ctx := context.Background()

	cfg, err := LoadTripConfig()
	if err != nil {
		return nil, fmt.Errorf("processor: trip config: %w", err)
	}

	pg, err := rmpgx.NewPool(ctx, d.Common.PGDSN)
	if err != nil {
		return nil, fmt.Errorf("processor: postgres: %w", err)
	}
	if d.Admin != nil {
		d.Admin.AddCheck(httpx.Check{
			Name: "postgres",
			Fn:   func(ctx context.Context) error { return rmpgx.Ping(ctx, pg) },
		})
	}

	tc, err := temporalx.Dial(ctx, d.Common, d.Log)
	if err != nil {
		pg.Close()
		return nil, fmt.Errorf("processor: temporal: %w", err)
	}
	if d.Admin != nil {
		d.Admin.AddCheck(httpx.Check{
			Name: "temporal",
			Fn:   func(ctx context.Context) error { return temporalx.Ping(ctx, tc) },
		})
	}

	h, err := NewTripHandler(d.Valkey, NewPGRideStore(pg), NewTemporalUpdater(tc), cfg, newTripMetrics(d.Registerer), d.Log)
	if err != nil {
		tc.Close()
		pg.Close()
		return nil, err
	}
	h.closer = func() error {
		tc.Close()
		pg.Close()
		return nil
	}
	return h, nil
}

// Close releases the clients created by NewTripHandlerFromDeps.
func (h *TripProcessor) Close() error {
	if h.closer == nil {
		return nil
	}
	return h.closer()
}

// HandleTrip processes the driver items of one partition sequentially, in
// offset order. B02 has already filtered kind=driver (C14); the kind check is
// only defensive. Returning an error means a transient infrastructure failure
// and makes B02 reprocess the whole partition batch.
func (h *TripProcessor) HandleTrip(ctx context.Context, _ int32, items []TripItem) error {
	for _, item := range items {
		it := item.Location
		if it.Kind != events.KindDriver {
			h.m.Items.WithLabelValues("passenger_ignored").Inc()
			continue
		}
		h.m.Items.WithLabelValues("applied").Inc()
		parent := item.TraceCtx
		if parent == nil {
			parent = ctx
		}
		if err := h.applyOne(parent, it); err != nil {
			return err
		}
	}
	return nil
}

// applyOne applies one driver position to trip:{ride_id}. Its
// processor.trip.apply span is created lazily, only when the item does
// meaningful work: a script, init or confirm error, a trip initialization or
// phase transition, or a geofence confirmation (code 1/2, which may send an
// Update). Plain per-tick positions (code 0/-1; the volume is bounded to
// driver items with ride_id, i.e. active rides) produce no span, leaving the
// batch span as their trace; this is acceptable at study scale. When emitted,
// the span is parented to the record's extracted trace context and backdated
// to the start of the item with explicit timestamps.
func (h *TripProcessor) applyOne(ctx context.Context, it events.LocationItem) (retErr error) {
	start := time.Now()
	attrs := applySpanAttrs(it)
	var span trace.Span
	var spanCtx context.Context
	startSpan := func() context.Context {
		if span == nil {
			_, span = otel.Tracer("ridematching/internal/location").Start(
				ctx, "processor.trip.apply",
				trace.WithTimestamp(start),
				trace.WithAttributes(attrs...),
			)
			spanCtx = trace.ContextWithSpan(ctx, span)
		}
		return spanCtx
	}
	defer func() {
		if span == nil {
			return
		}
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, retErr.Error())
		}
		span.End(trace.WithTimestamp(time.Now()))
	}()

	key := valkeyx.KeyTrip(it.RideID)
	res, err := h.runScript(ctx, key, it)
	if err != nil {
		startSpan()
		return err
	}

	initialized := false
	if res.code == -2 {
		done, err := h.initTrip(ctx, key, it)
		if err != nil {
			startSpan()
			return err
		}
		if !done {
			return nil // invalid ride or stale redelivery: ignore the item
		}
		initialized = true
		res, err = h.runScript(ctx, key, it)
		if err != nil {
			startSpan()
			return err
		}
		if res.code == -2 {
			startSpan()
			h.log.ErrorContext(ctx, "trip: init did not take", "ride_id", it.RideID)
			h.m.Init.WithLabelValues("failed", string(it.Phase)).Inc()
			return nil
		}
	}

	switch res.code {
	case -1, 0:
		if initialized {
			startSpan()
		}
		return nil
	case 1:
		if err := h.confirm(startSpan(), it, ride.UpdateArrived, res); err != nil {
			return err
		}
		return nil
	case 2:
		if err := h.confirm(startSpan(), it, ride.UpdateComplete, res); err != nil {
			return err
		}
		return nil
	default:
		startSpan()
		h.log.WarnContext(ctx, "trip: unexpected script code", "ride_id", it.RideID, "code", res.code)
		return nil
	}
}

func applySpanAttrs(it events.LocationItem) []attribute.KeyValue {
	_, driverID, _ := events.ParseEntityID(it.EntityID)
	attrs := []attribute.KeyValue{
		attribute.String("ride_id", it.RideID),
		attribute.String("phase", string(it.Phase)),
		attribute.Int64("seq", it.Seq),
	}
	if driverID > 0 {
		attrs = append(attrs, attribute.Int("driver_id", driverID))
	}
	return attrs
}

// initTrip handles code -2: fetch the ride's target from Postgres and create
// the hash. It does not delete *_acked. last_* are cleared so the first
// position of a phase adds no distance (C15). No seq guard is needed here:
// the script already rejected late positions before returning -2.
func (h *TripProcessor) initTrip(ctx context.Context, key string, it events.LocationItem) (bool, error) {
	b := h.vk.B()

	current, err := stringOrEmpty(h.vk.Do(ctx, b.Hget().Key(key).Field(valkeyx.TripPhase).Build()))
	if err != nil {
		return false, fmt.Errorf("trip: read phase: %w", err)
	}

	row, err := h.rides.Load(ctx, it.RideID)
	if err != nil {
		if errors.Is(err, pgxv5.ErrNoRows) {
			h.m.Init.WithLabelValues("ride_not_found", string(it.Phase)).Inc()
			return false, nil
		}
		return false, err // transient connection error
	}

	_, driverID, perr := events.ParseEntityID(it.EntityID)
	if perr != nil || row.DriverID == nil || *row.DriverID != driverID {
		h.m.Init.WithLabelValues("driver_mismatch", string(it.Phase)).Inc()
		h.log.WarnContext(ctx, "trip: driver mismatch", "ride_id", it.RideID, "entity_id", it.EntityID)
		return false, nil
	}
	if row.Status.Terminal() {
		h.m.Init.WithLabelValues("ride_terminal", string(it.Phase)).Inc()
		return false, nil
	}

	targetLat, targetLng := row.Dest.Lat, row.Dest.Lng
	if it.Phase == events.PhasePickup {
		targetLat, targetLng = row.Pickup.Lat, row.Pickup.Lng
	}

	stateLost := current == "" && it.Phase == events.PhaseTrip
	hset := b.Hset().Key(key).FieldValue().
		FieldValue(valkeyx.TripDriverID, strconv.Itoa(driverID)).
		FieldValue(valkeyx.TripPhase, string(it.Phase)).
		FieldValue(valkeyx.TripTargetLat, strconv.FormatFloat(targetLat, 'f', -1, 64)).
		FieldValue(valkeyx.TripTargetLng, strconv.FormatFloat(targetLng, 'f', -1, 64)).
		FieldValue(valkeyx.TripLastSeq, strconv.FormatInt(it.Seq-1, 10)).
		FieldValue(valkeyx.TripDistM, "0").
		FieldValue(valkeyx.TripHits, "0")
	if it.Phase == events.PhaseTrip {
		hset = hset.FieldValue(valkeyx.TripStartSimTsMs, strconv.FormatInt(it.SimTsMs, 10))
	}

	cmds := []valkey.Completed{
		hset.Build(),
		b.Hdel().Key(key).Field(valkeyx.TripLastLat, valkeyx.TripLastLng, valkeyx.TripLastSimTsMs).Build(),
		b.Expire().Key(key).Seconds(int64(tripTTL / time.Second)).Build(),
	}
	for _, resp := range h.vk.DoMulti(ctx, cmds...) {
		if err := resp.Error(); err != nil {
			return false, fmt.Errorf("trip: init: %w", err)
		}
	}

	h.m.Init.WithLabelValues("ok", string(it.Phase)).Inc()
	if stateLost {
		h.m.StateLost.Inc()
		h.log.WarnContext(ctx, "trip: state lost", "ride_id", it.RideID)
	}
	return true, nil
}

// confirm reads the ride mode and, in auto, sends the Update. It retries
// transient errors inline (before B02 commits the offset) and marks *_acked
// only for the responses defined in valkey.md (C16).
func (h *TripProcessor) confirm(ctx context.Context, it events.LocationItem, update string, res tripResult) error {
	b := h.vk.B()
	mode, err := stringOrEmpty(h.vk.Do(ctx, b.Get().Key(valkeyx.KeyRideMode(it.RideID)).Build()))
	if err != nil {
		return fmt.Errorf("trip: read mode: %w", err)
	}
	if mode == "manual" {
		h.m.Updates.WithLabelValues(update, "manual_skip").Inc()
		return nil
	}

	_, driverID, _ := events.ParseEntityID(it.EntityID)
	attrs := []attribute.KeyValue{
		attribute.String("update", update),
		attribute.String("ride_id", it.RideID),
		attribute.String("phase", string(it.Phase)),
		attribute.Int64("seq", it.Seq),
	}
	if driverID > 0 {
		attrs = append(attrs, attribute.Int("driver_id", driverID))
	}
	traceCtx, span := otel.Tracer("ridematching/internal/location").Start(
		ctx, "processor.trip.update", trace.WithAttributes(attrs...),
	)
	defer span.End()

	at := events.LatLng{Lat: it.Lat, Lng: it.Lng}
	log := h.log.With("ride_id", it.RideID, "driver_id", driverID)
	key := valkeyx.KeyTrip(it.RideID)

	for attempt := 0; ; attempt++ {
		callCtx, cancel := context.WithTimeout(traceCtx, updateTimeout)
		start := time.Now()
		var cerr error
		if update == ride.UpdateArrived {
			cerr = h.updater.Arrived(callCtx, it.RideID, at)
		} else {
			cerr = h.updater.Complete(callCtx, it.RideID, at, res.distM, res.durS)
		}
		cancel()
		h.m.UpdateDuration.WithLabelValues(update).Observe(time.Since(start).Seconds())

		switch {
		case cerr == nil:
			h.m.Updates.WithLabelValues(update, "accepted").Inc()
			log.InfoContext(traceCtx, "trip: update accepted",
				"update", update, "dist_m", res.distM, "dur_s", res.durS)
			return h.markAcked(traceCtx, key, update)
		case errors.Is(cerr, ErrInvalidState):
			h.m.Updates.WithLabelValues(update, "rejected_invalid_state").Inc()
			return h.markAcked(traceCtx, key, update)
		case errors.Is(cerr, ErrRideNotFound):
			h.m.Updates.WithLabelValues(update, "not_found").Inc()
			log.WarnContext(traceCtx, "trip: workflow not found", "update", update)
			return h.markAcked(traceCtx, key, update)
		case errors.Is(cerr, ErrTooFar):
			// Not marked: the target diverged, the next position tries again.
			h.m.Updates.WithLabelValues(update, "rejected_too_far").Inc()
			log.WarnContext(traceCtx, "trip: update rejected",
				"update", update, "reason", "too_far", "dist_m", res.distM)
			return nil
		default:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			h.m.UpdateRetries.WithLabelValues(update).Inc()
			h.warnRetry(traceCtx, log, "trip: update transient error",
				"update", update, "error", cerr)
			timer := time.NewTimer(updateBackoff(attempt))
			select {
			case <-traceCtx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
}

// markAcked writes arrived_acked/complete_acked = 1. On a Valkey error the
// batch is reprocessed: hits stays >= readings and the code comes back.
func (h *TripProcessor) markAcked(ctx context.Context, key, update string) error {
	field := valkeyx.TripArrivedAcked
	if update == ride.UpdateComplete {
		field = valkeyx.TripCompleteAcked
	}
	cmd := h.vk.B().Hset().Key(key).FieldValue().FieldValue(field, "1").Build()
	if err := h.vk.Do(ctx, cmd).Error(); err != nil {
		return fmt.Errorf("trip: mark %s acked: %w", update, err)
	}
	return nil
}

func (h *TripProcessor) warnRetry(ctx context.Context, log *slog.Logger, msg string, args ...any) {
	now := time.Now().UnixNano()
	last := h.lastRetryLog.Load()
	if now-last < retryLogInterval.Nanoseconds() {
		return
	}
	if !h.lastRetryLog.CompareAndSwap(last, now) {
		return
	}
	log.WarnContext(ctx, msg, args...)
}

// updateBackoff is 200 ms doubled per attempt, capped at 5 s.
func updateBackoff(attempt int) time.Duration {
	backoff := updateRetryInitial
	for i := 0; i < attempt && backoff < updateRetryMax; i++ {
		backoff *= 2
	}
	if backoff > updateRetryMax {
		backoff = updateRetryMax
	}
	return backoff
}
