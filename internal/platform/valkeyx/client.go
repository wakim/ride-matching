package valkeyx

import (
	"context"
	"fmt"

	"github.com/valkey-io/valkey-go"
)

// NewClient creates a single-instance client with client-side caching
// disabled (see valkey.md and the task's pitfalls).
func NewClient(addr string) (valkey.Client, error) {
	c, err := valkey.NewClient(valkey.ClientOption{
		InitAddress:  []string{addr},
		DisableCache: true,
	})
	if err != nil {
		return nil, fmt.Errorf("valkeyx: new client: %w", err)
	}
	return c, nil
}

// Ping is a readiness check for httpx.Check.
func Ping(ctx context.Context, c valkey.Client) error {
	if err := c.Do(ctx, c.B().Ping().Build()).Error(); err != nil {
		return fmt.Errorf("valkeyx: ping: %w", err)
	}
	return nil
}
