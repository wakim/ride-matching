package ride

import (
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"
)

func TestConstantsAndIDs(t *testing.T) {
	assert.Equal(t, "default", Namespace)
	assert.Equal(t, "ride", TaskQueue)
	assert.Equal(t, "RideWorkflow", WorkflowType)
	assert.Equal(t, "state", QueryState)
	assert.Equal(t, "ride-r1", WorkflowID("r1"))
	assert.Equal(t, "r1:arrived", UpdateIDArrived("r1"))
	assert.Equal(t, "r1:start", UpdateIDStart("r1"))
	assert.Equal(t, "r1:complete", UpdateIDComplete("r1"))
	assert.Equal(t, "r1:cancel", UpdateIDCancel("r1"))
	assert.Equal(t, "r1:mode:2", UpdateIDSetMode("r1", 2))

	assert.Equal(t, "answer-offer", UpdateAnswerOffer)
	assert.Equal(t, "set-mode", UpdateSetMode)
	assert.Equal(t, "EXPIRING", string(SubExpiring))
	assert.Equal(t, "SetMode", ActSetMode)
	assert.Equal(t, "offer_not_current", RejectOfferNotCurrent)
	assert.Equal(t, 100.0, ArrivalTolM)
	assert.Equal(t, "ErrInvalidState", ErrTypeInvalidState)
}

func TestRound2Fields(t *testing.T) {
	h := Hold{OfferID: "r:3", DriverID: 42, Fence: 7, Round: 2, Seq: 3}
	assert.Equal(t, 3, h.Seq)
	in := ReserveDriverInput{RideID: "r", DriverID: 42, Round: 2, Seq: 3, DistanceM: 842.5}
	assert.Equal(t, 3, in.Seq)
	assert.Equal(t, 842.5, in.DistanceM)
	timing := Timing{RoundBackoff: 3 * time.Second}
	assert.Equal(t, 3*time.Second, timing.RoundBackoff)
	assert.NotContains(t, structFields(RideState{}), "Version")
	assert.Contains(t, structFields(RideState{}), "CurrentOffer")
}

func structFields(v any) []string {
	t := reflect.TypeOf(v)
	out := make([]string, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		out = append(out, t.Field(i).Name)
	}
	return out
}

func TestFare(t *testing.T) {
	assert.Equal(t, 500, Fare(0, 0))
	assert.Equal(t, 2150, Fare(5000, 600))
	assert.Equal(t, 850, Fare(1234, 61))
}

func TestRadiusForRound(t *testing.T) {
	tm := Timing{SearchRadiiM: []float64{1000, 2000, 3000, 5000, 8000}}
	assert.Equal(t, float64(1000), tm.RadiusForRound(1))
	assert.Equal(t, float64(3000), tm.RadiusForRound(3))
	assert.Equal(t, float64(8000), tm.RadiusForRound(9))
	assert.Equal(t, float64(1000), tm.RadiusForRound(0))
	assert.Zero(t, Timing{}.RadiusForRound(1))
}

func TestErrors(t *testing.T) {
	err := NewErrInvalidState("x")
	require.Error(t, err)
	assert.True(t, IsInvalidState(err))
	assert.False(t, IsDriverTaken(err))
	assert.False(t, IsFenceLost(err))
	var appErr *temporal.ApplicationError
	require.ErrorAs(t, err, &appErr)
	assert.Equal(t, ErrTypeInvalidState, appErr.Type())
	assert.True(t, appErr.NonRetryable())

	taken := NewErrDriverTaken("x")
	assert.True(t, IsDriverTaken(taken))
	assert.False(t, IsFenceLost(taken))
	lost := NewErrFenceLost("x")
	assert.True(t, IsFenceLost(lost))
	assert.False(t, IsDriverTaken(lost))
	assert.False(t, IsDriverTaken(nil))
	assert.False(t, IsInvalidState(assert.AnError))
}

func TestTerminal(t *testing.T) {
	for _, s := range []Status{StatusCompleted, StatusCancelled, StatusNoShow, StatusNoDriver} {
		assert.True(t, s.Terminal(), "%s", s)
	}
	for _, s := range []Status{StatusRequested, StatusMatching, StatusAssigned, StatusArrived, StatusInProgress, Status("")} {
		assert.False(t, s.Terminal(), "%s", s)
	}
}
