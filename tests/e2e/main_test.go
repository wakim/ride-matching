//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/events"
	"ridematching/internal/contracts/ride"
	"ridematching/internal/geo"
	"ridematching/tests/e2e/harness"
)

// env is the process-wide harness assembled by TestMain.
var env *harness.Env

func TestMain(m *testing.M) {
	os.Exit(runMain(m))
}

func runMain(m *testing.M) int {
	cfg := harness.LoadConfig()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	e, err := harness.NewEnv(ctx, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cluster is not ready: %v\n", err)
		return 1
	}
	defer e.Close()
	if err := e.Ready(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "cluster is not ready: %v\n", err)
		return 1
	}
	env = e
	fmt.Printf("e2e: TIME_WARP=%v rideapi=%s gateway_ws=%s gateway_pod=%s kubectl=%s\n",
		cfg.TimeWarp, cfg.RideAPIURL, cfg.GatewayWS, e.GW.Hello().Pod, cfg.Kubectl)

	code := m.Run()

	// Final invariant check of the whole suite (Q01 §5).
	if err := harness.Sleep(ctx, 2*time.Second); err == nil {
		if err := harness.SQLInvariants(ctx, e.PG); err != nil {
			fmt.Fprintf(os.Stderr, "final invariants: %v\n", err)
			if code == 0 {
				code = 1
			}
		}
	}
	return code
}

// requestRide creates a ride with a unique idempotency key and cancels it in
// the cleanup when it is not terminal yet. It returns the ride id and the key.
func requestRide(t *testing.T, ctx context.Context, passengerID int, pickup, dest geo.LatLng) (string, string) {
	t.Helper()
	key := fmt.Sprintf("e2e-%s-%s", t.Name(), uuid.NewString())
	rideID, res, err := env.API.RequestRide(ctx, key, passengerID, pickup, dest)
	if err != nil {
		t.Fatalf("request ride: %v", err)
	}
	if res.Status != http.StatusCreated {
		t.Fatalf("request ride: %s", res)
	}
	t.Cleanup(func() {
		if t.Failed() {
			dumpRideArtifacts(t, rideID)
		}
		cancelRideIfActive(t, rideID)
	})
	return rideID, key
}

// dumpRideArtifacts saves the gateway timeline and the Postgres rows of a ride
// when its test failed (tests/e2e/out, git-ignored).
func dumpRideArtifacts(t *testing.T, rideID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	artifacts := map[string]any{"ride_id": rideID, "events": env.GW.Events(rideID)}
	if row, err := env.PG.Ride(ctx, rideID); err == nil {
		artifacts["ride"] = row
	}
	if offers, err := env.PG.Offers(ctx, rideID); err == nil {
		artifacts["offers"] = offers
	}
	harness.DumpJSON(t, t.Name()+"-"+rideID, artifacts)
}

// cancelRideIfActive cancels the ride unless it is already terminal. It uses a
// fresh context because t.Context is canceled before the cleanup runs.
func cancelRideIfActive(t *testing.T, rideID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	row, err := env.PG.Ride(ctx, rideID)
	if err != nil {
		t.Logf("cleanup ride %s: %v", rideID, err)
		return
	}
	switch row.Status {
	case "COMPLETED", string(ride.StatusCancelled), "NO_SHOW", "NO_DRIVER":
		return
	}
	res, err := env.API.Cancel(ctx, rideID, "e2e cleanup")
	if err != nil {
		t.Logf("cleanup ride %s: %v", rideID, err)
		return
	}
	if !res.OK() && res.Code != api.ErrInvalidState {
		t.Logf("cleanup ride %s: %s", rideID, res)
	}
}

// waitEvent waits for an event type on the gateway, failing the test on
// timeout.
func waitEvent(t *testing.T, rideID string, typ events.EventType, timeout time.Duration) events.Envelope {
	t.Helper()
	ev, err := env.GW.WaitEvent(t.Context(), rideID, typ, timeout)
	if err != nil {
		t.Fatalf("wait %s on ride %s: %v (events: %v)", typ, rideID, err, eventTypes(env.GW.Events(rideID)))
	}
	return ev
}

// waitEventWhere is waitEvent with a predicate.
func waitEventWhere(t *testing.T, rideID string, timeout time.Duration, match func(events.Envelope) bool) events.Envelope {
	t.Helper()
	ev, err := env.GW.WaitEventWhere(t.Context(), rideID, timeout, match)
	if err != nil {
		t.Fatalf("wait matching event on ride %s: %v (events: %v)", rideID, err, eventTypes(env.GW.Events(rideID)))
	}
	return ev
}

func eventTypes(envs []events.Envelope) []string {
	out := make([]string, 0, len(envs))
	for _, e := range envs {
		out = append(out, fmt.Sprintf("%s(v%d)", e.Type, e.Version))
	}
	return out
}

// offerOf decodes a DriverOffered event.
func offerOf(t *testing.T, ev events.Envelope) events.DriverOffered {
	t.Helper()
	var offer events.DriverOffered
	if err := events.Decode(ev, &offer); err != nil {
		t.Fatalf("decode DriverOffered: %v", err)
	}
	return offer
}

// destinationFor picks the position of a passenger 1.5-3 km from pickup (a
// point on a road) or falls back to a point 2 km away.
func destinationFor(t *testing.T, pickup geo.LatLng) geo.LatLng {
	t.Helper()
	if passenger, ok := harness.PassengerAtDistance(env.GW, pickup, 1500, 3000); ok {
		return passenger.Pos
	}
	t.Logf("no passenger 1.5-3 km from the pickup: using a point 2 km away")
	return harness.PointNear(pickup, 2000, 90)
}
