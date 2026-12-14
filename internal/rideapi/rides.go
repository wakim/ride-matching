package rideapi

import (
	"math"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/ride"
	"ridematching/internal/geo"
	"ridematching/internal/platform/devauth"
	"ridematching/internal/platform/httpx"
)

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func validCoord(p api.LatLng) bool {
	return finite(p.Lat) && finite(p.Lng) &&
		p.Lat >= -90 && p.Lat <= 90 && p.Lng >= -180 && p.Lng <= 180
}

func (s *Server) createRide(w http.ResponseWriter, r *http.Request) {
	claims, ok := requireRole(w, r, devauth.RoleOps, devauth.RolePassenger)
	if !ok {
		return
	}

	key := r.Header.Get(api.HeaderIdempotencyKey)
	if strings.TrimSpace(key) == "" {
		writeError(w, http.StatusBadRequest, api.ErrMissingIdempotencyKey, "Idempotency-Key is required")
		return
	}

	// Pointer coordinates distinguish a missing field (0,0 would otherwise
	// only fail the bounding-box check) from a real coordinate.
	var body struct {
		PassengerID int         `json:"passenger_id"`
		Pickup      *api.LatLng `json:"pickup"`
		Dest        *api.LatLng `json:"dest"`
	}
	if err := httpx.DecodeJSON(r, &body, 1<<20); err != nil ||
		body.PassengerID < 1 || body.Pickup == nil || body.Dest == nil ||
		!validCoord(*body.Pickup) || !validCoord(*body.Dest) {
		writeError(w, http.StatusBadRequest, api.ErrInvalidBody, "invalid ride request body")
		return
	}
	if claims.Role == devauth.RolePassenger && !requireOwned(w, claims.PassengerID, body.PassengerID) {
		return
	}
	if !geo.InBBox(*body.Pickup, geo.RioBBox) || !geo.InBBox(*body.Dest, geo.RioBBox) {
		writeError(w, http.StatusUnprocessableEntity, api.ErrOutsideArea, "pickup or destination is outside Rio")
		return
	}

	exists, err := s.store.PassengerExists(r.Context(), body.PassengerID)
	if err != nil {
		s.dependencyError(w, "postgres", err)
		return
	}
	if !exists {
		writeError(w, http.StatusBadRequest, api.ErrInvalidBody, "unknown passenger")
		return
	}

	// uuid.NewSHA1 is UUIDv5: the same Idempotency-Key always produces the
	// same ride_id, and the SDK treats AlreadyStarted as success.
	rideID := uuid.NewSHA1(s.cfg.RideIDNamespace, []byte(key)).String()
	addLogField(r, "ride_id", rideID)

	// The warp is read once per ride: in-flight rides keep their Timing (C34).
	warp := s.currentWarp(r.Context())
	alreadyStarted, err := s.temporal.StartRide(r.Context(), ride.RideInput{
		RideID:      rideID,
		PassengerID: body.PassengerID,
		Pickup:      *body.Pickup,
		Dest:        *body.Dest,
		Timing:      timingForWarp(s.cfg.Timing, s.cfg.TimeWarp, warp),
	})
	if err != nil {
		s.metrics.observeStart("error")
		s.dependencyError(w, "temporal", err)
		return
	}
	status := http.StatusCreated
	if alreadyStarted {
		status = http.StatusOK
		s.metrics.observeStart("already_started")
	} else {
		s.metrics.observeStart("started")
	}
	httpx.WriteJSON(w, status, api.CreateRideResponse{RideID: rideID})
}

func (s *Server) snapshot(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, devauth.RoleOps); !ok {
		return
	}
	if r.URL.Query().Get("status") != "active" {
		writeError(w, http.StatusBadRequest, api.ErrInvalidQuery, "only status=active is supported")
		return
	}
	snap, err := s.store.Snapshot(r.Context())
	if err != nil {
		s.dependencyError(w, "postgres", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, snap)
}

func (s *Server) getRide(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, devauth.RoleOps); !ok {
		return
	}
	id, idStr, ok := parseRideID(w, r)
	if !ok {
		return
	}
	addLogField(r, "ride_id", idStr)
	row, ok := s.readRide(w, r.Context(), id)
	if !ok {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, row.View())
}

func (s *Server) setMode(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, devauth.RoleOps); !ok {
		return
	}
	id, idStr, ok := parseRideID(w, r)
	if !ok {
		return
	}
	var req api.ModeRequest
	if err := httpx.DecodeJSON(r, &req, 1<<20); err != nil ||
		(req.Mode != api.ModeAuto && req.Mode != api.ModeManual) {
		writeError(w, http.StatusBadRequest, api.ErrInvalidBody, "mode must be auto or manual")
		return
	}
	row, ok := s.readRide(w, r.Context(), id)
	if !ok {
		return
	}
	addLogField(r, "ride_id", idStr)

	// The API only sends the Update; the worker's SetMode activity writes
	// rides.mode, ride:{id}:mode and emits RideModeChanged (C11). The version
	// read above is the caller counter, so repeated clicks deduplicate.
	setSpanAttribute(r, "update", ride.UpdateSetMode)
	var res ride.SetModeResult
	err := s.temporal.Update(r.Context(), idStr, ride.UpdateSetMode,
		ride.UpdateIDSetMode(idStr, row.Version), ride.SetModeInput{Mode: req.Mode}, &res)
	if !s.handleUpdateError(w, ride.UpdateSetMode, err, nil, api.ErrInvalidState, http.StatusConflict) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// commandRide authenticates, parses and loads the ride for the command routes.
func (s *Server) commandRide(w http.ResponseWriter, r *http.Request, roles ...devauth.Role) (string, RideRow, *devauth.Claims, bool) {
	claims, ok := requireRole(w, r, roles...)
	if !ok {
		return "", RideRow{}, nil, false
	}
	id, idStr, ok := parseRideID(w, r)
	if !ok {
		return "", RideRow{}, nil, false
	}
	addLogField(r, "ride_id", idStr)
	row, ok := s.readRide(w, r.Context(), id)
	if !ok {
		return "", RideRow{}, nil, false
	}
	return idStr, row, claims, true
}
