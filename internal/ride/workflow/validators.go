package workflow

import (
	"errors"

	"ridematching/internal/contracts/ride"
	"ridematching/internal/geo"
)

// reject returns an error whose Error() is exactly the contract code.
func reject(code string) error { return errors.New(code) }

// Validators are pure: they only read wfState and never mutate it or do I/O.

func validateAnswerOffer(s *wfState, in ride.AnswerOfferInput) error {
	if s.status != ride.StatusMatching || s.sub != ride.SubOffering ||
		s.cancelRequested || s.current == nil ||
		in.OfferID != s.current.OfferID || in.DriverID != s.current.DriverID {
		return reject(ride.RejectOfferNotCurrent)
	}
	return nil
}

func validateArrived(s *wfState, in ride.ArrivedInput) error {
	if s.status != ride.StatusAssigned {
		return reject(ride.RejectInvalidState)
	}
	if geo.Haversine(in.At, s.in.Pickup) > s.in.Timing.ArrivalTolM {
		return reject(ride.RejectTooFar)
	}
	return nil
}

func validateStart(s *wfState, _ ride.StartInput) error {
	if s.status != ride.StatusArrived {
		return reject(ride.RejectInvalidState)
	}
	return nil
}

func validateComplete(s *wfState, in ride.CompleteInput) error {
	if s.status != ride.StatusInProgress {
		return reject(ride.RejectInvalidState)
	}
	if geo.Haversine(in.At, s.in.Dest) > s.in.Timing.ArrivalTolM {
		return reject(ride.RejectTooFar)
	}
	return nil
}

func validateCancel(s *wfState, _ ride.CancelInput) error {
	switch s.status {
	case ride.StatusRequested, ride.StatusMatching, ride.StatusAssigned, ride.StatusArrived:
		return nil
	default:
		return reject(ride.RejectInvalidState)
	}
}

func validateSetMode(s *wfState, in ride.SetModeInput) error {
	if s.status.Terminal() || (in.Mode != modeAuto && in.Mode != modeManual) {
		return reject(ride.RejectInvalidState)
	}
	return nil
}
