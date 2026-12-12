package rideapi

import (
	"net/http"
	"strings"
	"time"

	"ridematching/internal/contracts/api"
	"ridematching/internal/platform/devauth"
)

// authMiddleware checks "Authorization: Bearer <jwt>" with devauth on every
// route except the dev token endpoint. Claims are stored in the request state
// installed by observe; no request clone happens between here and the mux.
func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := stateFrom(r)
		if r.Method == http.MethodPost && r.URL.Path == "/v1/dev/token" {
			next.ServeHTTP(w, r)
			return
		}
		parts := strings.Fields(r.Header.Get("Authorization"))
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			writeError(w, http.StatusUnauthorized, api.ErrUnauthorized, "invalid or missing token")
			return
		}
		claims, err := devauth.Verify(s.cfg.DevSecret, parts[1], time.Now())
		if err != nil {
			writeError(w, http.StatusUnauthorized, api.ErrUnauthorized, "invalid or missing token")
			return
		}
		if st != nil {
			st.claims = claims
		}
		next.ServeHTTP(w, r)
	})
}

// requireRole reads the claims installed by authMiddleware and checks the
// role. It writes 401/403 and returns false when the request must stop.
func requireRole(w http.ResponseWriter, r *http.Request, roles ...devauth.Role) (*devauth.Claims, bool) {
	st := stateFrom(r)
	if st == nil || st.claims == nil {
		writeError(w, http.StatusUnauthorized, api.ErrUnauthorized, "invalid or missing token")
		return nil, false
	}
	for _, role := range roles {
		if st.claims.Role == role {
			return st.claims, true
		}
	}
	writeError(w, http.StatusForbidden, api.ErrForbidden, "role not allowed on this route")
	return nil, false
}

// requireOwned checks a numeric id carried by the token against a resource
// owner (passenger_id or driver_id). A mismatch is a generic 403 forbidden.
func requireOwned(w http.ResponseWriter, tokenID, ownerID int) bool {
	if tokenID != ownerID {
		writeError(w, http.StatusForbidden, api.ErrForbidden, "resource belongs to another user")
		return false
	}
	return true
}
