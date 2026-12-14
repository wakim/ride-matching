package activities

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"ridematching/internal/contracts/events"
	"ridematching/internal/contracts/ride"
)

func (a *Activities) CompleteRide(ctx context.Context, in ride.CompleteRideInput) (ride.CompleteRideOutput, error) {
	spanAttrs(ctx, "CompleteRide", in.RideID)
	var out ride.CompleteRideOutput
	applied := false
	err := a.inTx(ctx, func(tx pgx.Tx) error {
		r, ok, err := a.transition(ctx, tx, in.RideID,
			[]string{string(ride.StatusInProgress)}, string(ride.StatusCompleted),
			[]string{string(ride.StatusCompleted)})
		if err != nil || !ok {
			// A retry returns the fare recorded by the first attempt.
			out.FareCents = r.fareValue()
			return err
		}
		spanDriver(ctx, r.driverIDValue())
		fare := Fare(in.DistM, in.DurS)
		tag, err := tx.Exec(ctx, `
			UPDATE rides SET dist_m = $2, dur_s = $3, fare_cents = $4 WHERE id = $1`,
			in.RideID, in.DistM, in.DurS, fare)
		if err != nil {
			return fmt.Errorf("record fare for %s: %w", in.RideID, err)
		}
		if tag.RowsAffected() != 1 {
			noteInvalidState(ctx, a, "CompleteRide", "ride row vanished")
			return nonRetryable(ride.ErrTypeInvalidState, "CompleteRide: ride row vanished")
		}
		v, err := a.emit(ctx, tx, in.RideID, string(events.TypeTripCompleted), events.TripCompleted{
			DriverID: r.driverIDValue(), DistM: in.DistM, DurS: in.DurS, FareCents: fare,
		})
		if err != nil {
			return fmt.Errorf("emit TripCompleted: %w", err)
		}
		logApplied(ctx, a, in.RideID, r, string(ride.StatusCompleted), v)
		out.FareCents = fare
		applied = true
		return nil
	})
	if err != nil {
		return out, err
	}
	if applied {
		a.M.RidesFinished.WithLabelValues(string(ride.StatusCompleted)).Inc()
		a.M.FareCents.Observe(float64(out.FareCents))
	}
	return out, nil
}

// ChargePayment is a mock: one row in payments, idempotent by ride_id, and no
// dependency on Valkey. The workflow calls it after the complete Update
// responds (C08) with unlimited retries for up to 10 min.
func (a *Activities) ChargePayment(ctx context.Context, in ride.ChargePaymentInput) error {
	spanAttrs(ctx, "ChargePayment", in.RideID)
	inserted := false
	err := a.inTx(ctx, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `SELECT status FROM rides WHERE id = $1 FOR UPDATE`, in.RideID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			noteInvalidState(ctx, a, "ChargePayment", "ride not found")
			return nonRetryable(ride.ErrTypeInvalidState, "ride not found")
		}
		if err != nil {
			return fmt.Errorf("read ride %s: %w", in.RideID, err)
		}
		if status != string(ride.StatusCompleted) {
			noteInvalidState(ctx, a, "ChargePayment", "status "+status)
			return nonRetryable(ride.ErrTypeInvalidState, "ChargePayment: status "+status)
		}
		var rideID string
		err = tx.QueryRow(ctx, `
			INSERT INTO payments (ride_id, amount_cents, status)
			VALUES ($1, $2, 'CAPTURED')
			ON CONFLICT (ride_id) DO NOTHING
			RETURNING ride_id`, in.RideID, in.AmountCents).Scan(&rideID)
		if errors.Is(err, pgx.ErrNoRows) {
			noteIdempotent(ctx, a, "ChargePayment")
			return nil
		}
		if err != nil {
			return fmt.Errorf("insert payment %s: %w", in.RideID, err)
		}
		if _, err := a.emit(ctx, tx, in.RideID, string(events.TypePaymentCaptured),
			events.PaymentCaptured{AmountCents: in.AmountCents}); err != nil {
			return fmt.Errorf("emit PaymentCaptured: %w", err)
		}
		inserted = true
		return nil
	})
	if err != nil {
		return err
	}
	if inserted {
		a.M.Payments.Inc()
	}
	return nil
}
