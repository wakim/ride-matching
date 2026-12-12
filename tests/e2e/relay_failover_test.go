//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ridematching/tests/e2e/harness"
)

// TestRelayLeaderKill is Q01 §6.6: killing the relay leader in the middle of
// the traffic loses no outbox event, allows duplicates in the topic, delivers
// each event once on the gateway and never shows two leaders.
func TestRelayLeaderKill(t *testing.T) {
	ctx := t.Context()

	offsets, err := env.Redpanda.EndOffsets(ctx)
	if err != nil {
		t.Fatalf("end offsets: %v", err)
	}

	// Sample the leader gauge every second for the whole test.
	sampleCtx, stopSampling := context.WithCancel(ctx)
	samples := make(chan leaderSample, 256)
	var sampleWG sync.WaitGroup
	sampleWG.Add(1)
	go func() {
		defer sampleWG.Done()
		sampleRelayLeaders(sampleCtx, samples)
	}()

	passengers, err := harness.IdlePassengers(ctx, env.GW, env.API, 20)
	if err != nil {
		t.Fatalf("choose passengers: %v", err)
	}

	rideIDs := make([]string, 0, 20)
	var cancelWG sync.WaitGroup
	for i := range 20 {
		rideID, _ := requestRide(t, ctx, passengers[i].ID, passengers[i].Pos, destinationFor(t, passengers[i].Pos))
		rideIDs = append(rideIDs, rideID)
		cancelWG.Add(1)
		go func(id string) {
			defer cancelWG.Done()
			if err := harness.Sleep(ctx, time.Duration(1+rand.IntN(3))*time.Second); err != nil {
				return
			}
			if res, err := env.API.Cancel(ctx, id, "relay failover traffic"); err != nil {
				t.Logf("cancel %s: %v", id, err)
			} else if !res.OK() {
				t.Logf("cancel %s: %s", id, res)
			}
		}(rideID)
		if i == 7 {
			// t = 8 s: kill the leader in the middle of the traffic.
			if out, err := env.Kube.Make(ctx, "chaos-relay"); err != nil {
				t.Errorf("make chaos-relay: %v\n%s", err, out)
			}
		}
		if err := harness.Sleep(ctx, time.Second); err != nil {
			t.Fatalf("sleep: %v", err)
		}
	}
	cancelWG.Wait()

	// I7: the outbox drains once the new leader is publishing.
	if err := harness.Eventually(ctx, 60*time.Second, 2*time.Second, func() error {
		n, err := env.PG.Count(ctx, `SELECT count(*) FROM outbox WHERE published_at IS NULL AND created_at < now() - interval '10 seconds'`)
		if err != nil {
			return err
		}
		if n != 0 {
			return fmt.Errorf("%d outbox rows still unpublished after 10 s", n)
		}
		return nil
	}); err != nil {
		t.Fatalf("outbox not drained: %v", err)
	}

	// The comparison below needs every row of these rides published, not only
	// the ones older than the I7 tolerance.
	if err := harness.Eventually(ctx, 30*time.Second, time.Second, func() error {
		n, err := env.PG.Count(ctx,
			`SELECT count(*) FROM outbox WHERE ride_id = ANY($1::uuid[]) AND published_at IS NULL`, rideIDs)
		if err != nil {
			return err
		}
		if n != 0 {
			return fmt.Errorf("%d outbox rows of the test rides are still unpublished", n)
		}
		return nil
	}); err != nil {
		t.Fatalf("outbox of the test rides not fully published: %v", err)
	}

	// Topic: no outbox event lost; duplicates are allowed and counted.
	records, err := env.Redpanda.ConsumeRideEvents(ctx, offsets, 5*time.Second)
	if err != nil {
		t.Fatalf("consume ride-events: %v", err)
	}
	harness.DumpJSON(t, t.Name()+"-rpk", records)
	outbox, err := env.PG.OutboxForRides(ctx, rideIDs)
	if err != nil {
		t.Fatalf("read outbox: %v", err)
	}
	topicCount := make(map[string]int, len(records))
	for _, rec := range records {
		topicCount[rec.Envelope.EventID]++
	}
	duplicates := 0
	for _, row := range outbox {
		got := topicCount[row.EventID]
		if got == 0 {
			t.Errorf("event %s (%s v%d, ride %s) is in the outbox but not in the topic",
				row.EventID, row.Type, row.Version, row.RideID)
		}
		if got > 1 {
			duplicates += got - 1
		}
	}
	t.Logf("topic: %d records for %d outbox events, %d duplicate deliveries",
		len(records), len(outbox), duplicates)

	// Let the gateway consume the last records before checking it.
	if err := harness.Sleep(ctx, 2*time.Second); err != nil {
		t.Fatalf("sleep: %v", err)
	}

	// Gateway: deduplicated by event_id, versions increasing per ride.
	for _, rideID := range rideIDs {
		if n := env.GW.DuplicatesFor(rideID); n != 0 {
			t.Errorf("gateway delivered %d duplicate events for ride %s", n, rideID)
		}
	}
	harness.CheckEventInvariants(t, env.GW, rideIDs...)

	// At no point were there two relay leaders.
	stopSampling()
	sampleWG.Wait()
	close(samples)
	maxLeaders := 0.0
	errors := 0
	for sample := range samples {
		if sample.sum > maxLeaders {
			maxLeaders = sample.sum
		}
		if sample.err != nil {
			errors++
		}
	}
	if maxLeaders > 1 {
		t.Errorf("observed %v relay leaders at the same time, want <= 1", maxLeaders)
	}
	t.Logf("leader samples: max %v, %d samples with scrape errors", maxLeaders, errors)

	harness.CheckInvariants(t, ctx, env.PG)
}

type leaderSample struct {
	sum float64
	err error
}

// sampleRelayLeaders scrapes rm_relay_is_leader from every relay pod once per
// second, keeping one port-forward per pod for the duration.
func sampleRelayLeaders(ctx context.Context, out chan<- leaderSample) {
	forwards := make(map[string]*harness.PortForward)
	defer func() {
		for _, pf := range forwards {
			pf.Stop()
		}
	}()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		sum, err := sampleRelayLeadersOnce(ctx, forwards)
		select {
		case out <- leaderSample{sum: sum, err: err}:
		case <-ctx.Done():
			return
		}
	}
}

func sampleRelayLeadersOnce(ctx context.Context, forwards map[string]*harness.PortForward) (float64, error) {
	pods, err := env.Kube.PodsByLabel(ctx, harness.Namespace, harness.SelectorRelay)
	if err != nil {
		return 0, err
	}
	for pod, pf := range forwards {
		if !slices.Contains(pods, pod) {
			pf.Stop()
			delete(forwards, pod)
		}
	}

	var sum float64
	var errs []string
	for _, pod := range pods {
		pf, ok := forwards[pod]
		if !ok {
			port, err := harness.FreePort()
			if err != nil {
				errs = append(errs, err.Error())
				continue
			}
			pf, err = harness.StartPortForward(ctx, env.Kube, harness.Namespace, "pod/"+pod, port, 9090)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", pod, err))
				continue
			}
			forwards[pod] = pf
		}
		value, err := harness.ScrapeMetric(ctx,
			fmt.Sprintf("http://127.0.0.1:%d/metrics", pf.LocalPort), "rm_relay_is_leader", "")
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", pod, err))
			pf.Stop()
			delete(forwards, pod)
			continue
		}
		sum += value
	}
	if len(errs) > 0 {
		return sum, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return sum, nil
}
