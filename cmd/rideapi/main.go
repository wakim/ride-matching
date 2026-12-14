// Command rideapi is the Ride API (B08): the command and snapshot HTTP port.
package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/google/uuid"

	"ridematching/internal/platform/config"
	"ridematching/internal/platform/faults"
	"ridematching/internal/platform/httpx"
	"ridematching/internal/platform/logx"
	"ridematching/internal/platform/otelx"
	platformpgx "ridematching/internal/platform/pgx"
	"ridematching/internal/platform/temporalx"
	"ridematching/internal/platform/valkeyx"
	"ridematching/internal/rideapi"
)

const (
	defaultRideIDNamespace = "6f1c1f7e-3f1e-4f3a-9f5e-2b7f0c1d2e3a"
	startupTimeout         = 60 * time.Second
	// WriteTimeout must exceed the 30 s Update timeout plus a small margin.
	writeTimeout = 35 * time.Second
)

func main() {
	if err := run(); err != nil {
		slog.Error("rideapi: fatal", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load("rideapi")
	if err != nil {
		return err
	}

	timing, err := rideapi.LoadTiming(os.LookupEnv, cfg.TimeWarp)
	if err != nil {
		return err
	}
	reader := config.NewReader()
	ns, err := uuid.Parse(reader.String("RIDE_ID_NAMESPACE", defaultRideIDNamespace))
	if err != nil {
		return fmt.Errorf("rideapi: RIDE_ID_NAMESPACE: %w", err)
	}

	secret := []byte(cfg.DevJWTSecret)
	if len(secret) == 0 {
		// Outside dev mode no token endpoint exists; a random secret makes
		// forged tokens impossible instead of accepting an empty HMAC key.
		secret = make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return fmt.Errorf("rideapi: random dev secret: %w", err)
		}
	}

	limits, err := httpx.LoadLimitConfig(reader, secret)
	if err != nil {
		return err
	}
	if err := reader.Err(); err != nil {
		return err
	}

	logger := logx.New(cfg.ServiceName, cfg.LogLevel, os.Stdout)
	slog.SetDefault(logger)

	ctx := context.Background()
	shutdownOTel, err := otelx.Setup(ctx, otelx.Options{
		ServiceName: cfg.ServiceName,
		Endpoint:    cfg.OTLPEndpoint,
		PodName:     cfg.PodName,
	})
	if err != nil {
		return err
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownOTel(shutdownCtx); err != nil {
			logger.Warn("otel shutdown", "error", err)
		}
	}()

	depCtx, cancelDeps := context.WithTimeout(ctx, startupTimeout)
	defer cancelDeps()

	pool, err := platformpgx.NewPool(depCtx, cfg.PGDSN)
	if err != nil {
		return fmt.Errorf("rideapi: postgres: %w", err)
	}
	defer pool.Close()

	vk, err := valkeyx.NewClient(cfg.ValkeyAddr)
	if err != nil {
		return fmt.Errorf("rideapi: valkey: %w", err)
	}
	defer vk.Close()

	tc, err := temporalx.Dial(depCtx, cfg, logger)
	if err != nil {
		return fmt.Errorf("rideapi: temporal: %w", err)
	}
	defer tc.Close()

	admin := httpx.NewAdmin(cfg.ServiceName, cfg.AdminAddr,
		httpx.Check{Name: "postgres", Fn: func(ctx context.Context) error {
			return platformpgx.Ping(ctx, pool)
		}},
		httpx.Check{Name: "valkey", Fn: func(ctx context.Context) error {
			return valkeyx.Ping(ctx, vk)
		}},
		httpx.Check{Name: "temporal", Fn: func(ctx context.Context) error {
			return temporalx.Ping(ctx, tc)
		}},
	)
	if cfg.DevMode {
		admin.EnableProfiling()
	}

	faultRegistry := faults.New(admin.Registerer)
	apiServer := rideapi.New(rideapi.Deps{
		Temporal:  rideapi.NewTemporal(tc),
		Store:     rideapi.NewStore(pool, faultRegistry),
		Positions: rideapi.NewPositions(vk, faultRegistry),
		SimWarp:   rideapi.NewSimWarp(vk, cfg.TimeWarp, logger, faultRegistry),
		Faults:    faultRegistry,
		Config: rideapi.Config{
			ServiceName:     cfg.ServiceName,
			Timing:          timing,
			RideIDNamespace: ns,
			DevMode:         cfg.DevMode,
			DevSecret:       secret,
			TimeWarp:        cfg.TimeWarp,
		},
		Logger:     logger,
		Registerer: admin.Registerer,
	})
	httpServer := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           httpx.Limit(limits, admin.Registerer, apiServer.Handler()),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      writeTimeout,
	}

	sigCtx, stop := httpx.SignalContext(ctx)
	defer stop()

	logger.Info("rideapi starting",
		"http_addr", cfg.HTTPAddr,
		"admin_addr", cfg.AdminAddr,
		"dev_mode", cfg.DevMode,
		"time_warp", cfg.TimeWarp,
	)
	err = httpx.Run(sigCtx, httpServer, admin.Server())
	logger.Info("rideapi stopped")
	return err
}
