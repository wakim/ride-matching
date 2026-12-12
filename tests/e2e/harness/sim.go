//go:build e2e

package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"ridematching/internal/contracts/api"
	"ridematching/internal/geo"
)

// Sim is the client of the simulator control API (http-api.md).
type Sim struct {
	baseURL string
	http    *http.Client
}

// NewSim builds the client for baseURL (E2E_SIM_URL).
func NewSim(baseURL string) *Sim {
	return &Sim{baseURL: strings.TrimRight(baseURL, "/"), http: &http.Client{Timeout: 15 * time.Second}}
}

// Config reads GET /v1/sim/config.
func (s *Sim) Config(ctx context.Context) (api.SimConfig, error) {
	var out api.SimConfig
	if err := s.do(ctx, http.MethodGet, "/v1/sim/config", nil, &out); err != nil {
		return api.SimConfig{}, err
	}
	return out, nil
}

// SetConfig applies a partial SimConfig (PUT /v1/sim/config).
func (s *Sim) SetConfig(ctx context.Context, patch api.SimConfigPatch) (api.SimConfig, error) {
	var out api.SimConfig
	if err := s.do(ctx, http.MethodPut, "/v1/sim/config", patch, &out); err != nil {
		return api.SimConfig{}, err
	}
	return out, nil
}

// Stats reads GET /v1/sim/stats of the pod that answers.
func (s *Sim) Stats(ctx context.Context) (api.SimStats, error) {
	var out api.SimStats
	if err := s.do(ctx, http.MethodGet, "/v1/sim/stats", nil, &out); err != nil {
		return api.SimStats{}, err
	}
	return out, nil
}

func (s *Sim) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal %s: %w", path, err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("build %s %s: %w", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read %s %s: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode %s %s: %w", method, path, err)
		}
	}
	return nil
}

// FullPatch returns a patch that sets every field of c, so the original
// configuration can be restored after a test.
func FullPatch(c api.SimConfig) api.SimConfigPatch {
	return api.SimConfigPatch{
		Paused:           Ptr(c.Paused),
		SpeedKmh:         Ptr(c.SpeedKmh),
		SpeedMode:        Ptr(c.SpeedMode),
		SpeedJitter:      Ptr(c.SpeedJitter),
		Stops:            Ptr(c.Stops),
		GPSNoiseM:        Ptr(c.GPSNoiseM),
		ActiveDrivers:    Ptr(c.ActiveDrivers),
		ActivePassengers: Ptr(c.ActivePassengers),
	}
}

// SetSimConfig applies patch and registers a cleanup that restores the
// configuration found before the change. After a Valkey restart the stored
// config is gone and this cleanup rewrites the original value (Q01 6.7).
func SetSimConfig(t *testing.T, ctx context.Context, sim *Sim, patch api.SimConfigPatch) api.SimConfig {
	t.Helper()
	before, err := sim.Config(ctx)
	if err != nil {
		t.Fatalf("read sim config: %v", err)
	}
	t.Cleanup(func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, err := sim.SetConfig(rctx, FullPatch(before)); err != nil {
			t.Logf("restore sim config: %v", err)
		}
	})
	after, err := sim.SetConfig(ctx, patch)
	if err != nil {
		t.Fatalf("set sim config %+v: %v", patch, err)
	}
	return after
}

// IdlePassengers returns up to n passengers without an active ride in the
// snapshot and with a position on the gateway, sorted by id.
func IdlePassengers(ctx context.Context, gw *Gateway, apiClient *RideAPI, n int) ([]Entity, error) {
	var out []Entity
	// The first ticks may not have reached the gateway yet.
	err := Eventually(ctx, 30*time.Second, time.Second, func() error {
		snap, err := apiClient.Snapshot(ctx)
		if err != nil {
			return err
		}
		busy := make(map[int]bool, len(snap.Rides))
		for _, r := range snap.Rides {
			busy[r.PassengerID] = true
		}
		out = out[:0]
		for _, ent := range gw.Passengers() {
			if busy[ent.ID] {
				continue
			}
			out = append(out, ent)
			if len(out) == n {
				break
			}
		}
		if len(out) < n {
			return fmt.Errorf("only %d idle passengers with a position, wanted %d", len(out), n)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// IdlePassenger returns one idle passenger.
func IdlePassenger(ctx context.Context, gw *Gateway, apiClient *RideAPI) (Entity, error) {
	ents, err := IdlePassengers(ctx, gw, apiClient, 1)
	if err != nil {
		return Entity{}, err
	}
	return ents[0], nil
}

// IsolatedDriver returns an available driver with a position and no other
// available driver closer than minGapM, so it is the only candidate of the
// first matching round.
func IsolatedDriver(gw *Gateway, snap api.Snapshot, minGapM float64) (Entity, bool) {
	busy := make(map[int]bool, len(snap.Drivers))
	for _, d := range snap.Drivers {
		busy[d.ID] = true
	}
	var available []Entity
	for _, ent := range gw.Drivers() {
		if !busy[ent.ID] {
			available = append(available, ent)
		}
	}
	for _, cand := range available {
		isolated := true
		for _, other := range available {
			if other.ID != cand.ID && geo.Haversine(cand.Pos, other.Pos) < minGapM {
				isolated = false
				break
			}
		}
		if isolated {
			return cand, true
		}
	}
	return Entity{}, false
}

// PassengerAtDistance returns a passenger (not at from) between minM and maxM
// from from; its position is a point on a road.
func PassengerAtDistance(gw *Gateway, from geo.LatLng, minM, maxM float64) (Entity, bool) {
	for _, ent := range gw.Passengers() {
		d := geo.Haversine(from, ent.Pos)
		if d >= minM && d <= maxM {
			return ent, true
		}
	}
	return Entity{}, false
}

// PointNear returns a point meters away from p on the given bearing.
func PointNear(p geo.LatLng, meters, bearing float64) geo.LatLng {
	return geo.Offset(p, meters, bearing)
}

func sortEntities(ents []Entity) {
	slices.SortFunc(ents, func(a, b Entity) int { return a.ID - b.ID })
}
