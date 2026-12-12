package simulator

import "time"

// Clock is the source of real time. Tests inject a fixed clock so the tick
// loop and movement are deterministic.
type Clock interface {
	Now() time.Time
}

// RealClock is the system clock.
type RealClock struct{}

// Now returns time.Now().
func (RealClock) Now() time.Time { return time.Now() }

// SimNow maps a real Unix millisecond instant to the simulated clock
// (config.md, CHANGES.md C23):
//
//	sim_ts_ms = SIM_EPOCH_MS + (now_ms - SIM_EPOCH_MS) * TIME_WARP
//
// With TIME_WARP=1 it is exactly the real clock. TIME_WARP is validated at
// boot (>= 1), so the slope is always positive.
func SimNow(realMs, epochMs, warp int64) int64 {
	return epochMs + (realMs-epochMs)*warp
}
