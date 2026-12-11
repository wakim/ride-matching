//go:build integration

package valkeyx

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	valkeycontainer "github.com/testcontainers/testcontainers-go/modules/valkey"
)

func TestValkeyIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	container, err := valkeycontainer.Run(ctx, "valkey/valkey:8.0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })

	host, err := container.Host(ctx)
	require.NoError(t, err)
	port, err := container.MappedPort(ctx, "6379")
	require.NoError(t, err)
	addr := net.JoinHostPort(host, port.Port())
	cl, err := NewClient(addr)
	require.NoError(t, err)
	defer cl.Close()

	require.NoError(t, Ping(ctx, cl))
	scripts, err := LoadScripts(ctx, cl)
	require.NoError(t, err)
	assert.True(t, scripts.Has(ScriptReleaseLock))
	assert.Contains(t, Names(), ScriptReleaseLock)

	ok, err := AcquireDriverLock(ctx, cl, 42, "ride-1", 30*time.Second)
	require.NoError(t, err)
	assert.True(t, ok)

	// A retry of the same activity renews the lock.
	ok, err = AcquireDriverLock(ctx, cl, 42, "ride-1", 30*time.Second)
	require.NoError(t, err)
	assert.True(t, ok)

	// Another ride is denied while the lock is held.
	ok, err = AcquireDriverLock(ctx, cl, 42, "ride-2", 30*time.Second)
	require.NoError(t, err)
	assert.False(t, ok)

	// Only the owner can release.
	deleted, err := scripts.ReleaseDriverLock(ctx, cl, 42, "ride-2")
	require.NoError(t, err)
	assert.False(t, deleted)
	deleted, err = scripts.ReleaseDriverLock(ctx, cl, 42, "ride-1")
	require.NoError(t, err)
	assert.True(t, deleted)
	deleted, err = scripts.ReleaseDriverLock(ctx, cl, 42, "ride-1")
	require.NoError(t, err)
	assert.False(t, deleted, "release is idempotent")

	// EVAL fallback: SCRIPT FLUSH wipes the cache, Exec still works.
	_, err = AcquireDriverLock(ctx, cl, 42, "ride-1", 30*time.Second)
	require.NoError(t, err)
	require.NoError(t, cl.Do(ctx, cl.B().ScriptFlush().Build()).Error())
	deleted, err = scripts.ReleaseDriverLock(ctx, cl, 42, "ride-1")
	require.NoError(t, err)
	assert.True(t, deleted, "EVAL fallback after SCRIPT FLUSH")

	// Unknown script name.
	res := scripts.Exec(ctx, cl, "does-not-exist", nil, nil)
	require.Error(t, res.Error())
	assert.True(t, errors.Is(res.Error(), ErrScriptNotFound),
		"got %v", res.Error())
}
