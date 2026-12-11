package valkeyx

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKeyNames(t *testing.T) {
	assert.Equal(t, "drivers:all", KeyDriversAll)
	assert.Equal(t, "passengers:all", KeyPassengersAll)
	assert.Equal(t, "drivers:last_seen", KeyDriversLastSeen)
	assert.Equal(t, "sim:config", KeySimConfig)
	assert.Equal(t, "debug:pause_until_ms", KeyDebugPauseUntilMs)
	assert.Equal(t, "lock:driver:42", KeyDriverLock(42))
	assert.Equal(t, "trip:r1", KeyTrip("r1"))
	assert.Equal(t, "ride:r1:mode", KeyRideMode("r1"))
	assert.Equal(t, 6*time.Hour, TripTTL)
	assert.Equal(t, 24*time.Hour, RideModeTTL)
	assert.Equal(t, 60*time.Second, DebugPauseTTL)
}

func TestTripFields(t *testing.T) {
	fields := []string{TripDriverID, TripPhase, TripTargetLat, TripTargetLng, TripLastSeq,
		TripLastLat, TripLastLng, TripLastSimTsMs, TripDistM, TripStartSimTsMs,
		TripHits, TripArrivedAcked, TripCompleteAcked}
	assert.Equal(t, []string{
		"driver_id", "phase", "target_lat", "target_lng", "last_seq", "last_lat",
		"last_lng", "last_sim_ts_ms", "dist_m", "trip_start_sim_ts_ms", "hits",
		"arrived_acked", "complete_acked",
	}, fields)
}

func TestEmbeddedScripts(t *testing.T) {
	names := Names()
	assert.Contains(t, names, ScriptReleaseLock)
	assert.Equal(t, "release_lock", ScriptReleaseLock)
	assert.Equal(t, "apply_trip_position", ScriptApplyTripPosition)
	assert.False(t, (&Scripts{}).Has(ScriptReleaseLock), "empty Scripts has no loaded scripts")
	assert.True(t, errors.Is(ErrScriptNotFound, ErrScriptNotFound))
}

func TestAcquireLockRejectsBadTTL(t *testing.T) {
	ok, err := AcquireDriverLock(context.Background(), nil, 42, "r1", 0)
	assert.False(t, ok)
	require.Error(t, err)
}
