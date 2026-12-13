package workflow

import (
	"strconv"

	"ridematching/internal/contracts/ride"
	"ridematching/internal/platform/temporalx"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

// Ride modes (temporal.md#updates, CHANGES.md C11). They are literals of
// rides.mode in database.md, not new contract identifiers.
const (
	modeAuto   = "auto"
	modeManual = "manual"
)

// Internal statuses: they appear in the "state" Query but are never written
// to rides.status (the database only knows ride.Status constants).
const (
	statusArriving   ride.Status = "ARRIVING"
	statusStarting   ride.Status = "STARTING"
	statusCompleting ride.Status = "COMPLETING"
	statusCancelling ride.Status = "CANCELLING" //nolint:misspell // internal status literal
)

// wfState is the workflow's private state. Only the workflow's coroutines touch
// it; the SDK serializes it in the history, so all mutations are deterministic.
type wfState struct {
	in ride.RideInput

	status          ride.Status
	sub             ride.Sub
	searchRound     int
	seq             int // per-ride offer counter (C01); gaps are normal
	mode            string
	tried           []int // attempt order; becomes FindCandidatesInput.Exclude
	current         *ride.Hold
	answerResult    string // ASSIGNED | REJECTED | LOST, set by answer-offer
	assigned        *ride.Hold
	cancelRequested bool
	cancelReason    string
	completeIn      *ride.CompleteInput
	fareCents       int
	handlerErr      error // fatal error raised inside an Update handler
	fatalErr        error // fatal error raised by the main body
}

func newState(in ride.RideInput) *wfState {
	return &wfState{
		in:     in,
		status: ride.StatusRequested,
		sub:    ride.SubNone,
		mode:   modeAuto,
	}
}

// snapshot is the answer of the "state" Query. There is no Version (C06): the
// workflow does not know rides.version, the dashboard reads it from Postgres.
func (s *wfState) snapshot() ride.RideState {
	driverID := 0
	if s.assigned != nil {
		driverID = s.assigned.DriverID
	}
	return ride.RideState{
		Status:       s.status,
		Sub:          s.sub,
		Round:        s.searchRound,
		CurrentOffer: s.current,
		DriverID:     driverID,
		Mode:         s.mode,
	}
}

// setStatus changes the status, logs the transition with ride_id and mirrors
// contract statuses into the RideStatus search attribute.
func (s *wfState) setStatus(ctx workflow.Context, to ride.Status) {
	from := s.status
	s.status = to
	workflow.GetLogger(ctx).Info("ride status",
		"ride_id", s.in.RideID, "from", string(from), "to", string(to))
	if value, ok := searchStatus(to); ok {
		s.setAttrs(ctx, temporalx.RideStatusKey.ValueSet(value))
	}
}

// setStartAttrs sets the attributes known when the workflow starts.
func (s *wfState) setStartAttrs(ctx workflow.Context) {
	s.setAttrs(ctx,
		temporalx.RideIDKey.ValueSet(s.in.RideID),
		temporalx.PassengerIDKey.ValueSet(strconv.Itoa(s.in.PassengerID)),
		temporalx.RideStatusKey.ValueSet(string(ride.StatusRequested)),
	)
}

// setDriverAttr records the driver that won the offer.
func (s *wfState) setDriverAttr(ctx workflow.Context, driverID int) {
	s.setAttrs(ctx, temporalx.DriverIDKey.ValueSet(strconv.Itoa(driverID)))
}

// searchStatus maps a workflow status to the RideStatus attribute. The internal
// transitional statuses (arriving, starting, completing, cancel in progress)
// are not part of the contract and are never exposed.
func searchStatus(st ride.Status) (string, bool) {
	switch st {
	case ride.StatusRequested, ride.StatusMatching, ride.StatusAssigned,
		ride.StatusArrived, ride.StatusInProgress, ride.StatusCompleted,
		ride.StatusCancelled, ride.StatusNoShow, ride.StatusNoDriver:
		return string(st), true
	default:
		return "", false
	}
}

// setAttrs upserts search attributes and logs a failure instead of failing the
// workflow. A name that is not registered in the namespace is rejected by the
// server when the workflow task completes, so the hook Job must have run.
func (s *wfState) setAttrs(ctx workflow.Context, updates ...temporal.SearchAttributeUpdate) {
	if err := workflow.UpsertTypedSearchAttributes(ctx, updates...); err != nil {
		workflow.GetLogger(ctx).Error("upsert search attributes",
			"ride_id", s.in.RideID, "error", err.Error())
	}
}

// logOffer logs one offer outcome. result is one of
// assigned|rejected|lost|expired|taken (see "Metrics and logs").
func (s *wfState) logOffer(ctx workflow.Context, hold ride.Hold, result string) {
	workflow.GetLogger(ctx).Info("ride offer",
		"ride_id", s.in.RideID,
		"offer_id", hold.OfferID,
		"driver_id", hold.DriverID,
		"seq", hold.Seq,
		"round", hold.Round,
		"result", result,
	)
}
