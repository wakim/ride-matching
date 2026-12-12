package rideapi

import (
	"net/http"

	"ridematching/internal/contracts/api"
	"ridematching/internal/platform/devauth"
	"ridematching/internal/platform/httpx"
)

// devToken is registered only in dev mode; it needs no Authorization header.
func (s *Server) devToken(w http.ResponseWriter, r *http.Request) {
	var req api.DevTokenRequest
	if err := httpx.DecodeJSON(r, &req, 1<<20); err != nil {
		writeError(w, http.StatusBadRequest, api.ErrInvalidBody, "invalid token request body")
		return
	}
	role := devauth.Role(req.Role)
	switch role {
	case devauth.RoleOps:
	case devauth.RoleDriver, devauth.RolePassenger:
		if req.ID < 1 {
			writeError(w, http.StatusBadRequest, api.ErrInvalidBody, "id must be positive")
			return
		}
	default:
		writeError(w, http.StatusBadRequest, api.ErrInvalidBody, "invalid role")
		return
	}

	token, err := devauth.Issue(s.cfg.DevSecret, role, req.ID, s.now(), devauth.TokenTTL)
	if err != nil {
		writeError(w, http.StatusBadRequest, api.ErrInvalidBody, "could not issue token")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, api.DevTokenResponse{Token: token})
}
