// Command relay is the Outbox Relay (B09): it publishes pending outbox rows
// to ride-events while holding the Postgres advisory lock.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"ridematching/internal/platform/config"
	"ridematching/internal/platform/httpx"
	"ridematching/internal/platform/kafkax"
	"ridematching/internal/platform/logx"
	"ridematching/internal/platform/otelx"
	platformpgx "ridematching/internal/platform/pgx"
	"ridematching/internal/relay"
)

const (
	defaultRelayBatch = 200 // RELAY_BATCH (config.md)
	defaultPollMS     = 100 // RELAY_POLL_MS (config.md)
	readinessTimeout  = time.Second
	flushTimeout      = 5 * time.Second
	otelTimeout       = 5 * time.Second
)

func main() {
	if err := run(); err != nil {
		slog.Error("relay: fatal", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load("relay")
	if err != nil {
		return err
	}
	reader := config.NewReader()
	batch := reader.Int("RELAY_BATCH", defaultRelayBatch)
	pollWait := reader.DurationMS("RELAY_POLL_MS", defaultPollMS*time.Millisecond)
	registryURL := reader.String("SCHEMA_REGISTRY_URL", kafkax.DefaultSchemaRegistryURL)
	if err := reader.Err(); err != nil {
		return err
	}
	if batch <= 0 {
		return fmt.Errorf("relay: RELAY_BATCH must be > 0, got %d", batch)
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
		shutdownCtx, cancel := context.WithTimeout(context.Background(), otelTimeout)
		defer cancel()
		if err := shutdownOTel(shutdownCtx); err != nil {
			logger.Warn("otel shutdown", "error", err)
		}
	}()

	pool, err := platformpgx.NewPool(ctx, cfg.PGDSN)
	if err != nil {
		return err
	}
	defer pool.Close()

	cl, err := kafkax.NewClient(cfg.KafkaBrokers)
	if err != nil {
		return err
	}

	admin := httpx.NewAdmin(cfg.ServiceName, cfg.AdminAddr,
		httpx.Check{
			Name: "postgres",
			Fn: func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
				defer cancel()
				return platformpgx.Ping(ctx, pool)
			},
		},
		httpx.Check{
			Name: "kafka",
			Fn: func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
				defer cancel()
				return kafkax.Ping(ctx, cl)
			},
		},
	)
	if cfg.DevMode {
		admin.EnableProfiling()
	}

	schemaMetrics := kafkax.NewSchemaMetrics(admin.Registerer)
	registry, err := kafkax.NewRegistry(ctx, registryURL, schemaMetrics, logger)
	if err != nil {
		return err
	}

	metrics := relay.NewMetrics(admin.Registerer)
	store := relay.NewStore(pool)
	r := relay.New(relay.Options{
		Store:    store,
		Producer: kafkax.NewValidatingSyncProducer(cl, registry, logger),
		Batch:    batch,
		PollWait: pollWait,
		Metrics:  metrics,
		Log:      logger,
	})
	leader := relay.NewLeader(cfg.PGDSN, relay.AdvisoryLockKey, relay.LeaderInterval, metrics, logger)

	sigCtx, stopSignals := httpx.SignalContext(context.Background())
	defer stopSignals()
	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	go func() {
		<-sigCtx.Done()
		cancelRun()
	}()

	leaderErr := make(chan error, 1)
	go func() { leaderErr <- leader.Run(runCtx, r.Lead) }()
	go r.RunStats(runCtx)

	logger.Info("relay starting",
		"admin_addr", cfg.AdminAddr,
		"kafka_brokers", strings.Join(cfg.KafkaBrokers, ","),
		"batch", batch,
		"poll_ms", pollWait.Milliseconds(),
		"lock_key", relay.AdvisoryLockKey,
	)

	// httpx.Run shuts the admin server down on SIGTERM or on a server error.
	adminErr := httpx.Run(sigCtx, admin.Server())
	cancelRun()
	lErr := <-leaderErr // leader releases the lock before resources are closed

	flushCtx, cancelFlush := context.WithTimeout(context.Background(), flushTimeout)
	flushErr := cl.Flush(flushCtx)
	cancelFlush()
	cl.Close()

	logger.Info("relay stopped")
	return errors.Join(adminErr, lErr, wrapErr("kafka flush", flushErr))
}

func wrapErr(what string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("relay: %s: %w", what, err)
}
