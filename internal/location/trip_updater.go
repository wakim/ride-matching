package location

import (
	"context"
	"errors"
	"strings"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"

	"ridematching/internal/contracts/events"
	"ridematching/internal/contracts/ride"
)

// RideUpdater is the boundary between the handler and Temporal. It is small
// enough to be faked and is the only way a trip sends Updates (temporal.md).
type RideUpdater interface {
	Arrived(ctx context.Context, rideID string, at events.LatLng) error
	Complete(ctx context.Context, rideID string, at events.LatLng, distM, durS float64) error
}

// Classified errors returned by mapErr. Anything else is transient.
var (
	ErrInvalidState = errors.New("invalid_state")
	ErrTooFar       = errors.New("too_far")
	ErrRideNotFound = errors.New("workflow_not_found")
)

// temporalUpdater sends arrived/complete Updates with the contract's UpdateIDs
// and WaitForStage=Completed (C16).
type temporalUpdater struct {
	c client.Client
}

func NewTemporalUpdater(c client.Client) *temporalUpdater {
	return &temporalUpdater{c: c}
}

func (u *temporalUpdater) Arrived(ctx context.Context, rideID string, at events.LatLng) error {
	h, err := u.c.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
		WorkflowID:   ride.WorkflowID(rideID),
		UpdateName:   ride.UpdateArrived,
		UpdateID:     ride.UpdateIDArrived(rideID),
		Args:         []any{ride.ArrivedInput{At: at}},
		WaitForStage: client.WorkflowUpdateStageCompleted,
	})
	if err == nil {
		err = h.Get(ctx, nil)
	}
	return mapErr(err)
}

func (u *temporalUpdater) Complete(ctx context.Context, rideID string, at events.LatLng, distM, durS float64) error {
	h, err := u.c.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
		WorkflowID:   ride.WorkflowID(rideID),
		UpdateName:   ride.UpdateComplete,
		UpdateID:     ride.UpdateIDComplete(rideID),
		Args:         []any{ride.CompleteInput{At: at, DistM: distM, DurS: durS}},
		WaitForStage: client.WorkflowUpdateStageCompleted,
	})
	if err == nil {
		err = h.Get(ctx, nil)
	}
	return mapErr(err)
}

// mapErr classifies only the responses the contract defines; all other errors
// (Unavailable, DeadlineExceeded, ResourceExhausted, ...) remain transient.
func mapErr(err error) error {
	if err == nil {
		return nil
	}

	var appErr *temporal.ApplicationError
	if errors.As(err, &appErr) {
		code := appErr.Message()
		if code == "" {
			code = appErr.Error()
		}
		switch code {
		case ride.RejectInvalidState:
			return ErrInvalidState
		case ride.RejectTooFar:
			return ErrTooFar
		}
	}

	var notFound *serviceerror.NotFound
	if errors.As(err, &notFound) {
		return ErrRideNotFound
	}

	// Validator rejections can also arrive as plain errors with the exact code.
	switch err.Error() {
	case ride.RejectInvalidState:
		return ErrInvalidState
	case ride.RejectTooFar:
		return ErrTooFar
	}

	// An update to a closed/completed workflow has the same effect as a
	// nonexistent one: mark the hash and move on.
	msg := err.Error()
	if strings.Contains(msg, "workflow execution already completed") ||
		strings.Contains(msg, "workflow execution closed") ||
		strings.Contains(msg, "workflow is closed") {
		return ErrRideNotFound
	}
	return err
}
