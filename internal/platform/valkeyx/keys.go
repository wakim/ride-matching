package valkeyx

import "time"

// Valkey keys (valkey.md).
const (
	KeyDriversAll        = "drivers:all"
	KeyPassengersAll     = "passengers:all"
	KeyDriversLastSeen   = "drivers:last_seen"
	KeySimConfig         = "sim:config"
	KeyDebugPauseUntilMs = "debug:pause_until_ms"
)

const (
	TripTTL       = 6 * time.Hour
	RideModeTTL   = 24 * time.Hour
	DebugPauseTTL = 60 * time.Second
)

func KeyDriverLock(driverID int) string { return "lock:driver:" + itoa(driverID) }
func KeyTrip(rideID string) string      { return "trip:" + rideID }
func KeyRideMode(rideID string) string  { return "ride:" + rideID + ":mode" }

// Fields of trip:{ride_id}.
const (
	TripDriverID      = "driver_id"
	TripPhase         = "phase"
	TripTargetLat     = "target_lat"
	TripTargetLng     = "target_lng"
	TripLastSeq       = "last_seq"
	TripLastLat       = "last_lat"
	TripLastLng       = "last_lng"
	TripLastSimTsMs   = "last_sim_ts_ms"
	TripDistM         = "dist_m"
	TripStartSimTsMs  = "trip_start_sim_ts_ms"
	TripHits          = "hits"
	TripArrivedAcked  = "arrived_acked"
	TripCompleteAcked = "complete_acked"
)

// Script names are file names without the .lua extension.
const (
	ScriptReleaseLock       = "release_lock"
	ScriptApplyTripPosition = "apply_trip_position"
)

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
