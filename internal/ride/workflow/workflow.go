// Package workflow implements the deterministic RideWorkflow described in
// docs/contracts/temporal.md. It has no dependency on internal/ride/activities:
// activities are called by their contract names, so B05 and B06 can be built
// in parallel.
package workflow

import (
	"fmt"
	"time"

	"ridematching/internal/contracts/ride"

	"go.temporal.io/sdk/workflow"
)

type phase uint8

const (
	phaseEnd phase = iota
	phaseSearch
	phaseAssigned
	phaseCancel
)

// RideWorkflow is registered by B07 under ride.WorkflowType. Updates and the
// Query are registered before CreateRide, so a cancel arriving right after the
// start is accepted.
func RideWorkflow(ctx workflow.Context, in ride.RideInput) error {
	ctx = workflow.WithActivityOptions(ctx, defaultAO())
	s := newState(in)

	if err := s.register(ctx); err != nil {
		return err
	}
	s.setStartAttrs(ctx)
	if err := execMust(ctx, ride.ActCreateRide, in, nil); err != nil {
		return s.fail(ctx, fmt.Errorf("create ride: %w", err))
	}

	current := phaseSearch
	var err error
	for {
		switch current {
		case phaseSearch:
			current, err = s.search(ctx)
		case phaseAssigned:
			current, err = s.runAssigned(ctx)
		case phaseCancel:
			err = s.compensateCancel(ctx)
			current = phaseEnd
		case phaseEnd:
			if s.fatalErr != nil {
				err = s.fatalErr
			}
			if awaitErr := workflow.Await(ctx, func() bool {
				return workflow.AllHandlersFinished(ctx)
			}); awaitErr != nil {
				return awaitErr
			}
			return err
		}
		if err != nil {
			current = phaseEnd
			if s.fatalErr == nil {
				s.fatalErr = err
			}
		}
	}
}

func (s *wfState) register(ctx workflow.Context) error {
	if err := workflow.SetQueryHandler(ctx, ride.QueryState,
		func() (ride.RideState, error) { return s.snapshot(), nil }); err != nil {
		return fmt.Errorf("register state query: %w", err)
	}
	updates := []struct {
		name      string
		handler   any
		validator any
	}{
		// The validator must take the same parameters as the handler without
		// the leading workflow.Context (SDK v1.53 validateEquivalentParams),
		// so bind the state here instead of passing it as a parameter.
		{ride.UpdateAnswerOffer, s.answerOffer,
			func(in ride.AnswerOfferInput) error { return validateAnswerOffer(s, in) }},
		{ride.UpdateArrived, s.arrived,
			func(in ride.ArrivedInput) error { return validateArrived(s, in) }},
		{ride.UpdateStart, s.start,
			func(in ride.StartInput) error { return validateStart(s, in) }},
		{ride.UpdateComplete, s.complete,
			func(in ride.CompleteInput) error { return validateComplete(s, in) }},
		{ride.UpdateCancel, s.cancel,
			func(in ride.CancelInput) error { return validateCancel(s, in) }},
		{ride.UpdateSetMode, s.setMode,
			func(in ride.SetModeInput) error { return validateSetMode(s, in) }},
	}
	for _, u := range updates {
		if err := workflow.SetUpdateHandlerWithOptions(ctx, u.name, u.handler,
			workflow.UpdateHandlerOptions{Validator: u.validator}); err != nil {
			return fmt.Errorf("register update %s: %w", u.name, err)
		}
	}
	return nil
}

// fail records the fatal error and logs it with ride_id.
func (s *wfState) fail(ctx workflow.Context, err error) error {
	s.fatalErr = err
	workflow.GetLogger(ctx).Error("ride workflow failed",
		"ride_id", s.in.RideID, "error", err.Error())
	return err
}

// findCandidates uses the default options. An error means a round with no
// candidates; Exclude is a copy of s.tried at the time of the call.
func (s *wfState) findCandidates(ctx workflow.Context) ([]ride.Candidate, error) {
	excluded := make([]int, len(s.tried))
	copy(excluded, s.tried)
	in := ride.FindCandidatesInput{
		RideID:  s.in.RideID,
		Pickup:  s.in.Pickup,
		RadiusM: s.in.Timing.RadiusForRound(s.searchRound),
		Exclude: excluded,
		Limit:   ride.CandidateLimit,
	}
	var cands []ride.Candidate
	err := workflow.ExecuteActivity(ctx, ride.ActFindCandidates, in).Get(ctx, &cands)
	return cands, err
}

func (s *wfState) reserve(ctx workflow.Context, cand ride.Candidate, round int, expiresAt time.Time) (ride.Hold, error) {
	ctxReserve := workflow.WithActivityOptions(ctx, reserveAO())
	in := ride.ReserveDriverInput{
		RideID:    s.in.RideID,
		DriverID:  cand.DriverID,
		Round:     round,
		Seq:       s.seq,
		ExpiresAt: expiresAt,
		DistanceM: cand.DistanceM,
	}
	var hold ride.Hold
	err := execMust(ctxReserve, ride.ActReserveDriver, in, &hold)
	return hold, err
}

// search is the matching loop. It returns the next phase to run.
func (s *wfState) search(ctx workflow.Context) (phase, error) {
	if s.cancelRequested {
		return phaseCancel, nil
	}
	for round := 1; round <= s.in.Timing.MaxRounds; round++ {
		if s.cancelRequested {
			return phaseCancel, nil
		}
		s.searchRound = round
		s.sub = ride.SubSearching

		cands, err := s.findCandidates(ctx)
		if err != nil {
			workflow.GetLogger(ctx).Warn("find candidates failed",
				"ride_id", s.in.RideID, "round", round, "error", err.Error())
			cands = nil
		}
		if len(cands) == 0 {
			// C09: only a round without candidates waits RoundBackoff, and
			// never after the last round (C30). Cancel interrupts the wait.
			if round < s.in.Timing.MaxRounds {
				if _, waitErr := workflow.AwaitWithTimeout(ctx, s.in.Timing.RoundBackoff,
					func() bool { return s.cancelRequested }); waitErr != nil {
					return phaseEnd, s.fail(ctx, fmt.Errorf("wait for next round: %w", waitErr))
				}
			}
			continue
		}

		for _, cand := range cands {
			if s.cancelRequested {
				return phaseCancel, nil
			}
			s.tried = append(s.tried, cand.DriverID)
			s.seq++ // C01: a new seq per attempt, even after ErrDriverTaken
			expiresAt := workflow.Now(ctx).Add(s.in.Timing.OfferTimeout)
			hold, err := s.reserve(ctx, cand, round, expiresAt)
			if err != nil {
				if isType(err, ride.ErrTypeDriverTaken) {
					s.logOffer(ctx, ride.Hold{DriverID: cand.DriverID, Round: round, Seq: s.seq}, "taken")
				} else {
					workflow.GetLogger(ctx).Warn("reserve driver exhausted",
						"ride_id", s.in.RideID, "driver_id", cand.DriverID,
						"seq", s.seq, "error", err.Error())
				}
				continue
			}
			if s.status == ride.StatusRequested {
				s.setStatus(ctx, ride.StatusMatching) // C10
			}
			s.current = &hold
			s.sub = ride.SubOffering
			s.answerResult = ""

			wait := max(0, expiresAt.Sub(workflow.Now(ctx)))
			if _, waitErr := workflow.AwaitWithTimeout(ctx, wait, func() bool {
				return s.sub != ride.SubOffering || s.cancelRequested
			}); waitErr != nil {
				return phaseEnd, s.fail(ctx, fmt.Errorf("wait for offer answer: %w", waitErr))
			}

			if s.sub == ride.SubOffering {
				// Timer or cancel: decide EXPIRING in this same workflow task
				// (C03), before scheduling ExpireOffer.
				s.sub = ride.SubExpiring
				s.logOffer(ctx, hold, "expired")
				if err := execMust(ctx, ride.ActExpireOffer, hold, nil); err != nil {
					return phaseEnd, s.fail(ctx, fmt.Errorf("expire offer: %w", err))
				}
				s.current = nil
				if s.cancelRequested {
					return phaseCancel, nil
				}
				continue
			}

			if err := workflow.Await(ctx, func() bool { return s.sub != ride.SubConfirming }); err != nil {
				return phaseEnd, s.fail(ctx, fmt.Errorf("wait for offer handler: %w", err))
			}
			s.current = nil
			if s.handlerErr != nil {
				return phaseEnd, s.fail(ctx, s.handlerErr)
			}
			switch s.answerResult {
			case ride.ResultAssigned:
				if s.cancelRequested {
					return phaseCancel, nil
				}
				return phaseAssigned, nil
			case ride.ResultLost, ride.ResultRejected:
				continue
			default:
				return phaseEnd, s.fail(ctx, fmt.Errorf("unexpected answer result %q", s.answerResult))
			}
		}
	}

	if s.cancelRequested {
		return phaseCancel, nil
	}
	if err := execMust(ctx, ride.ActMarkNoDriver, ride.MarkNoDriverInput{
		RideID: s.in.RideID, Rounds: s.in.Timing.MaxRounds,
	}, nil); err != nil {
		return phaseEnd, s.fail(ctx, fmt.Errorf("mark no driver: %w", err))
	}
	s.setStatus(ctx, ride.StatusNoDriver)
	s.sub = ride.SubNone
	return phaseEnd, nil
}

func (s *wfState) runAssigned(ctx workflow.Context) (phase, error) {
	s.sub = ride.SubNone
	if err := workflow.Await(ctx, func() bool {
		return s.status == ride.StatusArrived || s.cancelRequested
	}); err != nil {
		return phaseEnd, s.fail(ctx, fmt.Errorf("wait for arrival: %w", err))
	}
	if s.cancelRequested {
		return phaseCancel, nil
	}

	// The no-show timer counts from ARRIVED; start (IN_PROGRESS) or a cancel
	// stops it.
	arrivedInTime, awaitErr := workflow.AwaitWithTimeout(ctx, s.in.Timing.ArrivalWait, func() bool {
		return s.status != ride.StatusArrived || s.cancelRequested
	})
	if awaitErr != nil {
		return phaseEnd, s.fail(ctx, fmt.Errorf("wait for arrival: %w", awaitErr))
	}
	if !arrivedInTime {
		s.setStatus(ctx, ride.StatusNoShow)
		if err := execMust(ctx, ride.ActReleaseDriver, ride.ReleaseDriverInput{
			RideID: s.in.RideID, Hold: *s.assigned,
		}, nil); err != nil {
			return phaseEnd, s.fail(ctx, fmt.Errorf("release driver on no-show: %w", err))
		}
		if err := execMust(ctx, ride.ActMarkNoShow, ride.MarkNoShowInput{
			RideID: s.in.RideID, DriverID: s.assigned.DriverID,
		}, nil); err != nil {
			return phaseEnd, s.fail(ctx, fmt.Errorf("mark no-show: %w", err))
		}
		return phaseEnd, nil
	}
	if s.cancelRequested {
		return phaseCancel, nil
	}

	// The complete handler already did ReleaseDriver + CompleteRide and
	// responded; fatalErr unblocks this wait if one of them failed.
	if err := workflow.Await(ctx, func() bool {
		return s.status == ride.StatusCompleted || s.cancelRequested || s.fatalErr != nil
	}); err != nil {
		return phaseEnd, s.fail(ctx, fmt.Errorf("wait for completion: %w", err))
	}
	if s.fatalErr != nil {
		return phaseEnd, s.fatalErr
	}
	if s.cancelRequested {
		return phaseCancel, nil
	}

	ctxCharge := workflow.WithActivityOptions(ctx, chargeAO())
	if err := workflow.ExecuteActivity(ctxCharge, ride.ActChargePayment, ride.ChargePaymentInput{
		RideID: s.in.RideID, AmountCents: s.fareCents,
	}).Get(ctxCharge, nil); err != nil {
		return phaseEnd, s.fail(ctx, fmt.Errorf("charge payment: %w", err))
	}
	return phaseEnd, nil
}

func (s *wfState) compensateCancel(ctx workflow.Context) error {
	if s.status != statusCancelling {
		s.setStatus(ctx, statusCancelling)
	}
	var driverID *int
	if s.assigned != nil {
		relIn := ride.ReleaseDriverInput{RideID: s.in.RideID, Hold: *s.assigned}
		if err := execMust(ctx, ride.ActReleaseDriver, relIn, nil); err != nil {
			return fmt.Errorf("release driver on cancel: %w", err)
		}
		driverID = &s.assigned.DriverID
	}
	actIn := ride.CancelRideInput{
		RideID: s.in.RideID, Reason: s.cancelReason, DriverID: driverID,
	}
	if err := execMust(ctx, ride.ActCancelRide, actIn, nil); err != nil {
		return fmt.Errorf("cancel ride: %w", err)
	}
	s.setStatus(ctx, ride.StatusCancelled)
	return nil
}
