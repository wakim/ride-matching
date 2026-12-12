package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/valkey-io/valkey-go"
	"go.temporal.io/sdk/client"

	"ridematching/internal/contracts/api"
	"ridematching/internal/platform/httpx"
	platformpgx "ridematching/internal/platform/pgx"
	"ridematching/internal/platform/temporalx"
	"ridematching/internal/platform/valkeyx"
)

const (
	readinessTimeout = time.Second
	maxPauseBody     = 1 << 10
	pauseMinSeconds  = 1
)

// check is one readiness dependency probe.
type check struct {
	Name string
	Fn   func(ctx context.Context) error
}

// readiness holds the dependencies once they are connected. The admin server
// starts before them, so every probe tolerates a nil dependency and reports
// not ready until the worker has actually started.
type readiness struct {
	mu      sync.RWMutex
	pool    *pgxpool.Pool
	vk      valkey.Client
	tc      client.Client
	started bool
}

func (r *readiness) setDeps(pool *pgxpool.Pool, vk valkey.Client, tc client.Client) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pool, r.vk, r.tc = pool, vk, tc
}

func (r *readiness) setStarted(v bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.started = v
}

// checks returns a fresh snapshot so each /readyz call sees the current state.
func (r *readiness) checks() []check {
	r.mu.RLock()
	pool, vk, tc, started := r.pool, r.vk, r.tc, r.started
	r.mu.RUnlock()

	return []check{
		{Name: "postgres", Fn: func(ctx context.Context) error {
			if pool == nil {
				return errors.New("postgres not connected")
			}
			ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
			defer cancel()
			return platformpgx.Ping(ctx, pool)
		}},
		{Name: "valkey", Fn: func(ctx context.Context) error {
			if vk == nil {
				return errors.New("valkey not connected")
			}
			ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
			defer cancel()
			return valkeyx.Ping(ctx, vk)
		}},
		{Name: "temporal", Fn: func(ctx context.Context) error {
			if tc == nil {
				return errors.New("temporal not connected")
			}
			ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
			defer cancel()
			return temporalx.Ping(ctx, tc)
		}},
		{Name: "worker", Fn: func(context.Context) error {
			if !started {
				return errors.New("worker not started")
			}
			return nil
		}},
	}
}

// readyHandler runs all checks in parallel with a short per-check timeout.
func readyHandler(list func() []check, timeout time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		cs := list()
		type result struct {
			name string
			err  error
		}
		results := make([]result, len(cs))
		var wg sync.WaitGroup
		for i, c := range cs {
			wg.Add(1)
			go func(i int, c check) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(req.Context(), timeout)
				defer cancel()
				if c.Fn == nil {
					results[i] = result{name: c.Name, err: fmt.Errorf("check %s has no function", c.Name)}
					return
				}
				results[i] = result{name: c.Name, err: c.Fn(ctx)}
			}(i, c)
		}
		wg.Wait()

		messages := make([]string, 0, len(results))
		for _, res := range results {
			if res.err != nil {
				messages = append(messages, res.name+": "+res.err.Error())
			}
		}
		if len(messages) != 0 {
			httpx.WriteError(w, http.StatusServiceUnavailable, "not_ready", strings.Join(messages, "; "))
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

// workerMetrics are the two metrics owned by the binary. They are registered
// on the admin's registerer, which already adds the service label.
type workerMetrics struct {
	ready      prometheus.Gauge
	debugPause prometheus.Counter
}

func newWorkerMetrics(reg prometheus.Registerer) *workerMetrics {
	m := &workerMetrics{
		ready: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "rm_worker_ready", Help: "Worker registered and polling the ride task queue (0/1).",
		}),
		debugPause: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_worker_debug_pause_total", Help: "Accepted POST /debug/pause calls.",
		}),
	}
	reg.MustRegister(m.ready, m.debugPause)
	return m
}

// pauseGate is the part of activities.Gate used by the admin endpoint.
type pauseGate interface {
	Pause(ctx context.Context, d time.Duration) (time.Time, error)
}

// debugPauseHandler validates the 1..60 s body and writes the global deadline
// to Valkey through the gate from B05. The route is only installed in dev mode.
func debugPauseHandler(gate pauseGate, log *slog.Logger, m *workerMetrics) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req api.PauseRequest
		dec := json.NewDecoder(io.LimitReader(r.Body, maxPauseBody))
		if err := dec.Decode(&req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "invalid_body", "invalid JSON body")
			return
		}
		if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			httpx.WriteError(w, http.StatusBadRequest, "invalid_body", "unexpected data after JSON body")
			return
		}
		if req.Seconds < pauseMinSeconds || req.Seconds > api.PauseMaxSeconds {
			httpx.WriteError(w, http.StatusBadRequest, "invalid_body",
				fmt.Sprintf("seconds must be between %d and %d", pauseMinSeconds, api.PauseMaxSeconds))
			return
		}

		until, err := gate.Pause(r.Context(), time.Duration(req.Seconds)*time.Second)
		if err != nil {
			httpx.WriteError(w, http.StatusServiceUnavailable, "dependency_unavailable", "valkey unavailable")
			return
		}
		log.Warn("debug pause", "seconds", req.Seconds,
			"until", until.UTC().Format(time.RFC3339), "until_ms", until.UnixMilli())
		m.debugPause.Inc()
		w.WriteHeader(http.StatusNoContent)
	}
}
