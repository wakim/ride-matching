package relay

import (
	"context"
	"time"
)

const (
	backoffMin    = 100 * time.Millisecond
	backoffMax    = 5 * time.Second
	backoffFactor = 2
)

// backoff is the shared 100 ms x2, max 5 s retry delay.
type backoff struct {
	current time.Duration
}

func (b *backoff) next() time.Duration {
	switch {
	case b.current < backoffMin:
		b.current = backoffMin
	case b.current < backoffMax/backoffFactor:
		b.current *= backoffFactor
	default:
		b.current = backoffMax
	}
	return b.current
}

func (b *backoff) reset() {
	b.current = 0
}

// wait sleeps for d or returns false when ctx is canceled.
func wait(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
