package rideapi

import (
	"errors"
	"net/http"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/events"
	"ridematching/internal/contracts/ride"
	"ridematching/internal/platform/devauth"
	"ridematching/internal/platform/httpx"
)

func (s *Server) acceptOffer(w http.ResponseWriter, r *http.Request) {
	s.answerOffer(w, r, true)
}

func (s *Server) rejectOffer(w http.ResponseWriter, r *http.Request) {
	s.answerOffer(w, r, false)
}

func (s *Server) answerOffer(w http.ResponseWriter, r *http.Request, accepted bool) {
	claims, ok := requireRole(w, r, devauth.RoleDriver)
	if !ok {
		return
	}

	offerID := r.PathValue("offer_id")
	if _, _, err := events.ParseOfferID(offerID); err != nil {
		writeError(w, http.StatusNotFound, api.ErrNotFound, "offer not found")
		return
	}
	setSpanAttribute(r, "offer_id", offerID)
	offer, err := s.store.GetOffer(r.Context(), offerID)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, api.ErrNotFound, "offer not found")
		return
	}
	if err != nil {
		s.dependencyError(w, "postgres", err)
		return
	}
	if claims.DriverID != offer.DriverID {
		writeError(w, http.StatusForbidden, api.ErrNotYourOffer, "offer belongs to another driver")
		return
	}
	addLogField(r, "offer_id", offerID)
	addLogField(r, "ride_id", offer.RideID)

	setSpanAttribute(r, "update", ride.UpdateAnswerOffer)
	var res ride.AnswerOfferResult
	err = s.temporal.Update(r.Context(), offer.RideID, ride.UpdateAnswerOffer, offerID,
		ride.AnswerOfferInput{OfferID: offerID, DriverID: claims.DriverID, Accepted: accepted}, &res)
	rejections := map[string]int{ride.RejectOfferNotCurrent: http.StatusConflict}
	if !s.handleUpdateError(w, ride.UpdateAnswerOffer, err, rejections,
		api.ErrOfferNotCurrent, http.StatusConflict) {
		return
	}

	if !accepted {
		status := res.Status
		if status == "" {
			status = ride.ResultRejected
		}
		httpx.WriteJSON(w, http.StatusOK, api.StatusResponse{Status: status})
		return
	}

	switch res.Status {
	case ride.ResultAssigned:
		httpx.WriteJSON(w, http.StatusOK, api.AcceptOfferResponse{
			Status: ride.ResultAssigned, RideID: offer.RideID,
		})
	case ride.ResultLost:
		writeError(w, http.StatusConflict, api.ErrOfferLost, "offer was lost to another driver")
	default:
		s.log.Error("unexpected answer-offer result", "status", res.Status)
		writeError(w, http.StatusServiceUnavailable, api.ErrDependencyUnavailable, "unexpected workflow result")
	}
}
