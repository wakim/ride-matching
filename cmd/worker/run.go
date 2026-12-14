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

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valkey-io/valkey-go"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/interceptor"
	temporalworker "go.temporal.io/sdk/worker"

	"ridematching/internal/contracts/ride"
	"ridematching/internal/platform/httpx"
	"ridematching/internal/platform/logx"
	"ridematching/internal/platform/otelx"
	platformpgx "ridematching/internal/platform/pgx"
	"ridematching/internal/platform/temporalx"
	"ridematching/internal/platform/valkeyx"
	"ridematching/internal/ride/activities"
)

const (
	depRetryInitial = time.Second
	depRetryMax     = 30 * time.Second
	depDialTimeout  = 5 * time.Second
	shutdownTimeout = 20 * time.Second
)

// backoff implements the 1 s, 2 s, 4 s ... 30 s startup retry.
type backoff struct {
	next time.Duration
}

func (b *backoff) delay() time.Duration {
	if b.next == 0 {
		return depRetryInitial
	}
	return b.next
}

func (b *backoff) wait(ctx context.Context) error {
	d := b.delay()
	b.next = min(d*2, depRetryMax)
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// gateHolder lets the admin route be installed before the gate exists.
type gateHolder struct {
	gate atomic.Pointer[activities.Gate]
}

func (h *gateHolder) set(g *activities.Gate) { h.gate.Store(g) }

func (h *gateHolder) Pause(ctx context.Context, d time.Duration) (time.Time, error) {
	g := h.gate.Load()
	if g == nil {
		return time.Time{}, errors.New("worker: pause gate not ready")
	}
	return g.Pause(ctx, d)
}

func workerOptions() (temporalworker.Options, error) {
	tracing, err := temporalx.TracingWorkerInterceptor()
	if err != nil {
		return temporalworker.Options{}, fmt.Errorf("worker: temporal tracing: %w", err)
	}
	// A paused ReserveDriver holds a slot for up to 60 s, so the activity
	// pool has headroom. WorkerStopTimeout fits inside the 20 s shutdown.
	return temporalworker.Options{
		MaxConcurrentActivityExecutionSize:     200,
		MaxConcurrentWorkflowTaskExecutionSize: 100,
		MaxConcurrentActivityTaskPollers:       4,
		MaxConcurrentWorkflowTaskPollers:       4,
		WorkerStopTimeout:                      15 * time.Second,
		Interceptors:                           []interceptor.WorkerInterceptor{tracing},
	}, nil
}

// connectDeps waits for Postgres, Valkey and Temporal. pgx and temporalx
// already retry their own dials; Valkey's client connects lazily, so its
// readiness probe is retried here with the startup backoff.
func connectDeps(ctx context.Context, cfg Config, log *slog.Logger) (*pgxpool.Pool, valkey.Client, client.Client, error) {
	pool, err := platformpgx.NewPool(ctx, cfg.Common.PGDSN)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("worker: postgres: %w", err)
	}

	vk, err := valkeyx.NewClient(cfg.Common.ValkeyAddr)
	if err != nil {
		pool.Close()
		return nil, nil, nil, fmt.Errorf("worker: valkey: %w", err)
	}
	if err := retryValkey(ctx, vk, log); err != nil {
		vk.Close()
		pool.Close()
		return nil, nil, nil, err
	}

	tc, err := temporalx.Dial(ctx, cfg.Common, log)
	if err != nil {
		vk.Close()
		pool.Close()
		return nil, nil, nil, fmt.Errorf("worker: temporal: %w", err)
	}
	return pool, vk, tc, nil
}

func retryValkey(ctx context.Context, vk valkey.Client, log *slog.Logger) error {
	b := &backoff{}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		pingCtx, cancel := context.WithTimeout(ctx, depDialTimeout)
		err := valkeyx.Ping(pingCtx, vk)
		cancel()
		if err == nil {
			return nil
		}
		log.Error("dependency unavailable", "dependency", "valkey",
			"error", err, "retry_in", b.delay().String())
		if err := b.wait(ctx); err != nil {
			return err
		}
	}
}

// startWorker retries registration/Start while the process is alive. The
// client interceptor set in temporalx.Dial propagates trace headers; the
// worker interceptor installed in workerOptions decodes them and starts the
// workflow and activity spans.
func startWorker(ctx context.Context, tc client.Client, acts *activities.Activities,
	opts temporalworker.Options, log *slog.Logger) (temporalworker.Worker, error) {
	b := &backoff{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		w := temporalworker.New(tc, ride.TaskQueue, opts)
		register(w, acts)
		if err := w.Start(); err != nil {
			w.Stop()
			log.Error("dependency unavailable", "dependency", "worker start",
				"error", err, "retry_in", b.delay().String())
			if err := b.wait(ctx); err != nil {
				return nil, err
			}
			continue
		}
		return w, nil
	}
}

func run(ctx context.Context, cfg Config) error {
	log := logx.New(cfg.Common.ServiceName, cfg.Common.LogLevel, os.Stdout)
	slog.SetDefault(log)

	shutdownOTel, err := otelx.Setup(ctx, otelx.Options{
		ServiceName: cfg.Common.ServiceName,
		Endpoint:    cfg.Common.OTLPEndpoint,
		PodName:     cfg.Common.PodName,
	})
	if err != nil {
		return fmt.Errorf("worker: otel: %w", err)
	}

	ready := &readiness{}
	admin := httpx.NewAdmin(cfg.Common.ServiceName, cfg.Common.AdminAddr)
	if cfg.Common.DevMode {
		admin.EnableProfiling()
	}
	admin.SetReadyHandler(readyHandler(ready.checks, readinessTimeout))
	admin.Server().ReadHeaderTimeout = 5 * time.Second
	metrics := newWorkerMetrics(admin.Registerer)
	// admin.Registerer already carries the service label: do not wrap twice.
	activityMetrics := activities.NewMetrics(admin.Registerer)

	gates := &gateHolder{}
	if cfg.Common.DevMode {
		admin.Mux.HandleFunc("POST /debug/pause", debugPauseHandler(gates, log, metrics))
	}

	adminErr := make(chan error, 1)
	go func() {
		err := admin.Server().ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			err = fmt.Errorf("worker: admin server: %w", err)
		}
		adminErr <- err
	}()

	var (
		pool *pgxpool.Pool
		vk   valkey.Client
		tc   client.Client
		w    temporalworker.Worker
	)

	pool, vk, tc, err = connectDeps(ctx, cfg, log)
	if err != nil {
		log.Warn("worker startup interrupted", "error", err)
	} else {
		ready.setDeps(pool, vk, tc)
		gate := activities.NewGate(activities.NewValkeyPauseStore(vk), activities.RealClock{}, activityMetrics)
		gates.set(gate)
		acts := activities.New(pool, vk, activities.RealClock{}, gate, activities.Config{
			LockTTL:      cfg.LockTTL,
			DriverStale:  cfg.DriverStale,
			WriteTimeout: writeTimeout,
		}, log, activityMetrics)

		var opts temporalworker.Options
		opts, err = workerOptions()
		if err != nil {
			log.Warn("worker startup interrupted", "error", err)
		} else {
			w, err = startWorker(ctx, tc, acts, opts, log)
			if err != nil {
				log.Warn("worker startup interrupted", "error", err)
			} else {
				ready.setStarted(true)
				metrics.ready.Set(1)
				log.Info("worker started", "task_queue", ride.TaskQueue, "options", opts)
			}
		}
	}

	select {
	case <-ctx.Done():
	case err := <-adminErr:
		if err != nil {
			log.Error("admin server stopped", "error", err)
		}
	}

	shutdownErr := shutdown(shutdownInput{
		ready:        ready,
		gate:         gates,
		worker:       w,
		temporal:     tc,
		valkey:       vk,
		pool:         pool,
		admin:        admin.Server(),
		metrics:      metrics,
		otelShutdown: shutdownOTel,
		log:          log,
	})
	if shutdownErr != nil {
		return shutdownErr
	}
	return nil
}

type shutdownInput struct {
	ready        *readiness
	gate         *gateHolder
	worker       temporalworker.Worker
	temporal     client.Client
	valkey       valkey.Client
	pool         *pgxpool.Pool
	admin        *http.Server
	metrics      *workerMetrics
	otelShutdown func(context.Context) error
	log          *slog.Logger
}

// shutdown marks the worker not ready, releases pauses in this pod, stops the
// pollers and closes resources, all inside a single 20 s deadline.
func shutdown(in shutdownInput) error {
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	in.ready.setStarted(false)
	in.metrics.ready.Set(0)
	if g := in.gate.gate.Load(); g != nil {
		g.Close()
	}
	if in.worker != nil {
		in.worker.Stop()
	}
	if in.temporal != nil {
		in.temporal.Close()
	}
	if in.valkey != nil {
		in.valkey.Close()
	}
	if in.pool != nil {
		in.pool.Close()
	}
	if in.admin != nil {
		if err := in.admin.Shutdown(ctx); err != nil {
			in.log.Error("admin shutdown", "error", err)
		}
	}
	if in.otelShutdown != nil {
		if err := in.otelShutdown(ctx); err != nil {
			in.log.Error("otel shutdown", "error", err)
		}
	}

	elapsed := time.Since(start)
	if ctx.Err() != nil {
		in.log.Error("shutdown timed out", "deadline", shutdownTimeout.String(), "duration", elapsed.String())
		return fmt.Errorf("worker: shutdown exceeded %s", shutdownTimeout)
	}
	in.log.Info("shutdown", "duration", elapsed.String(), "duration_ms", elapsed.Milliseconds())
	return nil
}
