//go:build e2e

package harness

import (
	"context"
	"fmt"
	"time"
)

// Eventually runs fn until it returns nil or the timeout elapses, returning the
// last error. It stops early when ctx is done.
func Eventually(ctx context.Context, timeout, interval time.Duration, fn func() error) error {
	deadline := time.Now().Add(timeout)
	var last error
	for {
		last = fn()
		if last == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timeout after %s: %w", timeout, last)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait interrupted: %w (last: %w)", ctx.Err(), last)
		case <-time.After(interval):
		}
	}
}

// Sleep waits for d, honoring cancellation of ctx.
func Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
