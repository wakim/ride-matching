package pgx

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewPoolRejectsBadDSN(t *testing.T) {
	p, err := NewPool(context.Background(), "not a dsn")
	assert.Nil(t, p)
	require.Error(t, err)
}

func TestNewPoolRespectsContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	p, err := NewPool(ctx, "postgres://rm:rm@127.0.0.1:1/rm?sslmode=disable")
	assert.Nil(t, p)
	require.Error(t, err)
}
