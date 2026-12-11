package outbox

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestErrRideNotFound(t *testing.T) {
	assert.EqualError(t, ErrRideNotFound, "outbox: ride not found")
}
