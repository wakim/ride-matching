//go:build e2e

package e2e

import (
	"context"
	"testing"
	"time"

	"ridematching/internal/contracts/events"
	"ridematching/internal/contracts/ride"
	"ridematching/tests/e2e/harness"
)

// TestValkeyRestartMidTrip is Q01 §6.7: Valkey restarts in the middle of a trip
// and the ride still completes, because nothing in Valkey is a source of truth.
func TestValkeyRestartMidTrip(t *testing.T) {
	ctx := t.Context()

	// Postcondition: sim:config is lost with the restart; restore it at the end.
	before, err := env.Sim.Config(ctx)
	if err != nil {
		t.Fatalf("read sim config: %v", err)
	}
	t.Cleanup(func() {
		rctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := env.Sim.SetConfig(rctx, harness.FullPatch(before)); err != nil {
			t.Logf("restore sim config: %v", err)
		}
	})

	rideID, driverID := startRideUntilTripStarted(t, ctx)

	if out, err := env.Kube.Make(ctx, "chaos-valkey"); err != nil {
		t.Fatalf("make chaos-valkey: %v\n%s", err, out)
	}
	if err := env.Kube.WaitRollout(ctx, harness.InfraNamespace, "deployment/valkey", 5*time.Minute); err != nil {
		t.Fatalf("wait valkey: %v", err)
	}

	// The simulator lost sim:config: put the original one back.
	if _, err := env.Sim.SetConfig(ctx, harness.FullPatch(before)); err != nil {
		t.Logf("restore sim config after the Valkey restart: %v", err)
	}

	waitEvent(t, rideID, events.TypeTripCompleted, env.Cfg.T(15*time.Minute)+60*time.Second)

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
	if row.DistM != nil && row.DurS != nil && row.FareCents != nil {
		if want := ride.Fare(*row.DistM, *row.DurS); *row.FareCents != want {
			t.Errorf("fare_cents = %d, want %d (dist %v, dur %v)", *row.FareCents, want, *row.DistM, *row.DurS)
		}
	}
	driver, err := env.PG.Driver(ctx, driverID)
	if err != nil {
		t.Fatalf("read driver: %v", err)
	}
	if driver.Status != "AVAILABLE" || driver.OfferRide != nil {
		t.Errorf("driver %d: status %s offer_ride %v, want AVAILABLE and NULL", driverID, driver.Status, driver.OfferRide)
	}

	harness.CheckEventInvariants(t, env.GW, rideID)
	harness.CheckInvariants(t, ctx, env.PG)
}
