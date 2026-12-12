//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"testing"
	"time"

	"ridematching/internal/contracts/events"
	"ridematching/internal/contracts/ride"
	"ridematching/internal/geo"
	"ridematching/tests/e2e/harness"
)

// TestHappyPathAuto is Q01 §6.1: a full ride in auto mode, from the request to
// the payment, checking the event sequence, Postgres and the simulator.
func TestHappyPathAuto(t *testing.T) {
	ctx := t.Context()

	rideID, driverID := startRideUntilTripStarted(t, ctx)

	waitEvent(t, rideID, events.TypeTripCompleted, env.Cfg.T(15*time.Minute))
	waitEvent(t, rideID, events.TypePaymentCaptured, env.Cfg.T(15*time.Minute))
	// Give the last outbox rows a moment to be published before the asserts.
	if err := harness.Sleep(ctx, 2*time.Second); err != nil {
		t.Fatalf("sleep: %v", err)
	}

	// Event sequence by version.
	assertHappySequence(t, env.GW.Events(rideID))

	// Postgres: the ride, the payment and the driver.
	row, err := env.PG.Ride(ctx, rideID)
	if err != nil {
		t.Fatalf("read ride: %v", err)
	}
	if row.Status != "COMPLETED" {
		t.Errorf("ride status = %s, want COMPLETED", row.Status)
	}
	if row.DistM == nil || *row.DistM <= 0 {
		t.Errorf("dist_m = %v, want > 0", row.DistM)
	}
	if row.DurS == nil || *row.DurS <= 0 {
		t.Errorf("dur_s = %v, want > 0", row.DurS)
	}
	if row.DistM != nil && row.DurS != nil {
		wantFare := ride.Fare(*row.DistM, *row.DurS)
		if row.FareCents == nil || *row.FareCents != wantFare {
			t.Errorf("fare_cents = %v, want %d (dist %v, dur %v)", row.FareCents, wantFare, *row.DistM, *row.DurS)
		}
	}
	if row.FareCents != nil {
		pay, ok, err := env.PG.Payment(ctx, rideID)
		if err != nil {
			t.Fatalf("read payment: %v", err)
		}
		if !ok {
			t.Errorf("no payment row for ride")
		} else {
			if pay.AmountCents != *row.FareCents {
				t.Errorf("payment amount = %d, want fare %d", pay.AmountCents, *row.FareCents)
			}
			if pay.Status != "CAPTURED" {
				t.Errorf("payment status = %s, want CAPTURED", pay.Status)
			}
		}
	}
	driver, err := env.PG.Driver(ctx, driverID)
	if err != nil {
		t.Fatalf("read driver: %v", err)
	}
	if driver.Status != "AVAILABLE" {
		t.Errorf("driver status = %s, want AVAILABLE", driver.Status)
	}
	if driver.OfferRide != nil {
		t.Errorf("driver offer_ride = %s, want NULL", *driver.OfferRide)
	}
	// Sanity of the Processor's distance sum against the straight line.
	if row.DistM != nil {
		straight := geo.Haversine(row.Pickup, row.Dest)
		if straight <= 0 {
			t.Errorf("haversine(pickup, dest) = 0")
		} else if *row.DistM < 0.8*straight || *row.DistM > 2*straight {
			t.Errorf("dist_m = %.0f, want between 0.8x and 2x haversine %.0f", *row.DistM, straight)
		}
	}

	// The simulator resumes cruising without ride_id after TripCompleted.
	if err := env.GW.WaitPositionWithoutRide(ctx, events.EntityID(events.KindDriver, driverID),
		env.Cfg.T(10*time.Second)); err != nil {
		t.Errorf("driver position after the trip: %v", err)
	}

	harness.CheckEventInvariants(t, env.GW, rideID)
	harness.CheckInvariants(t, ctx, env.PG)
}

// startRideUntilTripStarted requests a ride in auto mode (checking the
// idempotency of the key), accepts the offers and starts the trip. It returns
// the ride id and the assigned driver.
func startRideUntilTripStarted(t *testing.T, ctx context.Context) (string, int) {
	t.Helper()
	passenger, err := harness.IdlePassenger(ctx, env.GW, env.API)
	if err != nil {
		t.Fatalf("choose a passenger: %v", err)
	}
	pickup := passenger.Pos
	dest := destinationFor(t, pickup)

	rideID, key := requestRide(t, ctx, passenger.ID, pickup, dest)

	// Idempotency: the same key returns the same ride with 200.
	againID, res, err := env.API.RequestRide(ctx, key, passenger.ID, pickup, dest)
	if err != nil {
		t.Fatalf("repeat ride request: %v", err)
	}
	if res.Status != http.StatusOK {
		t.Errorf("repeat ride request: %s, want HTTP 200", res)
	}
	if againID != rideID {
		t.Errorf("repeat ride request returned ride %s, want %s", againID, rideID)
	}

	stop := harness.AutoAccept(ctx, t, env.API, env.GW, []string{rideID}, harness.AcceptAll)
	defer stop()

	assignedEnv := waitEvent(t, rideID, events.TypeDriverAssigned, env.Cfg.T(60*time.Second))
	var assigned events.DriverAssigned
	if err := events.Decode(assignedEnv, &assigned); err != nil {
		t.Fatalf("decode DriverAssigned: %v", err)
	}

	waitEvent(t, rideID, events.TypeDriverArrived, env.Cfg.T(10*time.Minute))

	startRes, err := env.API.Start(ctx, rideID)
	if err != nil {
		t.Fatalf("start ride: %v", err)
	}
	if startRes.Status != http.StatusOK {
		t.Fatalf("start ride: %s", startRes)
	}
	waitEvent(t, rideID, events.TypeTripStarted, env.Cfg.T(60*time.Second))
	return rideID, assigned.DriverID
}

// assertHappySequence checks the Q01 §6.1 type sequence by version.
func assertHappySequence(t *testing.T, envs []events.Envelope) {
	t.Helper()
	const (
		stageCreated = iota
		stageMatching
		stageAssigned
		stageArrived
		stageStarted
		stageCompleted
		stagePaid
	)
	stage := stageCreated
	offers := 0
	for _, e := range envs {
		switch stage {
		case stageCreated:
			if e.Type != events.TypeRideCreated {
				t.Errorf("first stage: got %s, want RideCreated", e.Type)
				return
			}
			stage = stageMatching
		case stageMatching:
			switch e.Type {
			case events.TypeDriverOffered:
				offers++
			case events.TypeOfferExpired, events.TypeOfferRejected:
			case events.TypeDriverAssigned:
				stage = stageAssigned
			default:
				t.Errorf("while matching: unexpected %s", e.Type)
				return
			}
		case stageAssigned:
			if e.Type != events.TypeDriverArrived {
				t.Errorf("after assignment: got %s, want DriverArrived", e.Type)
				return
			}
			stage = stageArrived
		case stageArrived:
			if e.Type != events.TypeTripStarted {
				t.Errorf("after arrival: got %s, want TripStarted", e.Type)
				return
			}
			stage = stageStarted
		case stageStarted:
			if e.Type != events.TypeTripCompleted {
				t.Errorf("after start: got %s, want TripCompleted", e.Type)
				return
			}
			stage = stageCompleted
		case stageCompleted:
			if e.Type != events.TypePaymentCaptured {
				t.Errorf("after completion: got %s, want PaymentCaptured", e.Type)
				return
			}
			stage = stagePaid
		case stagePaid:
			t.Errorf("unexpected event after PaymentCaptured: %s", e.Type)
		}
	}
	if offers == 0 {
		t.Errorf("no DriverOffered event")
	}
	if stage != stagePaid {
		t.Errorf("event sequence stopped at stage %d, want the payment", stage)
	}
}
