package ride

import (
	"errors"

	"go.temporal.io/sdk/temporal"
)

// Non-retryable ApplicationError types (C07).
const (
	ErrTypeDriverTaken  = "ErrDriverTaken"
	ErrTypeFenceLost    = "ErrFenceLost"
	ErrTypeInvalidState = "ErrInvalidState"
)

// Domain errors used inside activities before converting them to Temporal
// application errors.
var (
	ErrDriverTaken  = errors.New("ErrDriverTaken")
	ErrFenceLost    = errors.New("ErrFenceLost")
	ErrInvalidState = errors.New("ErrInvalidState")
)

func NewErrDriverTaken(msg string) error {
	return temporal.NewNonRetryableApplicationError(msg, ErrTypeDriverTaken, nil)
}

func NewErrFenceLost(msg string) error {
	return temporal.NewNonRetryableApplicationError(msg, ErrTypeFenceLost, nil)
}

func NewErrInvalidState(msg string) error {
	return temporal.NewNonRetryableApplicationError(msg, ErrTypeInvalidState, nil)
}

func isType(err error, typ string) bool {
	var appErr *temporal.ApplicationError
	return errors.As(err, &appErr) && appErr.Type() == typ
}

func IsDriverTaken(err error) bool  { return isType(err, ErrTypeDriverTaken) }
func IsFenceLost(err error) bool    { return isType(err, ErrTypeFenceLost) }
func IsInvalidState(err error) bool { return isType(err, ErrTypeInvalidState) }
