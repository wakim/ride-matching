package rideapi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	enums "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	workflowservice "go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"

	"ridematching/internal/contracts/ride"
)

// updateTimeout bounds every synchronous Update call.
const updateTimeout = 30 * time.Second

// Dev search limits: one page is 100 executions and the endpoint returns at
// most 1000, so a broad query cannot flood the panel.
const (
	searchPageSize   = 100
	searchMaxResults = 1000
)

// Temporal is the slice of the SDK used by the HTTP handlers. Fakes implement
// it in unit tests.
type Temporal interface {
	// StartRide returns alreadyStarted=true on WorkflowExecutionAlreadyStarted.
	StartRide(ctx context.Context, in ride.RideInput) (alreadyStarted bool, err error)
	// Update sends the Update, waits for Completed and decodes the result into out.
	Update(ctx context.Context, rideID, name, updateID string, arg, out any) error
	// SearchRides lists workflow executions matching a visibility query.
	SearchRides(ctx context.Context, query string) ([]SearchRide, error)
}

type sdkTemporal struct{ c client.Client }

// NewTemporal returns the Temporal SDK adapter.
func NewTemporal(c client.Client) Temporal { return &sdkTemporal{c: c} }

func (t *sdkTemporal) StartRide(ctx context.Context, in ride.RideInput) (bool, error) {
	_, err := t.c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                       ride.WorkflowID(in.RideID),
		TaskQueue:                ride.TaskQueue,
		WorkflowIDReusePolicy:    enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
		WorkflowIDConflictPolicy: enums.WORKFLOW_ID_CONFLICT_POLICY_FAIL,
		// Without this the SDK swallows WorkflowExecutionAlreadyStarted and
		// returns a run handle, so the HTTP handler could never answer 200.
		WorkflowExecutionErrorWhenAlreadyStarted: true,
	}, ride.WorkflowType, in)
	var already *serviceerror.WorkflowExecutionAlreadyStarted
	if errors.As(err, &already) {
		return true, nil
	}
	return false, err
}

func (t *sdkTemporal) Update(ctx context.Context, rideID, name, updateID string, arg, out any) error {
	ctx, cancel := context.WithTimeout(ctx, updateTimeout)
	defer cancel()

	h, err := t.c.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
		WorkflowID:   ride.WorkflowID(rideID),
		UpdateID:     updateID,
		UpdateName:   name,
		Args:         []any{arg},
		WaitForStage: client.WorkflowUpdateStageCompleted,
	})
	if err != nil {
		return classify(err)
	}
	return classify(h.Get(ctx, out))
}

// SearchRides pages through visibility until it has searchMaxResults
// executions or Temporal has no more pages.
func (t *sdkTemporal) SearchRides(ctx context.Context, query string) ([]SearchRide, error) {
	out := make([]SearchRide, 0, searchPageSize)
	var pageToken []byte
	for {
		resp, err := t.c.ListWorkflow(ctx, &workflowservice.ListWorkflowExecutionsRequest{
			Query:         query,
			PageSize:      searchPageSize,
			NextPageToken: pageToken,
		})
		if err != nil {
			var invalid *serviceerror.InvalidArgument
			if errors.As(err, &invalid) {
				return nil, fmt.Errorf("%w: %w", ErrInvalidSearchQuery, err)
			}
			return nil, err
		}
		for _, info := range resp.GetExecutions() {
			out = append(out, searchRide(info))
			if len(out) >= searchMaxResults {
				return out, nil
			}
		}
		pageToken = resp.GetNextPageToken()
		if len(pageToken) == 0 {
			return out, nil
		}
	}
}

// RejectedError carries a validator rejection code (temporal.md).
type RejectedError struct{ Code string }

func (e RejectedError) Error() string { return fmt.Sprintf("rideapi: rejected: %s", e.Code) }

var (
	// ErrWorkflowGone means the workflow does not exist or is already closed.
	ErrWorkflowGone = errors.New("rideapi: workflow gone")
	// ErrTimeout means the Update deadline was exceeded.
	ErrTimeout = errors.New("rideapi: update timeout")
)

// classify maps SDK errors to the typed errors used by the HTTP layer. Use
// ApplicationError.Message() for the code: Error() may include prefixes.
func classify(err error) error {
	if err == nil {
		return nil
	}

	var appErr *temporal.ApplicationError
	if errors.As(err, &appErr) {
		switch appErr.Message() {
		case ride.RejectOfferNotCurrent, ride.RejectInvalidState, ride.RejectTooFar:
			return RejectedError{Code: appErr.Message()}
		}
	}

	var notFound *serviceerror.NotFound
	if errors.As(err, &notFound) {
		return ErrWorkflowGone
	}
	if strings.Contains(err.Error(), "workflow execution already completed") {
		return ErrWorkflowGone
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrTimeout
	}
	return err
}
