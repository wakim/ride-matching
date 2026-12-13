package rideapi

import (
	"net/http"
	"time"

	"ridematching/internal/contracts/api"
	"ridematching/internal/platform/devauth"
	"ridematching/internal/platform/faults"
	"ridematching/internal/platform/httpx"
)

const (
	// defaultFaultTTLS is used when the request omits ttl_s.
	defaultFaultTTLS = 60
	// maxFaultTTLS bounds an entry so a forgotten fault cannot last forever.
	maxFaultTTLS = 3600
)

// FaultEntry is the JSON shape of faults.Entry (http-api.md).
type FaultEntry = faults.Entry

// faultsResponse is the body of every /v1/dev/faults route: the active list.
type faultsResponse struct {
	Faults []FaultEntry `json:"faults"`
}

// faultRequest is the POST body; probability and ttl_s have contract defaults.
type faultRequest struct {
	Kind        string   `json:"kind"`
	ValueMS     int      `json:"value_ms"`
	Probability *float64 `json:"probability"`
	TTLS        int      `json:"ttl_s"`
}

// faultExempt reports the control paths that must keep working while a fault
// is active, otherwise the operator could not clear it from the panel.
func faultExempt(path string) bool {
	return path == "/v1/dev/faults" || path == "/v1/dev/token"
}

// faultMiddleware injects http_error after authentication and before routing.
func (s *Server) faultMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !faultExempt(r.URL.Path) && s.faults.ShouldFail(faults.HTTPError) {
			s.log.Warn("injected HTTP fault", "path", r.URL.Path)
			writeError(w, http.StatusInternalServerError, "injected_fault",
				"fault injected by /v1/dev/faults")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// listFaults is GET /v1/dev/faults (DEV_MODE only).
func (s *Server) listFaults(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, devauth.RoleOps); !ok {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, faultsResponse{Faults: s.faults.List()})
}

// setFault is POST /v1/dev/faults (DEV_MODE only): it validates the entry and
// replaces any fault of the same kind.
func (s *Server) setFault(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, devauth.RoleOps); !ok {
		return
	}
	var req faultRequest
	if err := httpx.DecodeJSON(r, &req, 1<<20); err != nil {
		writeError(w, http.StatusBadRequest, api.ErrInvalidBody, "invalid fault body")
		return
	}
	kind, ok := faults.ParseKind(req.Kind)
	if !ok {
		writeError(w, http.StatusBadRequest, api.ErrInvalidBody, "unknown fault kind")
		return
	}
	probability := 1.0
	if req.Probability != nil {
		probability = *req.Probability
	}
	ttl := req.TTLS
	if ttl == 0 {
		ttl = defaultFaultTTLS
	}
	if ttl < 1 || ttl > maxFaultTTLS {
		writeError(w, http.StatusBadRequest, api.ErrInvalidBody, "ttl_s must be in [1, 3600]")
		return
	}

	entry := faults.Entry{
		Kind:        kind,
		ValueMS:     req.ValueMS,
		Probability: probability,
		ExpiresAt:   s.now().Add(time.Duration(ttl) * time.Second),
	}
	if err := s.faults.Set(entry); err != nil {
		writeError(w, http.StatusBadRequest, api.ErrInvalidBody, err.Error())
		return
	}
	s.log.Info("fault set", "kind", kind, "value_ms", entry.ValueMS,
		"probability", entry.Probability, "expires_at", entry.ExpiresAt)
	httpx.WriteJSON(w, http.StatusOK, faultsResponse{Faults: s.faults.List()})
}

// deleteFault is DELETE /v1/dev/faults (DEV_MODE only): it clears the kind in
// ?kind= or every fault when the query is absent.
func (s *Server) deleteFault(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, devauth.RoleOps); !ok {
		return
	}
	kind := faults.Kind("")
	if raw := r.URL.Query().Get("kind"); raw != "" {
		parsed, ok := faults.ParseKind(raw)
		if !ok {
			writeError(w, http.StatusBadRequest, api.ErrInvalidBody, "unknown fault kind")
			return
		}
		kind = parsed
	}
	s.faults.Delete(kind)
	s.log.Info("fault cleared", "kind", kind)
	httpx.WriteJSON(w, http.StatusOK, faultsResponse{Faults: s.faults.List()})
}
