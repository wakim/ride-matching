// Command simulator is the GPS simulator: it moves cars and passengers
// through the streets of Rio and sends one batch of positions per tick to
// Location Ingest (task B11; ride following is B12).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"ridematching/internal/platform/config"
	"ridematching/internal/platform/httpx"
	"ridematching/internal/platform/kafkax"
	"ridematching/internal/platform/logx"
	"ridematching/internal/platform/otelx"
	"ridematching/internal/platform/valkeyx"
	"ridematching/internal/simulator"
)

func main() {
	if err := run(); err != nil {
		slog.Error("simulator: fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := httpx.SignalContext(context.Background())
	defer stop()

	common, err := config.Load("simulator")
	if err != nil {
		return err
	}
	reader := config.NewReader()
	cfg, err := simulator.LoadConfig(common, reader)
	if err != nil {
		return err
	}
	registryURL := reader.String("SCHEMA_REGISTRY_URL", kafkax.DefaultSchemaRegistryURL)

	log := logx.New("simulator", common.LogLevel, os.Stdout)
	otelShutdown, err := otelx.Setup(ctx, otelx.Options{
		ServiceName: "simulator",
		Endpoint:    common.OTLPEndpoint,
		PodName:     common.PodName,
	})
	if err != nil {
		return err
	}
	defer func() {
		if err := otelShutdown(context.Background()); err != nil {
			log.Warn("otel shutdown", "err", err)
		}
	}()

	vk, err := valkeyx.NewClient(common.ValkeyAddr)
	if err != nil {
		return err
	}
	defer vk.Close()

	var osrmReady atomic.Bool
	var spawned atomic.Bool
	admin := httpx.NewAdmin("simulator", common.AdminAddr,
		httpx.Check{Name: "osrm", Fn: func(context.Context) error {
			if !osrmReady.Load() {
				return errors.New("osrm has not answered yet")
			}
			return nil
		}},
		httpx.Check{Name: "valkey", Fn: func(ctx context.Context) error {
			return valkeyx.Ping(ctx, vk)
		}},
		httpx.Check{Name: "spawn", Fn: func(context.Context) error {
			if !spawned.Load() {
				return errors.New("initial spawn has not finished")
			}
			return nil
		}},
	)
	if common.DevMode {
		admin.EnableProfiling()
	}

	schemaMetrics := kafkax.NewSchemaMetrics(admin.Registerer)
	registry, err := kafkax.NewRegistry(ctx, registryURL, schemaMetrics, log)
	if err != nil {
		return err
	}

	metrics := simulator.NewMetrics(admin.Registerer)
	store := simulator.NewConfigStore(vk)
	clock := simulator.RealClock{}
	router := simulator.NewOSRMClient(cfg.OSRMURL, metrics, log)
	planner := simulator.NewPlanner(router, 2*cfg.Drivers, 8)
	ingest := simulator.NewIngestClient(cfg.IngestURL, 5000, metrics, registry, log)
	deps := simulator.Deps{
		Router:  router,
		Planner: planner,
		Ingest:  ingest,
		Metrics: metrics,
		Log:     log,
		Clock:   clock,
	}

	var tracker = simulator.NewRideFollowerFromConfig(ctx, cfg, vk, clock, registry, log) // B12:tracker

	engine := simulator.NewEngine(cfg, deps, tracker)
	if err := engine.Start(ctx); err != nil {
		return fmt.Errorf("simulator: initial spawn: %w", err)
	}
	spawned.Store(true)

	go func() {
		if err := engine.Run(ctx); err != nil {
			log.Error("engine stopped", "err", err)
		}
	}()
	go simulator.NewPoller(store, engine, cfg.Limits(), log).Run(ctx)
	go func() {
		if err := router.WaitReady(ctx, 120*time.Second, log); err != nil {
			log.Warn("osrm never answered", "err", err)
			return
		}
		osrmReady.Store(true)
	}()

	mux := http.NewServeMux()
	simulator.NewAPI(engine, store, simulator.DefaultSimConfig(cfg), cfg.Limits(), log).Register(mux)
	apiServer := &http.Server{
		Addr:    common.HTTPAddr,
		Handler: httpx.Middleware("simulator", admin.Registerer, mux),
	}

	log.Info("simulator starting",
		"pod", cfg.PodName,
		"ordinal", cfg.Ordinal,
		"replicas", cfg.Replicas,
		"owned_drivers", len(simulator.OwnedIDs(cfg.Drivers, cfg.Replicas, cfg.Ordinal)),
		"owned_passengers", len(simulator.OwnedIDs(cfg.Passengers, cfg.Replicas, cfg.Ordinal)),
		"time_warp", cfg.TimeWarp,
	)
	return httpx.Run(ctx, admin.Server(), apiServer)
}
