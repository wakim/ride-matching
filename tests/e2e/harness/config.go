//go:build e2e

// Package harness contains the clients and helpers of the end-to-end suite in
// tests/e2e (build tag e2e), which runs against the kind cluster described by
// deploy/kind. All configuration comes from E2E_* environment variables.
package harness

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"
)

// Config is the E2E configuration read from the environment (task Q01 §2).
type Config struct {
	RideAPIURL     string
	GatewayWS      string
	SimURL         string
	WorkerAdminURL string
	PGDSN          string // empty: the harness opens its own Postgres port-forward
	TimeWarp       float64
	Kubectl        string
	RedpandaPod    string
}

// LoadConfig reads the E2E_* variables with the documented defaults.
func LoadConfig() Config {
	return Config{
		RideAPIURL:     envOr("E2E_RIDEAPI_URL", "http://localhost:18082"),
		GatewayWS:      envOr("E2E_GATEWAY_WS", "ws://localhost:18083/ws"),
		SimURL:         envOr("E2E_SIM_URL", "http://localhost:18084"),
		WorkerAdminURL: envOr("E2E_WORKER_ADMIN_URL", "http://localhost:18085"),
		PGDSN:          os.Getenv("E2E_PG_DSN"),
		TimeWarp:       envFloat("E2E_TIME_WARP", 1),
		Kubectl:        envOr("E2E_KUBECTL", "kubectl"),
		RedpandaPod:    envOr("E2E_REDPANDA_POD", "redpanda-0"),
	}
}

// T scales a simulation duration: the contract time divided by TIME_WARP plus
// a fixed slack for scheduling and I/O. Infrastructure waits (pod restarts) do
// not use T.
func (c Config) T(d time.Duration) time.Duration {
	warp := c.TimeWarp
	if warp < 1 {
		warp = 1
	}
	return time.Duration(float64(d)/warp) + 15*time.Second
}

// Env is the assembled harness shared by every test.
type Env struct {
	Cfg       Config
	Kube      *Kube
	API       *RideAPI
	GW        *Gateway
	PG        *PG
	Sim       *Sim
	Worker    *Worker
	Redpanda  *Redpanda
	pgForward *PortForward
}

// NewEnv builds the harness, opening the Postgres port-forward when E2E_PG_DSN
// is empty, and connects to Postgres. The WebSocket is connected by Ready.
func NewEnv(ctx context.Context, cfg Config) (*Env, error) {
	e := &Env{Cfg: cfg, Kube: &Kube{Kubectl: cfg.Kubectl}}

	dsn := cfg.PGDSN
	if dsn == "" {
		pf, err := StartPortForward(ctx, e.Kube, InfraNamespace, "svc/postgres", 15432, 5432)
		if err != nil {
			return nil, fmt.Errorf("postgres port-forward: %w", err)
		}
		e.pgForward = pf
		dsn = "postgres://rm:rm@localhost:15432/rm?sslmode=disable"
	}
	pg, err := ConnectPG(ctx, dsn)
	if err != nil {
		e.pgForward.Stop()
		return nil, err
	}

	e.PG = pg
	e.API = NewRideAPI(cfg.RideAPIURL)
	e.Sim = NewSim(cfg.SimURL)
	e.Worker = &Worker{AdminURL: cfg.WorkerAdminURL}
	e.Redpanda = &Redpanda{Kube: e.Kube, Namespace: InfraNamespace, Pod: cfg.RedpandaPod, Container: "redpanda"}
	return e, nil
}

// Ready runs the TestMain readiness checks: dev token, simulator config, the
// gateway WebSocket (hello) and SELECT 1 in Postgres.
func (e *Env) Ready(ctx context.Context) error {
	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := e.API.Token(checkCtx, "ops", 0); err != nil {
		return fmt.Errorf("rideapi POST /v1/dev/token: %w", err)
	}
	if _, err := e.Sim.Config(checkCtx); err != nil {
		return fmt.Errorf("simulator GET /v1/sim/config: %w", err)
	}
	gw, err := ConnectGateway(ctx, e.Cfg.GatewayWS)
	if err != nil {
		return fmt.Errorf("gateway WebSocket: %w", err)
	}
	e.GW = gw
	if err := e.PG.Ping(checkCtx); err != nil {
		return fmt.Errorf("postgres SELECT 1: %w", err)
	}
	return nil
}

// Close releases the WebSocket, the Postgres pool and the port-forward.
func (e *Env) Close() {
	if e.GW != nil {
		e.GW.Close()
	}
	if e.PG != nil {
		e.PG.Close()
	}
	e.pgForward.Stop()
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envFloat(key string, def float64) float64 {
	raw := os.Getenv(key)
	if raw == "" {
		return def
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v <= 0 {
		return def
	}
	return v
}

// Ptr returns a pointer to v, for the optional fields of the request structs.
func Ptr[T any](v T) *T { return &v }
