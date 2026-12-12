//go:build e2e

package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ridematching/internal/contracts/events"
)

type sqlInvariant struct {
	Name  string
	Query string
}

// sqlInvariants are I1-I7 of task Q01 §5. Any returned row is a violation.
var sqlInvariants = []sqlInvariant{
	{
		Name: "I1 driver in two active rides",
		Query: `
SELECT driver_id, array_agg(id) FROM rides
 WHERE status IN ('ASSIGNED','ARRIVED','IN_PROGRESS') AND driver_id IS NOT NULL
 GROUP BY driver_id HAVING count(*) > 1`,
	},
	{
		Name: "I2 active ride with inconsistent driver",
		Query: `
SELECT r.id, r.driver_id, d.status, d.offer_ride, d.fence, r.fence
  FROM rides r JOIN drivers d ON d.id = r.driver_id
 WHERE r.status IN ('ASSIGNED','ARRIVED','IN_PROGRESS')
   AND (d.status <> 'ON_TRIP' OR d.offer_ride IS DISTINCT FROM r.id OR d.fence <> r.fence)`,
	},
	{
		Name: "I3 ON_TRIP driver without an active ride",
		Query: `
SELECT d.id, d.offer_ride FROM drivers d
 WHERE d.status = 'ON_TRIP'
   AND NOT EXISTS (SELECT 1 FROM rides r WHERE r.id = d.offer_ride
                   AND r.status IN ('ASSIGNED','ARRIVED','IN_PROGRESS'))`,
	},
	{
		Name: "I4 more than one pending unexpired offer per driver",
		Query: `
SELECT driver_id, count(*) FROM offers
 WHERE status = 'PENDING' AND expires_at > now()
 GROUP BY driver_id HAVING count(*) > 1`,
	},
	{
		Name: "I5 more than one accepted offer per ride",
		Query: `
SELECT ride_id, count(*) FROM offers WHERE status = 'ACCEPTED' GROUP BY ride_id HAVING count(*) > 1`,
	},
	{
		Name: "I6 duplicated version in the outbox",
		Query: `
SELECT ride_id, version, count(*) FROM outbox GROUP BY 1, 2 HAVING count(*) > 1`,
	},
	{
		Name: "I7 outbox not drained",
		Query: `
SELECT count(*) FROM outbox WHERE published_at IS NULL AND created_at < now() - interval '10 seconds' HAVING count(*) > 0`,
	},
}

// SQLInvariants runs I1-I7 and returns a single error listing every violated
// row.
func SQLInvariants(ctx context.Context, pg *PG) error {
	var problems []string
	for _, inv := range sqlInvariants {
		rows, err := pg.QueryViolations(ctx, inv.Query)
		if err != nil {
			return fmt.Errorf("%s: %w", inv.Name, err)
		}
		for _, row := range rows {
			problems = append(problems, fmt.Sprintf("%s: %s", inv.Name, row))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("invariant violations:\n%s", strings.Join(problems, "\n"))
	}
	return nil
}

// CheckInvariants waits 2 s for the relay and runs I1-I7, failing the test with
// every violated row. Call it at the end of each scenario.
func CheckInvariants(t *testing.T, ctx context.Context, pg *PG) {
	t.Helper()
	if err := Sleep(ctx, 2*time.Second); err != nil {
		t.Fatalf("wait before invariants: %v", err)
	}
	if err := SQLInvariants(ctx, pg); err != nil {
		t.Error(err)
	}
}

// DumpJSON writes value as indented JSON to tests/e2e/out/<name>.json when the
// test failed (no-op otherwise). The directory is git-ignored; the suite keeps
// the event timeline, Postgres rows and rpk output there for debugging.
func DumpJSON(t *testing.T, name string, value any) {
	t.Helper()
	if !t.Failed() {
		return
	}
	root, err := RepoRoot()
	if err != nil {
		t.Logf("cannot locate the repository root for the failure artifacts: %v", err)
		return
	}
	dir := filepath.Join(root, "tests", "e2e", "out")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Logf("cannot create %s: %v", dir, err)
		return
	}
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Logf("cannot marshal the failure artifacts of %s: %v", name, err)
		return
	}
	path := filepath.Join(dir, strings.ReplaceAll(name, "/", "_")+".json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Logf("cannot write %s: %v", path, err)
		return
	}
	t.Logf("failure artifacts written to %s", path)
}

// CheckEventInvariants validates, per ride, the envelope invariants of Q01 §5:
// strictly increasing versions in arrival order, the first event RideCreated
// with version 1, at most one DriverAssigned and never DriverAssigned plus
// OfferExpired for the same offer_id.
func CheckEventInvariants(t *testing.T, gw *Gateway, rideIDs ...string) {
	t.Helper()
	for _, rideID := range rideIDs {
		envs := gw.Events(rideID)
		if len(envs) == 0 {
			t.Errorf("ride %s: no ride_event received on the gateway", rideID)
			continue
		}
		prevVersion := 0
		assigned := 0
		expiredOffers := make(map[string]int)
		assignedOffers := make(map[string]int)
		for i, env := range envs {
			if env.Version <= prevVersion {
				t.Errorf("ride %s: version %d after %d (event %s %s)",
					rideID, env.Version, prevVersion, env.Type, env.EventID)
			}
			prevVersion = env.Version
			if i == 0 && (env.Type != events.TypeRideCreated || env.Version != 1) {
				t.Errorf("ride %s: first event is %s v%d, want RideCreated v1",
					rideID, env.Type, env.Version)
			}
			switch env.Type {
			case events.TypeDriverAssigned:
				var p events.DriverAssigned
				if err := events.Decode(env, &p); err == nil {
					assigned++
					assignedOffers[p.OfferID]++
				}
			case events.TypeOfferExpired:
				var p events.OfferExpired
				if err := events.Decode(env, &p); err == nil {
					expiredOffers[p.OfferID]++
				}
			}
		}
		if assigned > 1 {
			t.Errorf("ride %s: %d DriverAssigned events, want at most 1", rideID, assigned)
		}
		for offerID := range assignedOffers {
			if expiredOffers[offerID] > 0 {
				t.Errorf("ride %s: offer %s is both DriverAssigned and OfferExpired", rideID, offerID)
			}
		}
	}
}
