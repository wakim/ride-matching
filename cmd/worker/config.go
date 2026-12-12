package main

import (
	"fmt"
	"time"

	"ridematching/internal/platform/config"
)

const (
	defaultLockTTL     = 30 * time.Second // LOCK_TTL_MS (config.md)
	defaultDriverStale = 30 * time.Second // DRIVER_STALE_S (config.md)

	// writeTimeout bounds the ReserveDriver write after a debug pause. The
	// workflow reserves 60 s / 90 s for the whole activity (temporal.md).
	writeTimeout = 5 * time.Second
)

// Config holds the common variables plus the two worker-specific ones.
type Config struct {
	Common      config.Common
	LockTTL     time.Duration
	DriverStale time.Duration
}

// loadConfig reads the worker configuration. Invalid values are the only
// reason for the binary to exit before dependencies are available.
func loadConfig() (Config, error) {
	common, err := config.Load("worker")
	if err != nil {
		return Config{}, err
	}

	r := config.NewReader()
	cfg := Config{
		Common:      common,
		LockTTL:     r.DurationMS("LOCK_TTL_MS", defaultLockTTL),
		DriverStale: r.DurationS("DRIVER_STALE_S", defaultDriverStale),
	}
	if err := r.Err(); err != nil {
		return Config{}, err
	}
	if cfg.LockTTL <= 0 {
		return Config{}, fmt.Errorf("worker: LOCK_TTL_MS: must be > 0, got %d", cfg.LockTTL.Milliseconds())
	}
	if cfg.DriverStale <= 0 {
		return Config{}, fmt.Errorf("worker: DRIVER_STALE_S: must be > 0, got %d", int(cfg.DriverStale.Seconds()))
	}
	return cfg, nil
}
