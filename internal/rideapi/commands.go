package rideapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/ride"
	"ridematching/internal/geo"
	"ridematching/internal/platform/devauth"
	"ridematching/internal/platform/httpx"
)

func (s *Server) driverOwns(w http.ResponseWriter, claims *devauth.Claims, row RideRow) bool {
	if claims.Role != devauth.RoleDriver {
		return true
	}
	if row.DriverID == nil || !requireOwned(w, claims.DriverID, *row.DriverID) {
		return false
	}
	return true
}

func (s *Server) arrived(w http.ResponseWriter, r *http.Request) {
	idStr, row, claims, ok := s.commandRide(w, r, devauth.RoleOps, devauth.RoleDriver)
	if !ok || !s.driverOwns(w, claims, row) {
		return
	}
	if row.DriverID == nil {
		writeError(w, http.StatusConflict, api.ErrInvalidState, "ride has no driver")
		return
	}
	driverID := *row.DriverID
	addLogField(r, "driver_id", driverID)

	pos, found, err := s.positions.DriverPos(r.Context(), driverID)
	if err != nil {
		s.dependencyError(w, "valkey", err)
		return
	}
	if !found {
		writeError(w, http.StatusConflict, api.ErrNoPosition, "driver position unavailable")
		return
	}

	setSpanAttribute(r, "update", ride.UpdateArrived)
	var res ride.StatusResult
	err = s.temporal.Update(r.Context(), idStr, ride.UpdateArrived, ride.UpdateIDArrived(idStr),
		ride.ArrivedInput{At: pos}, &res)
	if !s.handleUpdateError(w, ride.UpdateArrived, err, nil, api.ErrInvalidState, http.StatusConflict) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, api.StatusResponse{Status: string(ride.StatusArrived)})
}

func (s *Server) start(w http.ResponseWriter, r *http.Request) {
	idStr, row, claims, ok := s.commandRide(w, r, devauth.RoleOps, devauth.RoleDriver)
	if !ok || !s.driverOwns(w, claims, row) {
		return
	}

	setSpanAttribute(r, "update", ride.UpdateStart)
	var res ride.StatusResult
	err := s.temporal.Update(r.Context(), idStr, ride.UpdateStart, ride.UpdateIDStart(idStr),
		ride.StartInput{}, &res)
	if !s.handleUpdateError(w, ride.UpdateStart, err, nil, api.ErrInvalidState, http.StatusConflict) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, api.StatusResponse{Status: string(ride.StatusInProgress)})
}

func (s *Server) complete(w http.ResponseWriter, r *http.Request) {
	idStr, row, claims, ok := s.commandRide(w, r, devauth.RoleOps, devauth.RoleDriver)
	if !ok || !s.driverOwns(w, claims, row) {
		return
	}
	if row.DriverID == nil {
		writeError(w, http.StatusConflict, api.ErrInvalidState, "ride has no driver")
		return
	}
	driverID := *row.DriverID
	addLogField(r, "driver_id", driverID)

	pos, found, err := s.positions.DriverPos(r.Context(), driverID)
	if err != nil {
		s.dependencyError(w, "valkey", err)
		return
	}
	if !found {
		writeError(w, http.StatusConflict, api.ErrNoPosition, "driver position unavailable")
		return
	}

	progress, ok, err := s.positions.TripProgress(r.Context(), idStr)
	if err != nil {
		s.dependencyError(w, "valkey", err)
		return
	}
	distM, durS := progress.DistM, progress.DurS
	if !ok {
		// C17: Valkey lost the trip hash. Reconstruct from the ride and the
		// simulated duration since updated_at.
		distM = geo.Haversine(api.LatLng{Lat: row.PickupLat, Lng: row.PickupLng},
			api.LatLng{Lat: row.DestLat, Lng: row.DestLng})
		durS = float64(s.now().Sub(row.UpdatedAt)) * float64(s.currentWarp(r.Context())) / 1e9
		if durS < 0 {
			durS = 0
		}
		s.metrics.observeFallback()
		s.log.Warn("trip hash missing, using haversine/updated_at fallback",
			"ride_id", idStr, "dist_m", distM, "dur_s", durS)
	}

	setSpanAttribute(r, "update", ride.UpdateComplete)
	var res ride.CompleteResult
	err = s.temporal.Update(r.Context(), idStr, ride.UpdateComplete, ride.UpdateIDComplete(idStr),
		ride.CompleteInput{At: pos, DistM: distM, DurS: durS}, &res)
	if !s.handleUpdateError(w, ride.UpdateComplete, err, nil, api.ErrInvalidState, http.StatusConflict) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, api.CompleteResponse{
		Status:    string(ride.StatusCompleted),
		FareCents: res.FareCents,
	})
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request) {
	idStr, row, claims, ok := s.commandRide(w, r, devauth.RoleOps, devauth.RolePassenger)
	if !ok {
		return
	}
	if claims.Role == devauth.RolePassenger && !requireOwned(w, claims.PassengerID, row.PassengerID) {
		return
	}

	reason := "user"
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, api.ErrInvalidBody, "invalid cancel body")
		return
	}
	if strings.TrimSpace(string(raw)) != "" {
		var req api.CancelRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			writeError(w, http.StatusBadRequest, api.ErrInvalidBody, "invalid cancel body")
			return
		}
		if strings.TrimSpace(req.Reason) != "" {
			reason = req.Reason
		}
	}

	setSpanAttribute(r, "update", ride.UpdateCancel)
	var res ride.StatusResult
	err = s.temporal.Update(r.Context(), idStr, ride.UpdateCancel, ride.UpdateIDCancel(idStr),
		ride.CancelInput{Reason: reason}, &res)
	if !s.handleUpdateError(w, ride.UpdateCancel, err, nil, api.ErrInvalidState, http.StatusConflict) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, api.StatusResponse{Status: string(ride.StatusCancelled)})
}
