package activities

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"

	"ridematching/internal/contracts/ride"
)

const activityReleaseDriver = "ReleaseDriver"

// ReleaseDriver is fence-conditioned and emits nothing: the simulator learns
// that the car is free from TripCompleted/RideCancelled/PassengerNoShow.
// A delayed release with an old fence affects 0 rows and is a success.
func (a *Activities) ReleaseDriver(ctx context.Context, in ride.ReleaseDriverInput) error {
	spanAttrs(ctx, activityReleaseDriver, in.RideID)
	spanDriver(ctx, in.Hold.DriverID)
	if in.Hold.OfferID != "" {
		spanAttrs(ctx, activityReleaseDriver, in.RideID, attribute.String("offer_id", in.Hold.OfferID))
	}
	if in.RideID != in.Hold.RideID {
		noteInvalidState(ctx, a, activityReleaseDriver, "ride_id does not match hold")
		return nonRetryable(ride.ErrTypeInvalidState, "ReleaseDriver: ride_id does not match hold")
	}
	err := a.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE drivers SET status = 'AVAILABLE', offer_ride = NULL, updated_at = now()
			 WHERE id = $1 AND fence = $2 AND offer_ride = $3`,
			in.Hold.DriverID, in.Hold.Fence, in.RideID)
		if err != nil {
			return fmt.Errorf("release driver %d: %w", in.Hold.DriverID, err)
		}
		if tag.RowsAffected() == 0 {
			a.M.FencedNoop.WithLabelValues(activityReleaseDriver).Inc()
			a.Log.InfoContext(ctx, "release no-op", "ride_id", in.RideID,
				"driver_id", in.Hold.DriverID, "fence", in.Hold.Fence)
		}
		return nil
	})
	// Best effort on every path: normally ConfirmRide has already released it.
	a.releaseLock(ctx, in.Hold.DriverID, in.RideID)
	return err
}
