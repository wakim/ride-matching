package activities

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/valkey-io/valkey-go"

	"ridematching/internal/platform/valkeyx"
)

// PauseKey holds the global debug deadline, as a Unix timestamp in ms, with a
// 60 s TTL (valkey.md, CHANGES.md C05). There is no pause state in the process.
const PauseKey = "debug:pause_until_ms"

// PauseStore isolates Valkey so that the gate can be unit tested with a fake.
type PauseStore interface {
	UntilMs(ctx context.Context) (ms int64, ok bool, err error)
	SetUntilMs(ctx context.Context, ms int64) error
}

type valkeyPauseStore struct{ vk valkey.Client }

func NewValkeyPauseStore(vk valkey.Client) PauseStore {
	return &valkeyPauseStore{vk: vk}
}

func (s *valkeyPauseStore) UntilMs(ctx context.Context) (int64, bool, error) {
	raw, err := s.vk.Do(ctx, s.vk.B().Get().Key(PauseKey).Build()).ToString()
	if errors.Is(err, valkey.Nil) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("pause key read: %w", err)
	}
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("pause key parse %q: %w", raw, err)
	}
	return ms, true, nil
}

func (s *valkeyPauseStore) SetUntilMs(ctx context.Context, ms int64) error {
	cmd := s.vk.B().Set().Key(PauseKey).Value(strconv.FormatInt(ms, 10)).
		PxMilliseconds(valkeyx.DebugPauseTTL.Milliseconds()).Build()
	if err := s.vk.Do(ctx, cmd).Error(); err != nil {
		return fmt.Errorf("pause key write: %w", err)
	}
	return nil
}

// Gate is the global pause gate. Wait is called only by ReserveDriver,
// between acquiring the lock and the UPDATE in Postgres.
type Gate struct {
	store     PauseStore
	clock     Clock
	m         *Metrics
	poll      time.Duration
	closed    chan struct{}
	closeOnce sync.Once
	untilMS   atomic.Int64 // last observed deadline, for logs only
}

func NewGate(store PauseStore, clock Clock, m *Metrics) *Gate {
	return &Gate{
		store:  store,
		clock:  clock,
		m:      m,
		poll:   200 * time.Millisecond,
		closed: make(chan struct{}),
	}
}

// Pause writes now + d to Valkey (the endpoint in B07 validates 1..60 s);
// the last call wins.
func (g *Gate) Pause(ctx context.Context, d time.Duration) (time.Time, error) {
	until := g.clock.Now().Add(d)
	if err := g.store.SetUntilMs(ctx, until.UnixMilli()); err != nil {
		return time.Time{}, err
	}
	return until, nil
}

// Wait blocks while the pause deadline is in the future. It ignores activity
// context cancellation (a frozen process) and re-reads the key every poll,
// so an extension or an early deletion is observed; Close releases it.
func (g *Gate) Wait(ctx context.Context) bool {
	// The activity ctx may already be canceled; reads must still work.
	waitCtx := context.WithoutCancel(ctx)
	ms, ok, err := g.store.UntilMs(waitCtx)
	if err != nil {
		slog.WarnContext(ctx, "pause key unreadable", "err", err) // fail-open
		return false
	}
	if !ok || g.clock.Now().UnixMilli() >= ms {
		return false
	}

	g.m.PauseBlocked.Inc()
	g.m.PauseActive.Inc()
	defer g.m.PauseActive.Dec()
	g.untilMS.Store(ms)

	for {
		if g.clock.Now().UnixMilli() >= ms {
			return true
		}
		wait := g.poll
		if remain := ms - g.clock.Now().UnixMilli(); remain < wait.Milliseconds() {
			wait = time.Duration(remain) * time.Millisecond
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-g.closed:
			timer.Stop()
			return true
		}
		current, exists, err := g.store.UntilMs(waitCtx)
		if err != nil {
			slog.WarnContext(ctx, "pause key unreadable", "err", err)
			return true
		}
		if !exists {
			return true // key expired by TTL or deleted
		}
		ms = current
	}
}

// Close releases every Wait (worker shutdown).
func (g *Gate) Close() {
	g.closeOnce.Do(func() { close(g.closed) })
}

// Until returns the last deadline observed by Wait, for logging only.
func (g *Gate) Until() time.Time {
	ms := g.untilMS.Load()
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}
