//go:build e2e

package e2e

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/events"
	"ridematching/tests/e2e/harness"
)

// TestDuplicateAccept is Q01 §6.3: two accepts of the same offer in parallel
// produce a single assignment in the gateway and in the topic.
func TestDuplicateAccept(t *testing.T) {
	ctx := t.Context()

	offsets, err := env.Redpanda.EndOffsets(ctx)
	if err != nil {
		t.Fatalf("end offsets: %v", err)
	}

	passenger, err := harness.IdlePassenger(ctx, env.GW, env.API)
	if err != nil {
		t.Fatalf("choose a passenger: %v", err)
	}
	rideID, _ := requestRide(t, ctx, passenger.ID, passenger.Pos, destinationFor(t, passenger.Pos))

	offer := offerOf(t, waitEvent(t, rideID, events.TypeDriverOffered, env.Cfg.T(60*time.Second)))

	driverToken, err := env.API.Token(ctx, "driver", offer.DriverID)
	if err != nil {
		t.Fatalf("driver token: %v", err)
	}

	var (
		results [2]harness.APIResult
		mu      sync.Mutex
		wg      sync.WaitGroup
	)
	start := make(chan struct{})
	for i := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			res, _, err := env.API.AcceptWithToken(ctx, driverToken, offer.OfferID)
			if err != nil {
				res = harness.APIResult{Status: 0, Code: "transport", Message: err.Error()}
			}
			mu.Lock()
			results[i] = res
			mu.Unlock()
		}(i)
	}
	close(start)
	wg.Wait()

	accepted := 0
	for i, res := range results {
		switch {
		case res.Status == http.StatusOK:
			accepted++
		case res.Status == http.StatusConflict && res.Code == api.ErrOfferNotCurrent:
		default:
			t.Errorf("accept %d: %s, want 200 ASSIGNED or 409 offer_not_current", i, res)
		}
	}
	if accepted == 0 {
		t.Errorf("no accept returned 200")
	}

	// The gateway must deliver exactly one DriverAssigned for the ride.
	distinct := make(map[string]bool)
	for _, ev := range env.GW.Events(rideID) {
		if ev.Type == events.TypeDriverAssigned {
			distinct[ev.EventID] = true
		}
	}
	if len(distinct) != 1 {
		t.Errorf("gateway: %d distinct DriverAssigned events, want 1", len(distinct))
	}

	// The topic must carry exactly one DriverAssigned for the ride too
	// (duplicates of the same event_id are allowed).
	if err := harness.Sleep(ctx, 2*time.Second); err != nil {
		t.Fatalf("sleep: %v", err)
	}
	records, err := env.Redpanda.ConsumeRideEvents(ctx, offsets, 3*time.Second)
	if err != nil {
		t.Fatalf("consume ride-events: %v", err)
	}
	harness.DumpJSON(t, t.Name()+"-rpk", records)
	topicAssigned := make(map[string]bool)
	for _, rec := range records {
		if rec.Envelope.RideID == rideID && rec.Envelope.Type == events.TypeDriverAssigned {
			topicAssigned[rec.Envelope.EventID] = true
		}
	}
	if len(topicAssigned) != 1 {
		t.Errorf("topic: %d distinct DriverAssigned events, want 1", len(topicAssigned))
	}

	// The offer itself ended ACCEPTED.
	offers, err := env.PG.Offers(ctx, rideID)
	if err != nil {
		t.Fatalf("read offers: %v", err)
	}
	found := false
	for _, o := range offers {
		if o.ID == offer.OfferID {
			found = true
			if o.Status != "ACCEPTED" {
				t.Errorf("offer %s status = %s, want ACCEPTED", o.ID, o.Status)
			}
		}
	}
	if !found {
		t.Errorf("offer %s not found in Postgres", offer.OfferID)
	}

	harness.CheckEventInvariants(t, env.GW, rideID)
	harness.CheckInvariants(t, ctx, env.PG)
}
