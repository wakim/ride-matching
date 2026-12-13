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

// SegmentClock maps real Unix milliseconds to the simulated clock
// (config.md, CHANGES.md C23/C34). It is piecewise linear: within a segment
// the warp is constant and
//
//	sim_ts_ms = baseSimMs + (now_ms - baseRealMs) * warp
//
// SetWarp re-anchors the clock at its current value before changing the
// slope, so sim_ts_ms is monotonic across a TIME_WARP change.
type SegmentClock struct {
	baseSimMs  int64
	baseRealMs int64
	warp       int64
}

// NewSegmentClock starts a clock anchored at epochMs on both timelines,
// advancing at warp (TIME_WARP, validated at boot).
func NewSegmentClock(epochMs int64, warp int) *SegmentClock {
	return &SegmentClock{baseSimMs: epochMs, baseRealMs: epochMs, warp: int64(warp)}
}

// Warp returns the warp of the current segment.
func (c *SegmentClock) Warp() int { return int(c.warp) }

// Now maps realMs to simulated milliseconds.
func (c *SegmentClock) Now(realMs int64) int64 {
	return c.baseSimMs + (realMs-c.baseRealMs)*c.warp
}

// SetWarp changes the warp at realMs. When it differs from the current one,
// the clock is first anchored at Now(realMs) with the old warp and only then
// does the new warp start: sim_ts_ms never goes backwards and never jumps.
func (c *SegmentClock) SetWarp(realMs int64, warp int) {
	if warp == int(c.warp) {
		return
	}
	c.baseSimMs = c.Now(realMs)
	c.baseRealMs = realMs
	c.warp = int64(warp)
}
