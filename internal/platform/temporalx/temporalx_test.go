package temporalx

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"ridematching/internal/platform/config"
)

func TestDialUnreachableReturnsQuickly(t *testing.T) {
	cfg := config.Common{TemporalAddr: "127.0.0.1:1", TemporalNamespace: "default"}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	c, err := Dial(ctx, cfg, slog.Default())
	assert.Nil(t, c)
	require.Error(t, err)
	assert.Less(t, time.Since(start), 2*time.Second, "Dial must respect the short context")
}
