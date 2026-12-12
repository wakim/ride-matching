package simulator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/valkey-io/valkey-go"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/events"
	"ridematching/internal/geo"
	"ridematching/internal/platform/valkeyx"
)

// recoverPositions places every entity owned by this pod at its last Valkey
// position, in GEOPOS blocks of 500 (valkey.md, B12 §6). Missing members are
// left for the normal random spawn.
func (f *RideFollower) recoverPositions(ctx context.Context, w WorldControl) {
	if f.deps.Valkey == nil {
		f.log.Warn("ride recovery skipped: no valkey client")
		return
	}
	f.recoverEntityPositions(ctx, w, valkeyx.KeyDriversAll, f.driverIDs, true)
	f.recoverEntityPositions(ctx, w, valkeyx.KeyPassengersAll, f.passengerIDs, false)
}

func (f *RideFollower) recoverEntityPositions(ctx context.Context, w WorldControl, key string, ids []int, driver bool) {
	const block = 500
	vk := f.deps.Valkey
	for start := 0; start < len(ids); start += block {
		end := start + block
		if end > len(ids) {
			end = len(ids)
		}
		members := make([]string, 0, end-start)
		for _, id := range ids[start:end] {
			members = append(members, strconv.Itoa(id))
		}
		res := vk.Do(ctx, vk.B().Geopos().Key(key).Member(members...).Build())
		arr, err := res.ToArray()
		if err != nil {
			f.log.Warn("ride recovery GEOPOS failed", "key", key, "err", err)
			f.metrics.FollowLookupErrors.Inc()
			continue
		}
		for i, m := range arr {
			if i >= end-start {
				break
			}
			if m.IsNil() {
				continue
			}
			p, err := geoposMessage(m)
			if err != nil {
				f.log.Warn("ride recovery GEOPOS entry invalid", "key", key,
					"member", members[i], "err", err)
				continue
			}
			if driver {
				w.PlaceDriver(ids[start+i], p)
			} else {
				w.PlacePassenger(ids[start+i], p)
			}
		}
	}
}

// geoposMessage converts one GEOPOS reply ([lng, lat]) to a LatLng.
func geoposMessage(m valkey.ValkeyMessage) (geo.LatLng, error) {
	pair, err := m.ToArray()
	if err != nil || len(pair) < 2 {
		return geo.LatLng{}, fmt.Errorf("invalid GEOPOS reply")
	}
	lng, err := pair[0].ToFloat64()
	if err != nil {
		return geo.LatLng{}, fmt.Errorf("GEOPOS longitude: %w", err)
	}
	lat, err := pair[1].ToFloat64()
	if err != nil {
		return geo.LatLng{}, fmt.Errorf("GEOPOS latitude: %w", err)
	}
	return geo.LatLng{Lat: lat, Lng: lng}, nil
}

// fetchOpsToken gets an in-memory ops token from the Ride API. A 404/403
// (DEV_MODE off) simply skips snapshot recovery. The token is never logged.
func (f *RideFollower) fetchOpsToken(ctx context.Context) (string, bool) {
	if f.deps.RideAPI == "" || f.deps.HTTP == nil {
		return "", false
	}
	body, err := json.Marshal(api.DevTokenRequest{Role: "ops"})
	if err != nil {
		return "", false
	}
	url := strings.TrimRight(f.deps.RideAPI, "/") + "/v1/dev/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		f.log.Warn("ride recovery: dev token request failed", "err", err)
		return "", false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.deps.HTTP.Do(req)
	if err != nil {
		f.log.Warn("ride recovery: dev token unavailable", "err", err)
		return "", false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden {
		f.log.Warn("ride recovery: dev mode off, skipping snapshot", "status", resp.StatusCode)
		return "", false
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		f.log.Warn("ride recovery: dev token rejected", "status", resp.StatusCode)
		return "", false
	}
	var out api.DevTokenResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil || out.Token == "" {
		f.log.Warn("ride recovery: dev token response invalid", "err", err)
		return "", false
	}
	return out.Token, true
}

// fetchSnapshot retries GET /v1/rides?status=active with backoff (1,2,4,8 s)
// up to recoveryTimeout in total.
func (f *RideFollower) fetchSnapshot(ctx context.Context, token string) (api.Snapshot, bool) {
	deadline := time.Now().Add(recoveryTimeout)
	delays := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	var lastErr error
	for attempt := 0; ; attempt++ {
		snap, err := f.requestSnapshot(ctx, token)
		if err == nil {
			return snap, true
		}
		lastErr = err
		wait := delays[min(attempt, len(delays)-1)]
		if time.Now().Add(wait).After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return api.Snapshot{}, false
		case <-time.After(wait):
		}
	}
	f.log.Warn("ride recovery: snapshot unavailable", "err", lastErr)
	return api.Snapshot{}, false
}

func (f *RideFollower) requestSnapshot(ctx context.Context, token string) (api.Snapshot, error) {
	url := strings.TrimRight(f.deps.RideAPI, "/") + "/v1/rides?status=active"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return api.Snapshot{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := f.deps.HTTP.Do(req)
	if err != nil {
		return api.Snapshot{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return api.Snapshot{}, fmt.Errorf("snapshot status %d", resp.StatusCode)
	}
	var snap api.Snapshot
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&snap); err != nil {
		return api.Snapshot{}, fmt.Errorf("snapshot decode: %w", err)
	}
	return snap, nil
}

// applySnapshot reconstructs the rides and phases of this pod. The rides map
// is registered with the snapshot version, so events the snapshot already
// reflected are discarded by the version rule in BeforeTick.
func (f *RideFollower) applySnapshot(snap api.Snapshot, w WorldControl) {
	counts := map[string]float64{string(events.PhasePickup): 0, string(events.PhaseTrip): 0}
	for _, v := range snap.Rides {
		driverID := 0
		if v.DriverID != nil {
			driverID = *v.DriverID
		}
		driverLocal := driverID > 0 && w.OwnsDriver(driverID)
		passLocal := w.OwnsPassenger(v.PassengerID)
		if !driverLocal && !passLocal {
			continue
		}
		r := &trackedRide{
			RideID:      v.ID,
			Version:     v.Version,
			DriverID:    driverID,
			PassengerID: v.PassengerID,
			Pickup:      v.Pickup,
			Dest:        v.Dest,
			DriverLocal: driverLocal,
			PassLocal:   passLocal,
		}
		switch v.Status {
		case "ASSIGNED", "ARRIVED":
			r.Phase = string(events.PhasePickup)
			if driverLocal {
				w.DriveTo(driverID, v.ID, string(events.PhasePickup), v.Pickup)
			}
		case "IN_PROGRESS":
			r.Phase = string(events.PhaseTrip)
			if driverLocal {
				w.DriveTo(driverID, v.ID, string(events.PhaseTrip), v.Dest)
			}
			// A local passenger follows the car in AfterMove, even when the
			// car belongs to another pod.
		default:
			// REQUESTED/MATCHING: only register until an offer is accepted.
			r.Phase = ""
		}
		f.rides[v.ID] = r
		if r.Phase != "" {
			counts[r.Phase]++
		}
	}
	for phase, n := range counts {
		f.metrics.RecoveredRides.WithLabelValues(phase).Set(n)
	}
	f.log.Info("ride snapshot recovered", "rides", len(snap.Rides),
		"tracked", len(f.rides), "pickup", counts[string(events.PhasePickup)],
		"trip", counts[string(events.PhaseTrip)])
}
