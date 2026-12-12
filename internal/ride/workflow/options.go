package workflow

import (
	"errors"
	"time"

	"ridematching/internal/contracts/ride"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

// execMust re-executes an idempotent activity up to three times when it fails
// with a retryable error after the RetryPolicy was exhausted. The 2 s pause
// uses workflow.Sleep, never time.Sleep.
const (
	execMustMaxExecutions = 3
	execMustBackoff       = 2 * time.Second
	chargeMaxInterval     = 30 * time.Second
)

var nonRetryable = []string{
	ride.ErrTypeDriverTaken,
	ride.ErrTypeFenceLost,
	ride.ErrTypeInvalidState,
}

// handlerAO returns ctx with the default activity options. Update handlers
// run in their own coroutine from the workflow root context, so they do not
// inherit the options set on the main body's context in RideWorkflow.
func handlerAO(ctx workflow.Context) workflow.Context {
	return workflow.WithActivityOptions(ctx, defaultAO())
}

func defaultAO() workflow.ActivityOptions {
	return workflow.ActivityOptions{
		TaskQueue:              ride.TaskQueue,
		StartToCloseTimeout:    ride.ActStartToClose,
		ScheduleToCloseTimeout: ride.ActScheduleToClose,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        ride.ActRetryInitial,
			BackoffCoefficient:     ride.ActRetryBackoff,
			MaximumAttempts:        ride.ActRetryMaxAttempts,
			NonRetryableErrorTypes: nonRetryable,
		},
	}
}

// reserveAO covers the debug pause (temporal.md#debug-pause, C05).
func reserveAO() workflow.ActivityOptions {
	o := defaultAO()
	o.StartToCloseTimeout = ride.ReserveStartToClose
	o.ScheduleToCloseTimeout = ride.ReserveScheduleToClose
	return o
}

func chargeAO() workflow.ActivityOptions {
	o := defaultAO()
	o.ScheduleToCloseTimeout = ride.ChargeScheduleToClose
	o.RetryPolicy.MaximumAttempts = 0 // unlimited, bounded by ScheduleToClose
	o.RetryPolicy.MaximumInterval = chargeMaxInterval
	return o
}

// isType also unwraps *temporal.ActivityError, which is how application errors
// from activities reach the workflow.
func isType(err error, typ string) bool {
	var appErr *temporal.ApplicationError
	return errors.As(err, &appErr) && appErr.Type() == typ
}

func isNonRetryable(err error) bool {
	for _, typ := range nonRetryable {
		if isType(err, typ) {
			return true
		}
	}
	return false
}

// execMust runs name with the activity options already set on ctx. An output is
// optional: pass nil for activities without a result. Idempotency of B05/B06
// activities makes a re-execution safe.
func execMust(ctx workflow.Context, name string, in any, out any) error {
	var err error
	for attempt := 1; attempt <= execMustMaxExecutions; attempt++ {
		err = workflow.ExecuteActivity(ctx, name, in).Get(ctx, out)
		if err == nil {
			return nil
		}
		if isNonRetryable(err) {
			return err
		}
		if attempt == execMustMaxExecutions {
			break
		}
		if sleepErr := workflow.Sleep(ctx, execMustBackoff); sleepErr != nil {
			return sleepErr
		}
	}
	return err
}
