package activities

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"

	"ridematching/internal/contracts/events"
	"ridematching/internal/contracts/ride"
)

const (
	activityExpireOffer = "ExpireOffer"
	activityRejectOffer = "RejectOffer"
	activityConfirmRide = "ConfirmRide"
)

// closeOffer is shared by ExpireOffer and RejectOffer. The driver release is
// fence-conditioned: 0 rows is an expected no-op, not an error (C04).
func (a *Activities) closeOffer(ctx context.Context, hold ride.Hold, newStatus string,
	typ events.EventType, result string, activity string) error {
	spanAttrs(ctx, activity, hold.RideID,
		attribute.Int("driver_id", hold.DriverID),
		attribute.String("offer_id", hold.OfferID),
	)
	applied := false
	err := a.inTx(ctx, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `SELECT status FROM offers WHERE id = $1 FOR UPDATE`, hold.OfferID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			noteInvalidState(ctx, a, activity, "offer not found")
			return nonRetryable(ride.ErrTypeInvalidState, "offer not found")
		}
		if err != nil {
			return fmt.Errorf("read offer %s: %w", hold.OfferID, err)
		}
		if status != "PENDING" {
			noteIdempotent(ctx, a, activity)
			return nil
		}

		tag, err := tx.Exec(ctx, `
			UPDATE drivers SET status = 'AVAILABLE', offer_ride = NULL, updated_at = now()
			 WHERE id = $1 AND fence = $2 AND offer_ride = $3`,
			hold.DriverID, hold.Fence, hold.RideID)
		if err != nil {
			return fmt.Errorf("release driver %d: %w", hold.DriverID, err)
		}
		if tag.RowsAffected() == 0 {
			a.M.FencedNoop.WithLabelValues(activity).Inc()
			a.Log.WarnContext(ctx, "fenced write affected 0 rows", "ride_id", hold.RideID,
				"driver_id", hold.DriverID, "fence", hold.Fence)
		}
		if _, err := tx.Exec(ctx, `UPDATE offers SET status = $1 WHERE id = $2`, newStatus, hold.OfferID); err != nil {
			return fmt.Errorf("update offer %s: %w", hold.OfferID, err)
		}
		var payload events.Payload
		switch typ {
		case events.TypeOfferExpired:
			payload = events.OfferExpired{OfferID: hold.OfferID, DriverID: hold.DriverID}
		case events.TypeOfferRejected:
			payload = events.OfferRejected{OfferID: hold.OfferID, DriverID: hold.DriverID}
		default:
			return fmt.Errorf("unsupported closeOffer event %s", typ)
		}
		if _, err := a.emit(ctx, tx, hold.RideID, string(typ), payload); err != nil {
			return fmt.Errorf("emit %s: %w", typ, err)
		}
		applied = true
		return nil
	})
	if err != nil {
		return err
	}
	a.releaseLock(ctx, hold.DriverID, hold.RideID)
	if applied {
		a.M.Offers.WithLabelValues(result).Inc()
	}
	return nil
}

func (a *Activities) ExpireOffer(ctx context.Context, hold ride.Hold) error {
	return a.closeOffer(ctx, hold, "EXPIRED", events.TypeOfferExpired, "expired", activityExpireOffer)
}

func (a *Activities) RejectOffer(ctx context.Context, hold ride.Hold) error {
	return a.closeOffer(ctx, hold, "REJECTED", events.TypeOfferRejected, "rejected", activityRejectOffer)
}

func (a *Activities) ConfirmRide(ctx context.Context, hold ride.Hold) error {
	spanAttrs(ctx, activityConfirmRide, hold.RideID,
		attribute.Int("driver_id", hold.DriverID),
		attribute.String("offer_id", hold.OfferID),
	)
	var createdAt time.Time
	applied := false
	err := a.inTx(ctx, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `SELECT status FROM offers WHERE id = $1 FOR UPDATE`, hold.OfferID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			noteInvalidState(ctx, a, activityConfirmRide, "offer not found")
			return nonRetryable(ride.ErrTypeInvalidState, "offer not found")
		}
		if err != nil {
			return fmt.Errorf("read offer %s: %w", hold.OfferID, err)
		}
		switch status {
		case "ACCEPTED":
			noteIdempotent(ctx, a, activityConfirmRide)
			return nil
		case "EXPIRED", "REJECTED":
			a.M.Offers.WithLabelValues("lost").Inc()
			a.Log.WarnContext(ctx, "fence lost", "ride_id", hold.RideID,
				"driver_id", hold.DriverID, "fence", hold.Fence)
			return nonRetryable(ride.ErrTypeFenceLost, "offer no longer pending")
		case "PENDING":
		default:
			noteInvalidState(ctx, a, activityConfirmRide, "unknown offer status")
			return nonRetryable(ride.ErrTypeInvalidState, "unknown offer status")
		}

		tag, err := tx.Exec(ctx, `
			UPDATE drivers SET status = 'ON_TRIP', updated_at = now()
			 WHERE id = $1 AND fence = $2 AND offer_ride = $3 AND status = 'OFFERED'`,
			hold.DriverID, hold.Fence, hold.RideID)
		if err != nil {
			return fmt.Errorf("confirm driver %d: %w", hold.DriverID, err)
		}
		if tag.RowsAffected() != 1 {
			a.M.FenceLost.Inc()
			a.M.Offers.WithLabelValues("lost").Inc()
			a.Log.WarnContext(ctx, "fence lost", "ride_id", hold.RideID,
				"driver_id", hold.DriverID, "fence", hold.Fence)
			return nonRetryable(ride.ErrTypeFenceLost, "driver fence lost")
		}
		if _, err := tx.Exec(ctx, `UPDATE offers SET status = 'ACCEPTED' WHERE id = $1`, hold.OfferID); err != nil {
			return fmt.Errorf("accept offer %s: %w", hold.OfferID, err)
		}
		var pickupLat, pickupLng, destLat, destLng float64
		err = tx.QueryRow(ctx, `
			UPDATE rides SET status = 'ASSIGNED', driver_id = $2, fence = $3, updated_at = now()
			 WHERE id = $1 AND status = 'MATCHING'
			RETURNING pickup_lat, pickup_lng, dest_lat, dest_lng, created_at`,
			hold.RideID, hold.DriverID, hold.Fence,
		).Scan(&pickupLat, &pickupLng, &destLat, &destLng, &createdAt)
		if errors.Is(err, pgx.ErrNoRows) {
			noteInvalidState(ctx, a, activityConfirmRide, "ride not in MATCHING")
			return nonRetryable(ride.ErrTypeInvalidState, "ride not in MATCHING")
		}
		if err != nil {
			return fmt.Errorf("assign ride %s: %w", hold.RideID, err)
		}
		if _, err := a.emit(ctx, tx, hold.RideID, string(events.TypeDriverAssigned),
			events.DriverAssigned{
				OfferID: hold.OfferID, DriverID: hold.DriverID,
				Pickup: events.LatLng{Lat: pickupLat, Lng: pickupLng},
				Dest:   events.LatLng{Lat: destLat, Lng: destLng},
			}); err != nil {
			return fmt.Errorf("emit DriverAssigned: %w", err)
		}
		applied = true
		return nil
	})
	// Best effort on every path, including ErrFenceLost and already applied.
	a.releaseLock(ctx, hold.DriverID, hold.RideID)
	if err != nil {
		return err
	}
	if applied {
		a.M.Offers.WithLabelValues("accepted").Inc()
		a.M.MatchingSec.WithLabelValues("assigned").Observe(matchingElapsed(a, createdAt))
	}
	return nil
}

func noteIdempotent(ctx context.Context, a *Activities, activity string) {
	a.M.Idempotent.WithLabelValues(activity).Inc()
	a.Log.InfoContext(ctx, "activity already applied", "activity", activity)
}

func noteInvalidState(ctx context.Context, a *Activities, activity, msg string) {
	a.M.InvalidState.WithLabelValues(activity).Inc()
	a.Log.WarnContext(ctx, "invalid state", "activity", activity, "msg", msg)
}

// matchingElapsed measures from rides.created_at (Postgres clock). A fake
// clock in tests may be behind Postgres, so negative durations are clamped.
func matchingElapsed(a *Activities, createdAt time.Time) float64 {
	d := a.Clock.Now().Sub(createdAt)
	if d < 0 {
		return 0
	}
	return d.Seconds()
}
