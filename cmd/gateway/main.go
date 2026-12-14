// Command gateway runs the Realtime Gateway WebSocket server.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/twmb/franz-go/pkg/kgo"

	"ridematching/internal/contracts/events"
	"ridematching/internal/gateway"
	"ridematching/internal/platform/config"
	"ridematching/internal/platform/httpx"
	"ridematching/internal/platform/kafkax"
	"ridematching/internal/platform/logx"
	"ridematching/internal/platform/otelx"
)

// dedupSize bounds the LRU of event ids and the LRU of versions per ride.
const dedupSize = 10000

func main() {
	if err := run(); err != nil {
		slog.Error("gateway failed", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load("gateway")
	if err != nil {
		return err
	}

	r := config.NewReader()
	pushEvery := r.DurationMS("GATEWAY_PUSH_MS", time.Second)
	staleAfter := r.DurationS("GATEWAY_STALE_S", 30*time.Second)
	originsDefault := ""
	if cfg.DevMode {
		originsDefault = "*"
	}
	allowedOrigins := r.String("GATEWAY_ALLOWED_ORIGINS", originsDefault)
	registryURL := r.String("SCHEMA_REGISTRY_URL", kafkax.DefaultSchemaRegistryURL)
	limits, err := httpx.LoadLimitConfig(r, []byte(cfg.DevJWTSecret))
	if err != nil {
		return err
	}
	if err := r.Err(); err != nil {
		return err
	}
	if pushEvery <= 0 {
		return fmt.Errorf("gateway: GATEWAY_PUSH_MS must be > 0")
	}
	if staleAfter <= 0 {
		return fmt.Errorf("gateway: GATEWAY_STALE_S must be > 0")
	}

	logger := logx.New(cfg.ServiceName, cfg.LogLevel, os.Stdout)
	ctx, stop := httpx.SignalContext(context.Background())
	defer stop()

	otelShutdown, err := otelx.Setup(ctx, otelx.Options{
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
		if err := otelShutdown(shutdownCtx); err != nil {
			logger.Warn("otel shutdown", "error", err)
		}
	}()

	cl, err := kafkax.NewClient(cfg.KafkaBrokers,
		kgo.ConsumerGroup(events.GatewayGroup(cfg.PodName)),
		kgo.ConsumeTopics(events.TopicLocations, events.TopicRideEvents),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtEnd()), // latest (kafka.md)
	)
	if err != nil {
		return err
	}
	defer cl.Close()

	admin := httpx.NewAdmin(cfg.ServiceName, cfg.AdminAddr, httpx.Check{
		Name: "kafka",
		Fn: func(checkCtx context.Context) error {
			// Report not ready while shutting down, before the admin server stops.
			if err := ctx.Err(); err != nil {
				return err
			}
			return kafkax.Ping(checkCtx, cl)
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

	metrics := gateway.NewMetrics(admin.Registerer)
	store := gateway.NewStore(staleAfter)
	hub := gateway.NewHub(store, pushEvery, metrics, logger)
	consumer := gateway.NewConsumer(cl, store, gateway.NewDedup(dedupSize), hub, metrics, registry, logger)

	go hub.Run(ctx)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		consumer.Run(ctx)
	}()

	ws := gateway.NewServer(gateway.ServerConfig{
		Hub:            hub,
		PodName:        cfg.PodName,
		AllowedOrigins: allowedOrigins,
		Log:            logger,
	})
	mux := http.NewServeMux()
	mux.Handle("GET /ws", httpx.Limit(limits, admin.Registerer, http.HandlerFunc(ws.ServeWS)))
	httpSrv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           httpx.Middleware(cfg.ServiceName, admin.Registerer, mux),
		ReadHeaderTimeout: 5 * time.Second,
	}

	// http.Server.Shutdown does not close hijacked WebSockets: close them
	// explicitly when the process is asked to stop.
	go func() {
		<-ctx.Done()
		hub.CloseAll(websocket.StatusGoingAway, "shutdown")
	}()

	runErr := httpx.Run(ctx, httpSrv, admin.Server())
	// Cancel the context even when Run returned on its own (server error), so
	// the consumer and the hub stop before waiting for them.
	stop()
	hub.CloseAll(websocket.StatusGoingAway, "shutdown")
	wg.Wait()

	flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := cl.Flush(flushCtx); err != nil {
		logger.Warn("kafka flush", "error", err)
	}
	cancel()
	return runErr
}
