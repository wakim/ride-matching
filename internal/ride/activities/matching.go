package activities

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/attribute"

	"ridematching/internal/contracts/events"
	"ridematching/internal/contracts/ride"
)

// errB05DriverTaken is a sentinel used inside the reservation transaction;
// it is converted to a non-retryable Temporal error after the rollback.
var errB05DriverTaken = errors.New("driver taken by another ride")

func (a *Activities) CreateRide(ctx context.Context, in ride.RideInput) error {
	spanAttrs(ctx, "CreateRide", in.RideID)
	var version int
	err := a.inTx(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			INSERT INTO rides (id, passenger_id, status, pickup_lat, pickup_lng, dest_lat, dest_lng, version)
			VALUES ($1, $2, 'REQUESTED', $3, $4, $5, $6, 1)
			ON CONFLICT (id) DO NOTHING
			RETURNING version`,
			in.RideID, in.PassengerID, in.Pickup.Lat, in.Pickup.Lng, in.Dest.Lat, in.Dest.Lng,
		).Scan(&version)
		if errors.Is(err, pgx.ErrNoRows) {
			noteIdempotent(ctx, a, "CreateRide")
			return nil
		}
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23503" {
				noteInvalidState(ctx, a, "CreateRide", "unknown passenger")
				return nonRetryable(ride.ErrTypeInvalidState, "unknown passenger")
			}
			return fmt.Errorf("insert ride %s: %w", in.RideID, err)
		}
		if err := a.insertEvent(ctx, tx, in.RideID, string(events.TypeRideCreated), version,
			events.RideCreated{PassengerID: in.PassengerID, Pickup: in.Pickup, Dest: in.Dest}); err != nil {
			return fmt.Errorf("emit RideCreated: %w", err)
		}
		return nil
	})
	return err
}

func (a *Activities) FindCandidates(ctx context.Context, in ride.FindCandidatesInput) ([]ride.Candidate, error) {
	spanAttrs(ctx, "FindCandidates", in.RideID)
	hits, err := a.geoSearchDrivers(ctx, in.Pickup, in.RadiusM)
	if err != nil {
		return nil, err
	}
	excluded := make(map[string]bool, len(in.Exclude))
	for _, id := range in.Exclude {
		excluded[strconv.Itoa(id)] = true
	}
	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		id := strconv.Itoa(h.driverID)
		if !excluded[id] {
			ids = append(ids, id)
		}
	}
	scores, err := a.lastSeenScores(ctx, ids)
	if err != nil {
		return nil, err
	}
	cutoff := a.Clock.Now().UnixMilli() - a.Cfg.DriverStale.Milliseconds()
	fresh := make(map[int]bool, len(ids))
	freshIDs := make([]int, 0, len(ids))
	for _, id := range ids {
		score, ok := scores[id]
		if !ok || score < cutoff {
			continue
		}
		n, err := strconv.Atoi(id)
		if err != nil {
			continue
		}
		fresh[n] = true
		freshIDs = append(freshIDs, n)
	}
	available := make(map[int]bool, len(freshIDs))
	if len(freshIDs) > 0 {
		rows, err := a.DB.Query(ctx,
			`SELECT id FROM drivers WHERE id = ANY($1) AND status = 'AVAILABLE'`, freshIDs)
		if err != nil {
			return nil, fmt.Errorf("find candidates: %w", err)
		}
		for rows.Next() {
			var id int
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, fmt.Errorf("find candidates: scan: %w", err)
			}
			available[id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("find candidates: rows: %w", err)
		}
		rows.Close()
	}

	limit := in.Limit
	if limit <= 0 {
		limit = ride.CandidateLimit
	}
	out := make([]ride.Candidate, 0, limit)
	for _, h := range hits {
		if !fresh[h.driverID] || !available[h.driverID] {
			continue
		}
		out = append(out, ride.Candidate{DriverID: h.driverID, DistanceM: h.distanceM})
		if len(out) >= limit {
			break
		}
	}
	a.M.Candidates.Observe(float64(len(out)))
	return out, nil
}

// pauseCtx is the only place allowed to detach from the activity context.
// Reads before the pause still respect ctx; the write after it uses a bounded
// detached context ("zombie" attempt that wakes after the pause ends).
func (a *Activities) pauseCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if a.Pause != nil && a.Pause.Wait(ctx) {
		timeout := a.Cfg.WriteTimeout
		if timeout == 0 {
			timeout = 5 * time.Second // same default as New
		}
		return context.WithTimeout(context.WithoutCancel(ctx), timeout)
	}
	return ctx, func() {}
}

func (a *Activities) ReserveDriver(ctx context.Context, in ride.ReserveDriverInput) (ride.Hold, error) {
	spanAttrs(ctx, "ReserveDriver", in.RideID,
		attribute.Int("driver_id", in.DriverID),
		attribute.String("offer_id", events.OfferID(in.RideID, in.Seq)),
	)
	var hold ride.Hold
	if !a.lockDriver(ctx, in.DriverID, in.RideID) {
		a.M.LockDenied.Inc()
		a.M.Reserve.WithLabelValues("lock_denied").Inc()
		a.Log.InfoContext(ctx, "lock denied", "ride_id", in.RideID, "driver_id", in.DriverID)
		return hold, nonRetryable(ride.ErrTypeDriverTaken, "driver lock held by another ride")
	}

	wctx, cancel := a.pauseCtx(ctx)
	defer cancel()
	if wctx != ctx {
		a.Log.WarnContext(ctx, "reserve paused before write",
			"ride_id", in.RideID, "driver_id", in.DriverID, "until", a.pauseUntil())
	}

	offerID := events.OfferID(in.RideID, in.Seq)
	alreadyApplied := false
	err := a.inTx(wctx, func(tx pgx.Tx) error {
		// Serialize concurrent attempts of the same activity.
		var dbDriverID int
		var fence int64
		var round, seq int
		err := tx.QueryRow(wctx,
			`SELECT driver_id, fence, round, seq FROM offers WHERE id = $1 FOR UPDATE`, offerID,
		).Scan(&dbDriverID, &fence, &round, &seq)
		if err == nil {
			if dbDriverID != in.DriverID {
				noteInvalidState(wctx, a, "ReserveDriver", "offer id reused")
				return nonRetryable(ride.ErrTypeInvalidState, "offer id reused")
			}
			hold = ride.Hold{OfferID: offerID, RideID: in.RideID, DriverID: in.DriverID,
				Fence: fence, Round: round, Seq: seq}
			alreadyApplied = true
			noteIdempotent(wctx, a, "ReserveDriver")
			a.M.Reserve.WithLabelValues("idempotent").Inc()
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read offer %s: %w", offerID, err)
		}

		// Decision + fencing token: Postgres decides who owns the driver.
		err = tx.QueryRow(wctx, `
			UPDATE drivers
			   SET status = 'OFFERED', fence = fence + 1, offer_ride = $1, updated_at = now()
			 WHERE id = $2 AND status = 'AVAILABLE'
			RETURNING fence`, in.RideID, in.DriverID).Scan(&fence)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(wctx, `
				SELECT fence FROM drivers
				 WHERE id = $1 AND status = 'OFFERED' AND offer_ride = $2`,
				in.DriverID, in.RideID).Scan(&fence)
			if errors.Is(err, pgx.ErrNoRows) {
				return errB05DriverTaken
			}
			if err != nil {
				return fmt.Errorf("read driver ownership: %w", err)
			}
		} else if err != nil {
			return fmt.Errorf("reserve driver %d: %w", in.DriverID, err)
		}

		tag, err := tx.Exec(wctx, `
			INSERT INTO offers (id, ride_id, driver_id, seq, round, fence, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (id) DO NOTHING`,
			offerID, in.RideID, in.DriverID, in.Seq, in.Round, fence, in.ExpiresAt)
		if err != nil {
			return fmt.Errorf("insert offer %s: %w", offerID, err)
		}
		if tag.RowsAffected() != 1 {
			// Another attempt committed the same offer while we waited; it
			// emitted the event, so this attempt is a retry.
			hold = ride.Hold{OfferID: offerID, RideID: in.RideID, DriverID: in.DriverID,
				Fence: fence, Round: in.Round, Seq: in.Seq}
			alreadyApplied = true
			noteIdempotent(wctx, a, "ReserveDriver")
			a.M.Reserve.WithLabelValues("idempotent").Inc()
			return nil
		}

		tag, err = tx.Exec(wctx, `
			UPDATE rides SET status = 'MATCHING', updated_at = now()
			 WHERE id = $1 AND status IN ('REQUESTED','MATCHING')`, in.RideID)
		if err != nil {
			return fmt.Errorf("set ride MATCHING: %w", err)
		}
		if tag.RowsAffected() != 1 {
			noteInvalidState(wctx, a, "ReserveDriver", "ride not in REQUESTED/MATCHING")
			return nonRetryable(ride.ErrTypeInvalidState, "ride not in REQUESTED/MATCHING")
		}
		if _, err := a.emit(wctx, tx, in.RideID, string(events.TypeDriverOffered),
			events.DriverOffered{
				OfferID: offerID, DriverID: in.DriverID, Seq: in.Seq, Round: in.Round,
				ExpiresAt: in.ExpiresAt.UTC(), DistanceM: in.DistanceM,
			}); err != nil {
			return fmt.Errorf("emit DriverOffered: %w", err)
		}
		hold = ride.Hold{OfferID: offerID, RideID: in.RideID, DriverID: in.DriverID,
			Fence: fence, Round: in.Round, Seq: in.Seq}
		return nil
	})
	if err != nil {
		if errors.Is(err, errB05DriverTaken) {
			a.releaseLock(wctx, in.DriverID, in.RideID)
			a.M.Reserve.WithLabelValues("taken").Inc()
			return hold, nonRetryable(ride.ErrTypeDriverTaken, "driver already taken")
		}
		return hold, err
	}
	if alreadyApplied {
		return hold, nil
	}
	a.M.Offers.WithLabelValues("offered").Inc()
	a.M.Reserve.WithLabelValues("reserved").Inc()
	a.Log.InfoContext(wctx, "driver reserved", "ride_id", in.RideID, "driver_id", in.DriverID,
		"offer_id", offerID, "seq", in.Seq, "round", in.Round, "fence", hold.Fence)
	return hold, nil
}

func (a *Activities) MarkNoDriver(ctx context.Context, in ride.MarkNoDriverInput) error {
	spanAttrs(ctx, "MarkNoDriver", in.RideID)
	var createdAt time.Time
	applied := false
	err := a.inTx(ctx, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `SELECT status, created_at FROM rides WHERE id = $1 FOR UPDATE`, in.RideID).
			Scan(&status, &createdAt)
		if errors.Is(err, pgx.ErrNoRows) {
			noteInvalidState(ctx, a, "MarkNoDriver", "ride not found")
			return nonRetryable(ride.ErrTypeInvalidState, "ride not found")
		}
		if err != nil {
			return fmt.Errorf("read ride %s: %w", in.RideID, err)
		}
		switch status {
		case string(ride.StatusNoDriver):
			noteIdempotent(ctx, a, "MarkNoDriver")
			return nil
		case string(ride.StatusRequested), string(ride.StatusMatching):
		default:
			noteInvalidState(ctx, a, "MarkNoDriver", "ride cannot be marked NO_DRIVER")
			return nonRetryable(ride.ErrTypeInvalidState, "ride cannot be marked NO_DRIVER")
		}
		tag, err := tx.Exec(ctx, `UPDATE rides SET status = 'NO_DRIVER', updated_at = now() WHERE id = $1`, in.RideID)
		if err != nil {
			return fmt.Errorf("mark no driver: %w", err)
		}
		if tag.RowsAffected() != 1 {
			noteInvalidState(ctx, a, "MarkNoDriver", "ride row vanished")
			return nonRetryable(ride.ErrTypeInvalidState, "ride row vanished")
		}
		if _, err := a.emit(ctx, tx, in.RideID, string(events.TypeNoDriverFound),
			events.NoDriverFound{Rounds: in.Rounds}); err != nil {
			return fmt.Errorf("emit NoDriverFound: %w", err)
		}
		applied = true
		return nil
	})
	if err != nil {
		return err
	}
	if !applied {
		return nil
	}
	a.M.MatchingSec.WithLabelValues("no_driver").Observe(matchingElapsed(a, createdAt))
	a.M.RidesFinished.WithLabelValues(string(ride.StatusNoDriver)).Inc()
	return nil
}

// pauseUntil is only used to enrich the "reserve paused before write" log.
// The pause state itself lives exclusively in Valkey (pause.go).
func (a *Activities) pauseUntil() time.Time {
	if gate, ok := a.Pause.(*Gate); ok {
		return gate.Until()
	}
	return time.Time{}
}
