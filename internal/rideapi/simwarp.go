package rideapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/valkey-io/valkey-go"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/ride"
	"ridematching/internal/platform/faults"
	"ridematching/internal/platform/valkeyx"
)

const (
	// warpWarnInterval samples sim:config read failures in the log.
	warpWarnInterval = 30 * time.Second
	// minWarp and maxWarp are the SimConfig.time_warp range (C34).
	minWarp = 1
	maxWarp = 60
)

// SimWarp resolves the simulation time warp used to scale the timers of new
// rides (C34).
type SimWarp interface {
	// Warp returns the current warp. Implementations never return < 1.
	Warp(ctx context.Context) int
}

// SimWarpReader reads sim:config.time_warp from Valkey. On a missing key, an
// invalid value or a Valkey error it returns the last value it read (or the
// boot TIME_WARP when it never read one) and logs at most one warning per
// warpWarnInterval.
type SimWarpReader struct {
	client valkey.Client
	faults *faults.Registry
	boot   int
	log    *slog.Logger
	now    func() time.Time

	mu       sync.Mutex
	last     int
	lastWarn time.Time
}

// NewSimWarp returns the sim:config reader. boot is the TIME_WARP the process
// started with.
func NewSimWarp(c valkey.Client, boot int, log *slog.Logger, f *faults.Registry) *SimWarpReader {
	if boot < minWarp {
		boot = minWarp
	}
	if log == nil {
		log = slog.Default()
	}
	return &SimWarpReader{client: c, faults: f, boot: boot, log: log, now: time.Now}
}

// Warp implements SimWarp.
func (r *SimWarpReader) Warp(ctx context.Context) int {
	if r.client == nil {
		return r.boot
	}
	if err := r.faults.Wait(ctx, faults.ValkeyLatency); err != nil {
		return r.fallback()
	}
	raw, err := r.client.Do(ctx, r.client.B().Get().Key(valkeyx.KeySimConfig).Build()).ToString()
	if errors.Is(err, valkey.Nil) {
		r.warn("sim:config not found, using boot TIME_WARP", "boot_time_warp", r.boot)
		return r.fallback()
	}
	if err != nil {
		r.warn("cannot read sim:config, keeping last TIME_WARP", "error", err)
		return r.fallback()
	}
	var cfg api.SimConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		r.warn("invalid sim:config, keeping last TIME_WARP", "error", err)
		return r.fallback()
	}
	if cfg.TimeWarp < minWarp || cfg.TimeWarp > maxWarp {
		r.warn("sim:config.time_warp out of range, keeping last TIME_WARP",
			"time_warp", cfg.TimeWarp)
		return r.fallback()
	}
	r.mu.Lock()
	r.last = cfg.TimeWarp
	r.mu.Unlock()
	return cfg.TimeWarp
}

func (r *SimWarpReader) fallback() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last >= minWarp {
		return r.last
	}
	return r.boot
}

// warn logs msg unless a warning was already logged less than
// warpWarnInterval ago.
func (r *SimWarpReader) warn(msg string, args ...any) {
	r.mu.Lock()
	now := r.now()
	if !r.lastWarn.IsZero() && now.Sub(r.lastWarn) < warpWarnInterval {
		r.mu.Unlock()
		return
	}
	r.lastWarn = now
	r.mu.Unlock()
	r.log.Warn(msg, args...)
}

// staticWarp is the SimWarp used when no sim:config reader is wired.
type staticWarp struct{ warp int }

func (s staticWarp) Warp(context.Context) int {
	if s.warp < minWarp {
		return minWarp
	}
	return s.warp
}

// timingForWarp rescales the boot Timing (already divided by bootWarp) to the
// warp in effect now. Only the durations change: MaxRounds, SearchRadiiM and
// ArrivalTolM are warp independent.
func timingForWarp(boot ride.Timing, bootWarp, curWarp int) ride.Timing {
	if bootWarp < minWarp {
		bootWarp = minWarp
	}
	if curWarp < minWarp {
		curWarp = minWarp
	}
	if curWarp == bootWarp {
		return boot
	}
	out := boot
	out.OfferTimeout = rescaleDuration(boot.OfferTimeout, bootWarp, curWarp)
	out.ArrivalWait = rescaleDuration(boot.ArrivalWait, bootWarp, curWarp)
	out.RoundBackoff = rescaleDuration(boot.RoundBackoff, bootWarp, curWarp)
	return out
}

// rescaleDuration undoes the boot division by from and applies to instead.
func rescaleDuration(d time.Duration, from, to int) time.Duration {
	return d * time.Duration(from) / time.Duration(to)
}
