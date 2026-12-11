package valkeyx

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/valkey-io/valkey-go"
)

// AcquireDriverLock implements SET NX PX with the retry rule of valkey.md:
// if the lock is already held by the same ride, it is a retry of the same
// activity and the TTL is renewed. A different owner is denied.
func AcquireDriverLock(ctx context.Context, c valkey.Client, driverID int, rideID string, ttl time.Duration) (bool, error) {
	ms := ttl.Milliseconds()
	if ms <= 0 {
		return false, errors.New("valkeyx: lock TTL must be positive")
	}
	key := KeyDriverLock(driverID)
	_, err := c.Do(ctx, c.B().Set().Key(key).Value(rideID).Nx().PxMilliseconds(ms).Build()).ToString()
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, valkey.Nil) {
		return false, fmt.Errorf("valkeyx: acquire lock: %w", err)
	}

	owner, err := c.Do(ctx, c.B().Get().Key(key).Build()).ToString()
	if errors.Is(err, valkey.Nil) {
		return false, nil // the lock expired between SET and GET
	}
	if err != nil {
		return false, fmt.Errorf("valkeyx: read lock: %w", err)
	}
	if owner != rideID {
		return false, nil
	}
	if err := c.Do(ctx, c.B().Pexpire().Key(key).Milliseconds(ms).Build()).Error(); err != nil {
		return false, fmt.Errorf("valkeyx: renew lock: %w", err)
	}
	return true, nil
}

// ReleaseDriverLock deletes the lock only when it belongs to rideID.
func (s *Scripts) ReleaseDriverLock(ctx context.Context, c valkey.Client, driverID int, rideID string) (bool, error) {
	if s == nil || !s.Has(ScriptReleaseLock) {
		return false, ErrScriptNotFound
	}
	n, err := s.Exec(ctx, c, ScriptReleaseLock,
		[]string{KeyDriverLock(driverID)}, []string{rideID}).AsInt64()
	if err != nil {
		return false, fmt.Errorf("valkeyx: release lock: %w", err)
	}
	return n == 1, nil
}
