// Command processor is the Location Processor: it consumes the locations
// topic and maintains the GEO indexes and last_seen in Valkey.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/twmb/franz-go/pkg/kgo"

	"ridematching/internal/contracts/events"
	"ridematching/internal/location"
	"ridematching/internal/platform/config"
	"ridematching/internal/platform/httpx"
	"ridematching/internal/platform/kafkax"
	"ridematching/internal/platform/logx"
	"ridematching/internal/platform/otelx"
	"ridematching/internal/platform/valkeyx"
)

func main() {
	if err := run(); err != nil {
		slog.Error("processor: fatal", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load("processor")
	if err != nil {
		return err
	}
	reader := config.NewReader()
	registryURL := reader.String("SCHEMA_REGISTRY_URL", kafkax.DefaultSchemaRegistryURL)
	if err := reader.Err(); err != nil {
		return err
	}

	log := logx.New(cfg.ServiceName, cfg.LogLevel, os.Stdout)

	otelShutdown, err := otelx.Setup(context.Background(), otelx.Options{
		ServiceName: cfg.ServiceName,
		Endpoint:    cfg.OTLPEndpoint,
		PodName:     cfg.PodName,
	})
	if err != nil {
		return err
	}
	defer func() { _ = otelShutdown(context.Background()) }()

	sigCtx, stopSignals := httpx.SignalContext(context.Background())
	defer stopSignals()

	vk, err := valkeyx.NewClient(cfg.ValkeyAddr)
	if err != nil {
		return err
	}
	defer vk.Close()

	admin := httpx.NewAdmin(cfg.ServiceName, cfg.AdminAddr, httpx.Check{
		Name: "valkey",
		Fn:   func(ctx context.Context) error { return valkeyx.Ping(ctx, vk) },
	})
	if cfg.DevMode {
		admin.EnableProfiling()
	}

	tripDeps := location.TripDeps{
		Common:     cfg,
		Valkey:     vk,
		Admin:      admin,
		Registerer: admin.Registerer,
		Log:        log,
	}
	tripHandler, err := location.NewTripHandlerFromDeps(tripDeps) // B03:TRIP_HANDLER
	if err != nil {
		return fmt.Errorf("processor: trip handler: %w", err)
	}

	schemaMetrics := kafkax.NewSchemaMetrics(admin.Registerer)
	registry, err := kafkax.NewRegistry(sigCtx, registryURL, schemaMetrics, log)
	if err != nil {
		return err
	}

	metrics := location.NewMetrics(admin.Registerer)
	p, err := location.New(location.Options{
		Brokers:     cfg.KafkaBrokers,
		Group:       events.GroupProcessor,
		Topic:       events.TopicLocations,
		ResetOffset: kgo.NewOffset().AtEnd(),
		Trip:        tripHandler,
		Schema:      registry,
	}, vk, metrics, log)
	if err != nil {
		return err
	}
	admin.AddCheck(httpx.Check{
		Name: "processor",
		Fn: func(context.Context) error {
			if !p.Ready() {
				return errors.New("processor is retrying")
			}
			return nil
		},
	})

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	go func() {
		<-sigCtx.Done()
		cancelRun()
	}()

	runErr := make(chan error, 1)
	go func() { runErr <- p.Run(runCtx) }()

	// The admin server blocks until SIGTERM (or a server error) and then
	// shuts down gracefully; the processor drains the current batch in
	// parallel, bounded by its own shutdown deadline.
	adminErr := httpx.Run(sigCtx, admin.Server())
	cancelRun()
	if err := <-runErr; err != nil {
		log.Error("processor stopped with error", "error", err)
	}
	return adminErr
}
