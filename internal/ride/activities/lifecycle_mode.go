package activities

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"ridematching/internal/contracts/events"
	"ridematching/internal/contracts/ride"
	"ridematching/internal/platform/valkeyx"
)

const activitySetMode = "SetMode"

// SetMode writes rides.mode and the RideModeChanged event in one transaction,
// then writes ride:{id}:mode in Valkey with a 24 h TTL (C11). The Valkey SET
// is not best effort: the Processor reads the mode only from that key, so a
// failure is retryable. On a retry the database is already applied and only
// the SET is repeated.
func (a *Activities) SetMode(ctx context.Context, in ride.SetModeActInput) error {
	spanAttrs(ctx, activitySetMode, in.RideID)
	if in.Mode != "auto" && in.Mode != "manual" {
		noteInvalidState(ctx, a, activitySetMode, "invalid mode "+in.Mode)
		return nonRetryable(ride.ErrTypeInvalidState, "SetMode: invalid mode "+in.Mode)
	}
	err := a.inTx(ctx, func(tx pgx.Tx) error {
		r, err := lockRide(ctx, tx, in.RideID)
		if errors.Is(err, pgx.ErrNoRows) {
			noteInvalidState(ctx, a, activitySetMode, "ride not found")
			return nonRetryable(ride.ErrTypeInvalidState, "ride not found")
		}
		if err != nil {
			return fmt.Errorf("read ride %s: %w", in.RideID, err)
		}
		switch r.Status {
		case string(ride.StatusRequested), string(ride.StatusMatching), string(ride.StatusAssigned),
			string(ride.StatusArrived), string(ride.StatusInProgress):
		default:
			noteInvalidState(ctx, a, activitySetMode, "status "+r.Status)
			return nonRetryable(ride.ErrTypeInvalidState, "SetMode: status "+r.Status)
		}
		spanDriver(ctx, r.driverIDValue())
		if r.Mode == in.Mode {
			noteIdempotent(ctx, a, activitySetMode)
			return nil
		}
		tag, err := tx.Exec(ctx, `UPDATE rides SET mode = $2, updated_at = now() WHERE id = $1`, in.RideID, in.Mode)
		if err != nil {
			return fmt.Errorf("set mode of %s: %w", in.RideID, err)
		}
		if tag.RowsAffected() != 1 {
			noteInvalidState(ctx, a, activitySetMode, "ride row vanished")
			return nonRetryable(ride.ErrTypeInvalidState, "SetMode: ride row vanished")
		}
		v, err := a.emit(ctx, tx, in.RideID, string(events.TypeRideModeChanged),
			events.RideModeChanged{Mode: in.Mode})
		if err != nil {
			return fmt.Errorf("emit RideModeChanged: %w", err)
		}
		a.Log.InfoContext(ctx, "ride mode changed", "ride_id", in.RideID,
			"driver_id", r.driverIDValue(), "from", r.Mode, "to", in.Mode, "version", v)
		return nil
	})
	if err != nil {
		return err
	}
	cmd := a.Valkey.B().Set().Key(valkeyx.KeyRideMode(in.RideID)).Value(in.Mode).
		ExSeconds(int64(valkeyx.RideModeTTL / time.Second)).Build()
	if err := a.Valkey.Do(ctx, cmd).Error(); err != nil {
		return fmt.Errorf("set ride mode key: %w", err) // retryable
	}
	return nil
}
