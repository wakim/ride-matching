// Command ingest is Location Ingest (B01): the entry point of the GPS flow.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"ridematching/internal/ingest"
	"ridematching/internal/platform/config"
	"ridematching/internal/platform/httpx"
	"ridematching/internal/platform/kafkax"
	"ridematching/internal/platform/logx"
	"ridematching/internal/platform/otelx"
)

const (
	defaultMaxBatch  = 5000 // INGEST_MAX_BATCH (config.md)
	readinessTimeout = time.Second
	shutdownBudget   = 20 * time.Second
	httpDrainBudget  = 15 * time.Second
)

func main() {
	if err := run(); err != nil {
		slog.Error("ingest: fatal", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load("ingest")
	if err != nil {
		return err
	}
	reader := config.NewReader()
	maxBatch := reader.Int("INGEST_MAX_BATCH", defaultMaxBatch)
	registryURL := reader.String("SCHEMA_REGISTRY_URL", kafkax.DefaultSchemaRegistryURL)
	limits, err := httpx.LoadLimitConfig(reader, []byte(cfg.DevJWTSecret))
	if err != nil {
		return err
	}
	if err := reader.Err(); err != nil {
		return err
	}
	if maxBatch <= 0 {
		return fmt.Errorf("ingest: INGEST_MAX_BATCH must be > 0, got %d", maxBatch)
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

	cl, err := kafkax.NewClient(cfg.KafkaBrokers)
	if err != nil {
		return err
	}

	// ready flips to false on shutdown so /readyz starts failing before the
	// public server drains the in-flight batches.
	var ready atomic.Bool
	ready.Store(true)

	admin := httpx.NewAdmin(cfg.ServiceName, cfg.AdminAddr, httpx.Check{
		Name: "kafka",
		Fn: func(ctx context.Context) error {
			if !ready.Load() {
				return errors.New("ingest: shutting down")
			}
			ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
			defer cancel()
			return kafkax.Ping(ctx, cl)
		},
	})
	if cfg.DevMode {
		admin.EnableProfiling()
	}

	schemaMetrics := kafkax.NewSchemaMetrics(admin.Registerer)
	registry, err := kafkax.NewRegistry(ctx, registryURL, schemaMetrics, logger)
	if err != nil {
		return err
	}

	metrics := ingest.NewMetrics(admin.Registerer)
	mux := http.NewServeMux()
	producer := kafkax.NewValidatingBatchProducer(ingest.NewKafkaProducer(cl), registry, logger)
	mux.Handle("/v1/locations", httpx.Limit(limits, admin.Registerer,
		ingest.NewHandler(producer, maxBatch, metrics, logger)))

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           httpx.Middleware(cfg.ServiceName, admin.Registerer, mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second, // > produceTimeout
	}

	serveErr := make(chan error, 2)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- fmt.Errorf("ingest: http server: %w", err)
		}
	}()
	go func() {
		if err := admin.Server().ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- fmt.Errorf("ingest: admin server: %w", err)
		}
	}()

	logger.Info("ingest starting",
		"http_addr", cfg.HTTPAddr,
		"admin_addr", cfg.AdminAddr,
		"kafka_brokers", strings.Join(cfg.KafkaBrokers, ","),
		"max_batch", maxBatch,
	)

	sigCtx, stop := httpx.SignalContext(context.Background())
	defer stop()

	var runErr error
	select {
	case runErr = <-serveErr:
	case <-sigCtx.Done():
	}

	logger.Info("ingest shutting down")
	ready.Store(false)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownBudget)
	defer cancel()

	httpCtx, cancelHTTP := context.WithTimeout(shutdownCtx, httpDrainBudget)
	httpErr := srv.Shutdown(httpCtx)
	cancelHTTP()

	flushCtx, cancelFlush := context.WithTimeout(shutdownCtx, 5*time.Second)
	flushErr := cl.Flush(flushCtx)
	cancelFlush()
	cl.Close()

	adminErr := admin.Server().Shutdown(shutdownCtx)

	logger.Info("ingest stopped")

	return errors.Join(runErr,
		wrapErr("http shutdown", httpErr),
		wrapErr("kafka flush", flushErr),
		wrapErr("admin shutdown", adminErr),
	)
}

func wrapErr(what string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("ingest: %s: %w", what, err)
}
