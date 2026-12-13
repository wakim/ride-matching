package workflow

import (
	"errors"

	"ridematching/internal/contracts/ride"

	"go.temporal.io/sdk/workflow"
)

// Rule 1 of temporal.md: the first line of every handler changes state before
// any ExecuteActivity or Await. Rule 2: the handler returns only after the
// effect finished, so the HTTP response reflects the result.

func (s *wfState) answerOffer(ctx workflow.Context, in ride.AnswerOfferInput) (ride.AnswerOfferResult, error) {
	ctx = handlerAO(ctx)
	s.sub = ride.SubConfirming // the offer timer can no longer expire it

	hold := *s.current
	if in.Accepted {
		err := execMust(ctx, ride.ActConfirmRide, hold, nil)
		switch {
		case err == nil:
			s.assigned = &hold
			s.setDriverAttr(ctx, hold.DriverID)
			if !s.cancelRequested {
				s.setStatus(ctx, ride.StatusAssigned)
			}
			s.answerResult = ride.ResultAssigned
			s.logOffer(ctx, hold, "assigned")
		case isType(err, ride.ErrTypeFenceLost):
			// C04: PENDING offer becomes EXPIRED; the release affects 0 rows.
			if expErr := execMust(ctx, ride.ActExpireOffer, hold, nil); expErr != nil {
				s.handlerErr = expErr
				s.sub = ride.SubSearching
				return ride.AnswerOfferResult{}, expErr
			}
			s.answerResult = ride.ResultLost
			s.logOffer(ctx, hold, "lost")
		default:
			s.handlerErr = err
			s.sub = ride.SubSearching
			return ride.AnswerOfferResult{}, err
		}
	} else {
		if err := execMust(ctx, ride.ActRejectOffer, hold, nil); err != nil {
			s.handlerErr = err
			s.sub = ride.SubSearching
			return ride.AnswerOfferResult{}, err
		}
		s.answerResult = ride.ResultRejected
		s.logOffer(ctx, hold, "rejected")
	}
	s.sub = ride.SubSearching // releases the loop
	return ride.AnswerOfferResult{Status: s.answerResult}, nil
}

func (s *wfState) arrived(ctx workflow.Context, in ride.ArrivedInput) (ride.StatusResult, error) {
	ctx = handlerAO(ctx)
	s.setStatus(ctx, statusArriving)
	actIn := ride.MarkArrivedInput{RideID: s.in.RideID, At: in.At}
	if err := execMust(ctx, ride.ActMarkArrived, actIn, nil); err != nil {
		s.setStatus(ctx, ride.StatusAssigned)
		return ride.StatusResult{}, err
	}
	s.setStatus(ctx, ride.StatusArrived)
	return ride.StatusResult{Status: string(ride.StatusArrived)}, nil
}

func (s *wfState) start(ctx workflow.Context, _ ride.StartInput) (ride.StatusResult, error) {
	ctx = handlerAO(ctx)
	s.setStatus(ctx, statusStarting)
	actIn := ride.MarkStartedInput{RideID: s.in.RideID}
	if err := execMust(ctx, ride.ActMarkStarted, actIn, nil); err != nil {
		s.setStatus(ctx, ride.StatusArrived)
		return ride.StatusResult{}, err
	}
	s.setStatus(ctx, ride.StatusInProgress)
	return ride.StatusResult{Status: string(ride.StatusInProgress)}, nil
}

// complete runs ReleaseDriver and CompleteRide inside the handler and responds
// before ChargePayment, which the main body starts afterwards (C08).
func (s *wfState) complete(ctx workflow.Context, in ride.CompleteInput) (ride.CompleteResult, error) {
	ctx = handlerAO(ctx)
	s.setStatus(ctx, statusCompleting)
	s.completeIn = &in
	if s.assigned == nil {
		err := errors.New("complete without an assigned driver")
		s.fatalErr = err
		return ride.CompleteResult{}, err
	}
	releaseIn := ride.ReleaseDriverInput{RideID: s.in.RideID, Hold: *s.assigned}
	if err := execMust(ctx, ride.ActReleaseDriver, releaseIn, nil); err != nil {
		s.fatalErr = err
		return ride.CompleteResult{}, err
	}
	actIn := ride.CompleteRideInput{RideID: s.in.RideID, DistM: in.DistM, DurS: in.DurS}
	var out ride.CompleteRideOutput
	if err := execMust(ctx, ride.ActCompleteRide, actIn, &out); err != nil {
		s.fatalErr = err
		return ride.CompleteResult{}, err
	}
	s.fareCents = out.FareCents
	s.setStatus(ctx, ride.StatusCompleted)
	return ride.CompleteResult{Status: string(ride.StatusCompleted), FareCents: s.fareCents}, nil
}

// cancel only signals: the main body performs the compensation and CancelRide
// so every compensation lives in one place.
func (s *wfState) cancel(ctx workflow.Context, in ride.CancelInput) (ride.StatusResult, error) {
	s.cancelRequested = true
	s.cancelReason = in.Reason
	s.setStatus(ctx, statusCancelling)
	if err := workflow.Await(ctx, func() bool {
		return s.status == ride.StatusCancelled || s.fatalErr != nil
	}); err != nil {
		return ride.StatusResult{}, err
	}
	if s.fatalErr != nil {
		return ride.StatusResult{}, s.fatalErr
	}
	return ride.StatusResult{Status: string(ride.StatusCancelled)}, nil
}

func (s *wfState) setMode(ctx workflow.Context, in ride.SetModeInput) (ride.SetModeResult, error) {
	ctx = handlerAO(ctx)
	prev := s.mode
	s.mode = in.Mode
	actIn := ride.SetModeActInput{RideID: s.in.RideID, Mode: in.Mode}
	if err := execMust(ctx, ride.ActSetMode, actIn, nil); err != nil {
		s.mode = prev
		return ride.SetModeResult{}, err
	}
	workflow.GetLogger(ctx).Info("ride mode", "ride_id", s.in.RideID, "mode", s.mode)
	return ride.SetModeResult{Mode: s.mode}, nil
}
