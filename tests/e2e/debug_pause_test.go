//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/valkeyx"
	"ridematching/tests/e2e/harness"
)

// TestDebugPauseFence is Q01 §6.5: the global debug pause freezes ReserveDriver
// after the Valkey lock and before the Postgres UPDATE, the lock expires, a
// second ride takes it, and Postgres still lets exactly one of them win.
func TestDebugPauseFence(t *testing.T) {
	ctx := t.Context()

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
	lockKey := valkeyx.KeyDriverLock(driver.ID)

	reserveBefore := sumWorkerMetric(t, ctx, "rm_worker_reserve_total", `result="taken"`)
	pauseBlockedBefore := sumWorkerMetric(t, ctx, "rm_worker_pause_blocked_total", "")
	fenceBefore, err := env.PG.DriverFence(ctx, driver.ID)
	if err != nil {
		t.Fatalf("read fence: %v", err)
	}

	if err := env.Worker.Pause(ctx, 35); err != nil {
		t.Fatalf("POST /debug/pause: %v", err)
	}
	t0 := time.Now()

	// The global deadline is stored in Valkey, roughly 35 s from now.
	untilRaw, ok := valkeyGet(t, ctx, valkeyx.KeyDebugPauseUntilMs)
	if !ok {
		t.Fatalf("%s not set after POST /debug/pause", valkeyx.KeyDebugPauseUntilMs)
	}
	untilMs, err := strconv.ParseInt(untilRaw, 10, 64)
	if err != nil {
		t.Fatalf("parse %s = %q: %v", valkeyx.KeyDebugPauseUntilMs, untilRaw, err)
	}
	if delta := time.Duration(untilMs-t0.UnixMilli()) * time.Millisecond; delta < 30*time.Second || delta > 40*time.Second {
		t.Errorf("pause deadline is %s away, want about 35 s", delta)
	}

	// Ride A: takes the lock and freezes before the UPDATE.
	passengerA, err := harness.IdlePassenger(ctx, env.GW, env.API)
	if err != nil {
		t.Fatalf("choose passenger A: %v", err)
	}
	pickup := harness.PointNear(driver.Pos, 30, 90)
	rideA, _ := requestRide(t, ctx, passengerA.ID, pickup, destinationFor(t, pickup))
	stopA := harness.AutoAccept(ctx, t, env.API, env.GW, []string{rideA}, harness.AcceptAll)
	defer stopA()

	if err := harness.Eventually(ctx, 10*time.Second, 500*time.Millisecond, func() error {
		value, ok := valkeyGet(t, ctx, lockKey)
		if !ok {
			return errors.New("lock not set yet")
		}
		if value != rideA {
			return fmt.Errorf("lock held by %s", value)
		}
		return nil
	}); err != nil {
		t.Fatalf("ride A did not take %s: %v", lockKey, err)
	}

	// At t0+29 s the pause is still active: no offer for A yet.
	if err := harness.Sleep(ctx, time.Until(t0.Add(29*time.Second))); err != nil {
		t.Fatalf("sleep: %v", err)
	}
	if hasEventType(env.GW.Events(rideA), events.TypeDriverOffered) {
		t.Errorf("ride A received DriverOffered before the pause ended")
	}

	// At t0+31 s A's lock (TTL 30 s) is gone; ride B takes it.
	if err := harness.Sleep(ctx, time.Until(t0.Add(31*time.Second))); err != nil {
		t.Fatalf("sleep: %v", err)
	}
	passengerB, err := harness.IdlePassenger(ctx, env.GW, env.API)
	if err != nil {
		t.Fatalf("choose passenger B: %v", err)
	}
	rideB, _ := requestRide(t, ctx, passengerB.ID, pickup, destinationFor(t, pickup))
	stopB := harness.AutoAccept(ctx, t, env.API, env.GW, []string{rideB}, harness.AcceptAll)
	defer stopB()

	if err := harness.Eventually(ctx, 10*time.Second, 500*time.Millisecond, func() error {
		value, ok := valkeyGet(t, ctx, lockKey)
		if !ok {
			return errors.New("lock not set yet")
		}
		if value != rideB {
			return fmt.Errorf("lock held by %s", value)
		}
		return nil
	}); err != nil {
		t.Fatalf("ride B did not take %s after A's lock expired: %v", lockKey, err)
	}

	// After the pause both wake up; wait for the matching to settle.
	if err := harness.Sleep(ctx, time.Until(t0.Add(35*time.Second))); err != nil {
		t.Fatalf("sleep: %v", err)
	}
	if err := harness.Eventually(ctx, 30*time.Second, time.Second, func() error {
		for _, id := range []string{rideA, rideB} {
			row, err := env.PG.Ride(ctx, id)
			if err != nil {
				return err
			}
			if row.Status == "REQUESTED" || row.Status == "MATCHING" {
				return fmt.Errorf("ride %s is still %s", id, row.Status)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("wait matching outcome: %v", err)
	}

	// Exactly one offer for the driver, from A or B.
	offers, err := env.PG.OffersByDriverSince(ctx, driver.ID, t0)
	if err != nil {
		t.Fatalf("read offers: %v", err)
	}
	if len(offers) != 1 {
		t.Errorf("%d offers for driver %d since the pause, want exactly 1: %+v", len(offers), driver.ID, offers)
	}
	winner := ""
	if len(offers) > 0 {
		winner = offers[0].RideID
	}
	t.Logf("driver %d won by ride %s (A=%s, B=%s)", driver.ID, winner, rideA, rideB)
	if winner != rideA && winner != rideB {
		t.Errorf("winning ride %q is neither A nor B", winner)
	}

	// The fence grew exactly once.
	fenceAfter, err := env.PG.DriverFence(ctx, driver.ID)
	if err != nil {
		t.Fatalf("read fence: %v", err)
	}
	if fenceAfter != fenceBefore+1 {
		t.Errorf("driver fence %d -> %d, want exactly +1", fenceBefore, fenceAfter)
	}

	// Postgres decided once: the winner reserved, the loser got ErrDriverTaken.
	// The blocked counter grew once per frozen reservation.
	reserveAfter := sumWorkerMetric(t, ctx, "rm_worker_reserve_total", `result="taken"`)
	if grown := reserveAfter - reserveBefore; grown < 1 {
		t.Errorf("rm_worker_reserve_total{result=taken} grew by %v, want >= 1", grown)
	}
	pauseBlockedAfter := sumWorkerMetric(t, ctx, "rm_worker_pause_blocked_total", "")
	if grown := pauseBlockedAfter - pauseBlockedBefore; grown < 2 {
		t.Errorf("rm_worker_pause_blocked_total grew by %v, want >= 2", grown)
	}

	// No offer was reserved during the pause itself.
	windowStart := t0.Add(1 * time.Second)
	windowEnd := t0.Add(34 * time.Second)
	for _, rideID := range []string{rideA, rideB} {
		for _, ev := range env.GW.Events(rideID) {
			if ev.Type != events.TypeDriverOffered {
				continue
			}
			if ev.OccurredAt.After(windowStart) && ev.OccurredAt.Before(windowEnd) {
				t.Errorf("ride %s got DriverOffered at %s, inside the pause window",
					rideID, ev.OccurredAt.Format(time.RFC3339Nano))
			}
		}
	}

	harness.CheckEventInvariants(t, env.GW, rideA, rideB)
	harness.CheckInvariants(t, ctx, env.PG)
}

// sumWorkerMetric scrapes one worker metric over every worker pod.
func sumWorkerMetric(t *testing.T, ctx context.Context, metric, labelFilter string) float64 {
	t.Helper()
	value, err := harness.SumMetricAcrossPods(ctx, env.Kube, harness.Namespace, harness.SelectorWorker, metric, labelFilter)
	if err != nil {
		t.Fatalf("scrape %s%s: %v", metric, labelFilter, err)
	}
	return value
}

// valkeyGet reads a key from the Valkey pod (valkey-cli in the valkey
// container).
func valkeyGet(t *testing.T, ctx context.Context, key string) (string, bool) {
	t.Helper()
	pod, err := env.Kube.FirstPod(ctx, harness.InfraNamespace, harness.SelectorValkey)
	if err != nil {
		t.Fatalf("find valkey pod: %v", err)
	}
	out, err := env.Kube.ExecIn(ctx, harness.InfraNamespace, pod, "valkey", "valkey-cli", "GET", key)
	if err != nil {
		t.Fatalf("valkey-cli GET %s: %v", key, err)
	}
	value := strings.TrimSpace(out)
	if value == "" || value == "(nil)" {
		return "", false
	}
	return value, true
}

func hasEventType(envs []events.Envelope, typ events.EventType) bool {
	for _, ev := range envs {
		if ev.Type == typ {
			return true
		}
	}
	return false
}
