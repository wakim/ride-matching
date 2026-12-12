//go:build e2e

package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/events"
	"ridematching/internal/geo"
)

// RideAPI is the HTTP client of rideapi (routes from http-api.md).
type RideAPI struct {
	baseURL string
	http    *http.Client

	mu  sync.Mutex
	ops string // cached ops token
}

// NewRideAPI builds the client for baseURL (E2E_RIDEAPI_URL).
func NewRideAPI(baseURL string) *RideAPI {
	return &RideAPI{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: 30 * time.Second},
	}
}

// APIResult is the HTTP outcome of a Ride API call: status plus the contract
// error code, when the body carries one.
type APIResult struct {
	Status  int
	Code    string
	Message string
}

// OK reports a 2xx status.
func (r APIResult) OK() bool { return r.Status >= 200 && r.Status < 300 }

// String is used in failure messages.
func (r APIResult) String() string {
	if r.Code == "" {
		return fmt.Sprintf("HTTP %d", r.Status)
	}
	return fmt.Sprintf("HTTP %d %s (%s)", r.Status, r.Code, r.Message)
}

func (a *RideAPI) do(ctx context.Context, method, path, token string, body any, headers map[string]string) (APIResult, []byte, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return APIResult{}, nil, fmt.Errorf("marshal %s %s: %w", method, path, err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, reader)
	if err != nil {
		return APIResult{}, nil, fmt.Errorf("build %s %s: %w", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := a.http.Do(req)
	if err != nil {
		return APIResult{}, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return APIResult{}, nil, fmt.Errorf("read %s %s: %w", method, path, err)
	}
	res := APIResult{Status: resp.StatusCode}
	var errBody api.ErrorResponse
	if len(raw) > 0 && json.Unmarshal(raw, &errBody) == nil && errBody.Error != "" {
		res.Code = errBody.Error
		res.Message = errBody.Message
	}
	return res, raw, nil
}

func (a *RideAPI) doJSON(ctx context.Context, method, path, token string, body, out any, headers map[string]string) (APIResult, error) {
	res, raw, err := a.do(ctx, method, path, token, body, headers)
	if err != nil {
		return res, err
	}
	if out != nil && res.OK() && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return res, fmt.Errorf("decode %s %s: %w", method, path, err)
		}
	}
	return res, nil
}

// Token issues a dev token (POST /v1/dev/token) for role and id.
func (a *RideAPI) Token(ctx context.Context, role string, id int) (string, error) {
	var out api.DevTokenResponse
	res, err := a.doJSON(ctx, http.MethodPost, "/v1/dev/token", "",
		api.DevTokenRequest{Role: role, ID: id}, &out, nil)
	if err != nil {
		return "", err
	}
	if !res.OK() {
		return "", fmt.Errorf("dev token %s:%d: %s", role, id, res)
	}
	return out.Token, nil
}

func (a *RideAPI) opsToken(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ops != "" {
		return a.ops, nil
	}
	token, err := a.Token(ctx, "ops", 0)
	if err != nil {
		return "", err
	}
	a.ops = token
	return token, nil
}

// RequestRide creates a ride with an Idempotency-Key. The same key returns the
// same ride_id with a 200 instead of a 201.
func (a *RideAPI) RequestRide(ctx context.Context, key string, passengerID int, pickup, dest geo.LatLng) (string, APIResult, error) {
	token, err := a.opsToken(ctx)
	if err != nil {
		return "", APIResult{}, err
	}
	var out api.CreateRideResponse
	res, err := a.doJSON(ctx, http.MethodPost, "/v1/rides", token,
		api.CreateRideRequest{PassengerID: passengerID, Pickup: pickup, Dest: dest}, &out,
		map[string]string{api.HeaderIdempotencyKey: key})
	return out.RideID, res, err
}

// Accept answers an offer with the token of its driver.
func (a *RideAPI) Accept(ctx context.Context, offerID string, driverID int) (APIResult, string, error) {
	token, err := a.Token(ctx, "driver", driverID)
	if err != nil {
		return APIResult{}, "", err
	}
	return a.AcceptWithToken(ctx, token, offerID)
}

// AcceptWithToken answers an offer with an already issued driver token (the
// duplicate-accept test uses the same token for both calls).
func (a *RideAPI) AcceptWithToken(ctx context.Context, token, offerID string) (APIResult, string, error) {
	var out api.AcceptOfferResponse
	res, err := a.doJSON(ctx, http.MethodPost, "/v1/offers/"+offerID+"/accept", token, nil, &out, nil)
	return res, out.RideID, err
}

// Reject answers an offer with the token of its driver.
func (a *RideAPI) Reject(ctx context.Context, offerID string, driverID int) (APIResult, error) {
	token, err := a.Token(ctx, "driver", driverID)
	if err != nil {
		return APIResult{}, err
	}
	res, err := a.doJSON(ctx, http.MethodPost, "/v1/offers/"+offerID+"/reject", token, nil, nil, nil)
	return res, err
}

// Arrived sends POST /v1/rides/{id}/arrived with the ops token (allowed by the
// contract; auto mode uses the processor instead).
func (a *RideAPI) Arrived(ctx context.Context, rideID string) (APIResult, error) {
	return a.rideCommand(ctx, rideID, "arrived")
}

// Start sends POST /v1/rides/{id}/start.
func (a *RideAPI) Start(ctx context.Context, rideID string) (APIResult, error) {
	return a.rideCommand(ctx, rideID, "start")
}

// Complete sends POST /v1/rides/{id}/complete.
func (a *RideAPI) Complete(ctx context.Context, rideID string) (APIResult, error) {
	return a.rideCommand(ctx, rideID, "complete")
}

func (a *RideAPI) rideCommand(ctx context.Context, rideID, command string) (APIResult, error) {
	token, err := a.opsToken(ctx)
	if err != nil {
		return APIResult{}, err
	}
	return a.doJSON(ctx, http.MethodPost, "/v1/rides/"+rideID+"/"+command, token, nil, nil, nil)
}

// Cancel sends POST /v1/rides/{id}/cancel with the ops token.
func (a *RideAPI) Cancel(ctx context.Context, rideID, reason string) (APIResult, error) {
	token, err := a.opsToken(ctx)
	if err != nil {
		return APIResult{}, err
	}
	return a.doJSON(ctx, http.MethodPost, "/v1/rides/"+rideID+"/cancel", token,
		api.CancelRequest{Reason: reason}, nil, nil)
}

// SetMode sends PUT /v1/rides/{id}/mode. The caller waits for the
// RideModeChanged event when it needs to observe the Update result.
func (a *RideAPI) SetMode(ctx context.Context, rideID, mode string) (APIResult, error) {
	token, err := a.opsToken(ctx)
	if err != nil {
		return APIResult{}, err
	}
	return a.doJSON(ctx, http.MethodPut, "/v1/rides/"+rideID+"/mode", token,
		api.ModeRequest{Mode: mode}, nil, nil)
}

// SetModeAndWait sends the set-mode Update and waits for the matching
// RideModeChanged event on the gateway.
func (a *RideAPI) SetModeAndWait(ctx context.Context, gw *Gateway, rideID, mode string) error {
	res, err := a.SetMode(ctx, rideID, mode)
	if err != nil {
		return err
	}
	if res.Status != http.StatusNoContent {
		return fmt.Errorf("set mode %s on ride %s: %s", mode, rideID, res)
	}
	_, err = gw.WaitEventWhere(ctx, rideID, 30*time.Second, func(env events.Envelope) bool {
		if env.Type != events.TypeRideModeChanged {
			return false
		}
		var p events.RideModeChanged
		return events.Decode(env, &p) == nil && p.Mode == mode
	})
	return err
}

// Snapshot reads GET /v1/rides?status=active.
func (a *RideAPI) Snapshot(ctx context.Context) (api.Snapshot, error) {
	token, err := a.opsToken(ctx)
	if err != nil {
		return api.Snapshot{}, err
	}
	var out api.Snapshot
	res, err := a.doJSON(ctx, http.MethodGet, "/v1/rides?status=active", token, nil, &out, nil)
	if err != nil {
		return api.Snapshot{}, err
	}
	if !res.OK() {
		return api.Snapshot{}, fmt.Errorf("snapshot: %s", res)
	}
	return out, nil
}

// Ride reads GET /v1/rides/{id}.
func (a *RideAPI) Ride(ctx context.Context, rideID string) (api.RideView, error) {
	token, err := a.opsToken(ctx)
	if err != nil {
		return api.RideView{}, err
	}
	var out api.RideView
	res, err := a.doJSON(ctx, http.MethodGet, "/v1/rides/"+rideID, token, nil, &out, nil)
	if err != nil {
		return api.RideView{}, err
	}
	if !res.OK() {
		return api.RideView{}, fmt.Errorf("ride %s: %s", rideID, res)
	}
	return out, nil
}

// AcceptPolicy decides how AutoAccept answers offers.
type AcceptPolicy struct {
	OnlyDriver   int  // 0: every driver
	RejectOthers bool // reject (instead of ignoring) offers that do not match
	IgnoreFirst  bool // ignore the first offer seen
}

// AcceptAll accepts every offer.
var AcceptAll = AcceptPolicy{}

// AcceptOnly accepts only the offers of driverID (rejecting the others).
func AcceptOnly(driverID int) AcceptPolicy {
	return AcceptPolicy{OnlyDriver: driverID, RejectOthers: true}
}

// WithIgnoreFirst returns a copy that ignores the first offer.
func (p AcceptPolicy) WithIgnoreFirst() AcceptPolicy {
	p.IgnoreFirst = true
	return p
}

// AutoAccept watches DriverOffered events for rideIDs on the gateway and
// answers them with the driver token, per policy. The returned stop function
// cancels the watcher and waits for it to finish; call it before the test ends.
func AutoAccept(ctx context.Context, t *testing.T, api *RideAPI, gw *Gateway, rideIDs []string, policy AcceptPolicy) (stop func()) {
	t.Helper()
	runCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		handled := make(map[string]bool)
		ignoredFirst := make(map[string]bool)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
			}
			for _, rideID := range rideIDs {
				for _, env := range gw.Events(rideID) {
					if env.Type != events.TypeDriverOffered {
						continue
					}
					var offer events.DriverOffered
					if err := events.Decode(env, &offer); err != nil || handled[offer.OfferID] {
						continue
					}
					handled[offer.OfferID] = true

					skip := false
					if policy.IgnoreFirst && !ignoredFirst[rideID] {
						ignoredFirst[rideID] = true
						skip = true
					}
					if policy.OnlyDriver != 0 && offer.DriverID != policy.OnlyDriver {
						skip = true
					}
					switch {
					case skip && policy.RejectOthers:
						if res, err := api.Reject(runCtx, offer.OfferID, offer.DriverID); err != nil {
							t.Logf("auto-accept: reject %s: %v", offer.OfferID, err)
						} else if !res.OK() {
							t.Logf("auto-accept: reject %s: %s", offer.OfferID, res)
						}
					case skip:
					default:
						if res, _, err := api.Accept(runCtx, offer.OfferID, offer.DriverID); err != nil {
							t.Logf("auto-accept: accept %s: %v", offer.OfferID, err)
						} else if !res.OK() {
							t.Logf("auto-accept: accept %s: %s", offer.OfferID, res)
						}
					}
				}
			}
		}
	}()
	return func() {
		cancel()
		wg.Wait()
	}
}
