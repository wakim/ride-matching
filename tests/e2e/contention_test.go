//go:build e2e

package e2e

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"ridematching/internal/contracts/api"
	"ridematching/tests/e2e/harness"
)

// TestContentionOneCar is Q01 §6.2: two rides request the same isolated car at
// the same time; exactly one gets it, with no overlapping offers and a strictly
// increasing fence.
func TestContentionOneCar(t *testing.T) {
	ctx := t.Context()
	since := time.Now()

	harness.SetSimConfig(t, ctx, env.Sim, api.SimConfigPatch{ActiveDrivers: harness.Ptr(30)})
	// Let the drivers above the new limit go stale (DRIVER_STALE_S = 30 s).
	if err := harness.Sleep(ctx, 35*time.Second); err != nil {
		t.Fatalf("sleep: %v", err)
	}

	snap, err := env.API.Snapshot(ctx)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	driver, ok := harness.IsolatedDriver(env.GW, snap, 1200)
	if !ok {
		t.Skip("no isolated driver: every available car has another one closer than 1200 m")
	}

	passengers, err := harness.IdlePassengers(ctx, env.GW, env.API, 2)
	if err != nil {
		t.Fatalf("choose passengers: %v", err)
	}
	pickup := harness.PointNear(driver.Pos, 30, 90)
	pickup2 := harness.PointNear(pickup, 5, 180)
	dest := destinationFor(t, pickup)
	dest2 := destinationFor(t, pickup2)

	keys := make([]string, 2)
	rideIDs := make([]string, 2)
	errs := make([]error, 2)
	var results [2]harness.APIResult
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			keys[i] = fmt.Sprintf("e2e-%s-%d-%s", t.Name(), i, uuid.NewString())
			pickupI, destI := pickup, dest
			if i == 1 {
				pickupI, destI = pickup2, dest2
			}
			rideIDs[i], results[i], errs[i] = env.API.RequestRide(ctx, keys[i], passengers[i].ID, pickupI, destI)
		}(i)
	}
	close(start)
	wg.Wait()
	for _, id := range rideIDs {
		if id != "" {
			t.Cleanup(func() { cancelRideIfActive(t, id) })
		}
	}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("request ride %d: %v", i, err)
		}
		if results[i].Status != 201 {
			t.Fatalf("request ride %d: %s", i, results[i])
		}
	}

	stop := harness.AutoAccept(ctx, t, env.API, env.GW, rideIDs, harness.AcceptAll)
	defer stop()

	// Both rides must leave the matching state: ASSIGNED, NO_DRIVER or beyond.
	timeout := env.Cfg.T(50*time.Second) + 30*time.Second
	err = harness.Eventually(ctx, timeout, time.Second, func() error {
		for _, id := range rideIDs {
			row, err := env.PG.Ride(ctx, id)
			if err != nil {
				return err
			}
			if row.Status == "REQUESTED" || row.Status == "MATCHING" {
				return fmt.Errorf("ride %s is still %s", id, row.Status)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("wait matching outcome: %v", err)
	}

	var withDriver int
	for _, id := range rideIDs {
		row, err := env.PG.Ride(ctx, id)
		if err != nil {
			t.Fatalf("read ride: %v", err)
		}
		if row.DriverID != nil && *row.DriverID == driver.ID {
			withDriver++
		}
	}
	if withDriver != 1 {
		t.Errorf("%d rides got driver %d, want exactly 1", withDriver, driver.ID)
	}

	// The offers for the driver never overlap and the fence increases.
	offers, err := env.PG.OffersByDriverSince(ctx, driver.ID, since)
	if err != nil {
		t.Fatalf("read offers: %v", err)
	}
	for i := 1; i < len(offers); i++ {
		prev, cur := offers[i-1], offers[i]
		if cur.CreatedAt.Before(prev.ExpiresAt) {
			t.Errorf("offers for driver %d overlap: %s (expires %s) and %s (created %s)",
				driver.ID, prev.ID, prev.ExpiresAt, cur.ID, cur.CreatedAt)
		}
		if cur.Fence <= prev.Fence {
			t.Errorf("fence of driver %d did not increase: %s has %d after %d",
				driver.ID, cur.ID, cur.Fence, prev.Fence)
		}
	}

	harness.CheckEventInvariants(t, env.GW, rideIDs...)
	harness.CheckInvariants(t, ctx, env.PG)
}
