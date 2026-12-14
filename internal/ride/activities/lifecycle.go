package activities

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"ridematching/internal/contracts/events"
	"ridematching/internal/contracts/ride"
)

// rideRow is the locked snapshot of the ride read by transition (and by
// SetMode). Nullable columns are scanned as pointers so a ride before
// assignment cannot panic an activity.
type rideRow struct {
	Status      string
	Mode        string
	PassengerID int
	DriverID    *int
	DestLat     float64
	DestLng     float64
	FareCents   *int
}

func (r rideRow) driverIDValue() int {
	if r.DriverID == nil {
		return 0
	}
	return *r.DriverID
}

func (r rideRow) fareValue() int {
	if r.FareCents == nil {
		return 0
	}
	return *r.FareCents
}

func (r rideRow) dest() events.LatLng {
	return events.LatLng{Lat: r.DestLat, Lng: r.DestLng}
}

// lockRide serializes concurrent attempts of the same activity on one ride.
func lockRide(ctx context.Context, tx pgx.Tx, rideID string) (rideRow, error) {
	var r rideRow
	err := tx.QueryRow(ctx,
		`SELECT status, mode, passenger_id, driver_id, dest_lat, dest_lng, fare_cents
		    FROM rides WHERE id = $1 FOR UPDATE`, rideID).
		Scan(&r.Status, &r.Mode, &r.PassengerID, &r.DriverID, &r.DestLat, &r.DestLng, &r.FareCents)
	return r, err
}

// transition locks the ride, checks the status and applies from -> to. The
// caller emits the activity-specific event in the same transaction; done
// lists statuses that mean "already applied" (no event, no version bump).
func (a *Activities) transition(ctx context.Context, tx pgx.Tx, rideID string,
	from []string, to string, done []string) (rideRow, bool, error) {
	act := activityForStatus(to)
	r, err := lockRide(ctx, tx, rideID)
	if errors.Is(err, pgx.ErrNoRows) {
		noteInvalidState(ctx, a, act, "ride not found")
		return rideRow{}, false, nonRetryable(ride.ErrTypeInvalidState, "ride not found")
	}
	if err != nil {
		return rideRow{}, false, fmt.Errorf("read ride %s: %w", rideID, err)
	}
	if slices.Contains(done, r.Status) {
		noteIdempotent(ctx, a, act)
		return r, false, nil
	}
	if !slices.Contains(from, r.Status) {
		noteInvalidState(ctx, a, act, "status "+r.Status)
		return r, false, nonRetryable(ride.ErrTypeInvalidState, fmt.Sprintf("%s: status %s", act, r.Status))
	}
	// version is bumped only by emit, never here.
	tag, err := tx.Exec(ctx, `UPDATE rides SET status = $2, updated_at = now() WHERE id = $1`, rideID, to)
	if err != nil {
		return r, false, fmt.Errorf("transition ride %s to %s: %w", rideID, to, err)
	}
	if tag.RowsAffected() != 1 {
		noteInvalidState(ctx, a, act, "ride row vanished")
		return r, false, nonRetryable(ride.ErrTypeInvalidState, "ride row vanished")
	}
	return r, true, nil
}

// activityForStatus maps the target status to the activity doing the change;
// it is used for the invalid-state metric, log and error message.
func activityForStatus(to string) string {
	switch to {
	case string(ride.StatusArrived):
		return "MarkArrived"
	case string(ride.StatusInProgress):
		return "MarkStarted"
	case string(ride.StatusCompleted):
		return "CompleteRide"
	case string(ride.StatusCancelled):
		return "CancelRide"
	case string(ride.StatusNoShow):
		return "MarkNoShow"
	default:
		return "transition"
	}
}

func logApplied(ctx context.Context, a *Activities, rideID string, r rideRow, to string, version int) {
	a.Log.InfoContext(ctx, "ride transition applied", "activity", activityForStatus(to),
		"ride_id", rideID, "driver_id", r.driverIDValue(),
		"from", r.Status, "to", to, "version", version)
}

func (a *Activities) MarkArrived(ctx context.Context, in ride.MarkArrivedInput) error {
	spanAttrs(ctx, "MarkArrived", in.RideID)
	return a.inTx(ctx, func(tx pgx.Tx) error {
		r, applied, err := a.transition(ctx, tx, in.RideID,
			[]string{string(ride.StatusAssigned)}, string(ride.StatusArrived),
			[]string{string(ride.StatusArrived), string(ride.StatusInProgress), string(ride.StatusCompleted)})
		if err != nil || !applied {
			return err
		}
		spanDriver(ctx, r.driverIDValue())
		v, err := a.emit(ctx, tx, in.RideID, string(events.TypeDriverArrived),
			events.DriverArrived{DriverID: r.driverIDValue(), At: in.At})
		if err != nil {
			return fmt.Errorf("emit DriverArrived: %w", err)
		}
		logApplied(ctx, a, in.RideID, r, string(ride.StatusArrived), v)
		return nil
	})
}

func (a *Activities) MarkStarted(ctx context.Context, in ride.MarkStartedInput) error {
	spanAttrs(ctx, "MarkStarted", in.RideID)
	return a.inTx(ctx, func(tx pgx.Tx) error {
		r, applied, err := a.transition(ctx, tx, in.RideID,
			[]string{string(ride.StatusArrived)}, string(ride.StatusInProgress),
			[]string{string(ride.StatusInProgress), string(ride.StatusCompleted)})
		if err != nil || !applied {
			return err
		}
		spanDriver(ctx, r.driverIDValue())
		v, err := a.emit(ctx, tx, in.RideID, string(events.TypeTripStarted),
			events.TripStarted{DriverID: r.driverIDValue(), PassengerID: r.PassengerID, Dest: r.dest()})
		if err != nil {
			return fmt.Errorf("emit TripStarted: %w", err)
		}
		logApplied(ctx, a, in.RideID, r, string(ride.StatusInProgress), v)
		return nil
	})
}

func (a *Activities) CancelRide(ctx context.Context, in ride.CancelRideInput) error {
	spanAttrs(ctx, "CancelRide", in.RideID)
	if in.DriverID != nil {
		spanDriver(ctx, *in.DriverID)
	}
	reason := in.Reason
	if reason == "" {
		reason = "unspecified"
	}
	applied := false
	err := a.inTx(ctx, func(tx pgx.Tx) error {
		r, ok, err := a.transition(ctx, tx, in.RideID,
			[]string{string(ride.StatusRequested), string(ride.StatusMatching),
				string(ride.StatusAssigned), string(ride.StatusArrived)},
			string(ride.StatusCancelled), []string{string(ride.StatusCancelled)})
		if err != nil || !ok {
			return err
		}
		spanDriver(ctx, r.driverIDValue())
		if _, err := tx.Exec(ctx,
			`UPDATE offers SET status = 'EXPIRED' WHERE ride_id = $1 AND status = 'PENDING'`, in.RideID); err != nil {
			return fmt.Errorf("expire pending offers of %s: %w", in.RideID, err)
		}
		v, err := a.emit(ctx, tx, in.RideID, string(events.TypeRideCancelled),
			events.RideCancelled{DriverID: in.DriverID, Reason: reason})
		if err != nil {
			return fmt.Errorf("emit RideCancelled: %w", err)
		}
		logApplied(ctx, a, in.RideID, r, string(ride.StatusCancelled), v)
		applied = true
		return nil
	})
	if err != nil {
		return err
	}
	if applied {
		a.M.RidesFinished.WithLabelValues(string(ride.StatusCancelled)).Inc()
	}
	return nil
}

func (a *Activities) MarkNoShow(ctx context.Context, in ride.MarkNoShowInput) error {
	spanAttrs(ctx, "MarkNoShow", in.RideID)
	spanDriver(ctx, in.DriverID)
	applied := false
	err := a.inTx(ctx, func(tx pgx.Tx) error {
		r, ok, err := a.transition(ctx, tx, in.RideID,
			[]string{string(ride.StatusArrived)}, string(ride.StatusNoShow),
			[]string{string(ride.StatusNoShow)})
		if err != nil || !ok {
			return err
		}
		v, err := a.emit(ctx, tx, in.RideID, string(events.TypePassengerNoShow),
			events.PassengerNoShow{DriverID: in.DriverID})
		if err != nil {
			return fmt.Errorf("emit PassengerNoShow: %w", err)
		}
		logApplied(ctx, a, in.RideID, r, string(ride.StatusNoShow), v)
		applied = true
		return nil
	})
	if err != nil {
		return err
	}
	if applied {
		a.M.RidesFinished.WithLabelValues(string(ride.StatusNoShow)).Inc()
	}
	return nil
}
