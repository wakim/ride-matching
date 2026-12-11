---
id: F01
title: Repository scaffold, Makefile, lint, Dockerfile, basic platform
track: foundation
status: review
assignee: F01-worker
depends_on: []
contracts: [config.md]
---

## Context

First task of the project. Nothing compiles yet: there is no `go.mod`, no `Makefile`, nor the shared infrastructure packages that all binaries (`cmd/*`) will use. Every other task depends, directly or indirectly, on this one. Whatever is decided here (`config`, `logx`, `otelx`, `httpx` signatures) becomes an API used by more than ten tasks in parallel, so **the signatures below are mandatory**; you may add functions, but do not rename or change the listed ones.

Read first: `README.md`, `docs/conventions.md` (layout, Go, observability, Makefile) and `docs/contracts/config.md` (common environment variables and ports).

## Objective

Go repository `ridematching` compiling, with `make lint` and `make test` passing, a multi-stage `Dockerfile` that builds the image for any service via `ARG SERVICE`, and the `internal/platform/{config,logx,otelx,httpx}` packages ready and tested.

## Scope

**In scope**

- `go.mod` (`module ridematching`, `go 1.23`) and `go.sum`.
- `Makefile` with `lint`, `test`, `test-int`, and stubs for `up`, `down`, `e2e`.
- `.golangci.yml` (golangci-lint v2).
- Multi-stage `Dockerfile` (distroless static).
- `.gitignore` and `.dockerignore` (owner: F01, see `CHANGES.md` C26).
- `internal/platform/config`, `logx`, `otelx`, `httpx` packages with unit tests.

**Out of scope**

- Contract types and Kafka/Valkey/Postgres/Temporal clients (F02).
- kind cluster, Tiltfile and real implementation of `make up/down` (I01). Real `make e2e` (Q01).
- Any `cmd/<servico>/main.go`.

## Files

You may create/change:

- `go.mod`, `go.sum`
- `Makefile`
- `.golangci.yml`
- `Dockerfile`
- `.gitignore`
- `.dockerignore`
- `internal/platform/config/**`
- `internal/platform/logx/**`
- `internal/platform/otelx/**`
- `internal/platform/httpx/**`

## Specification

### 1. `go.mod`

```
module ridematching

go 1.23
```

Direct dependencies that this task brings (the rest come in F02):

- `github.com/prometheus/client_golang`
- `go.opentelemetry.io/otel`, `go.opentelemetry.io/otel/sdk`, `go.opentelemetry.io/otel/sdk/metric`
- `go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc`
- `go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc`
- `go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp`
- `github.com/stretchr/testify`

**Keep `go 1.23`.** If `go get` tries to raise the `go` directive (some recent library versions require 1.24+), pin an earlier version of the library compatible with 1.23. Do not add a `toolchain` line above 1.23.x.

### 2. `Makefile`

```make
SHELL := bash
GO    ?= go
RACE  ?= -race          # on Windows without gcc: make test RACE=
PKGS  ?= ./...

.PHONY: lint test test-int build tidy fmt docker up down e2e

lint:
	golangci-lint run $(PKGS)

test:
	$(GO) test $(RACE) -count=1 $(PKGS)

test-int:
	$(GO) test $(RACE) -count=1 -tags=integration -timeout=15m $(PKGS)

build:
	$(GO) build $(PKGS)

tidy:
	$(GO) mod tidy

fmt:
	golangci-lint fmt

# Builds ridematching/<SERVICE>:dev. Usage: make docker SERVICE=ingest
docker:
	@test -n "$(SERVICE)" || (echo "SERVICE is required" && exit 1)
	docker build --build-arg SERVICE=$(SERVICE) -t ridematching/$(SERVICE):dev .

# --- Cluster targets: implemented by I01 (up/down) and Q01 (e2e) ---
up:
	@echo "make up: not implemented yet (task I01)" && exit 1

down:
	@echo "make down: not implemented yet (task I01)" && exit 1

e2e:
	@echo "make e2e: not implemented yet (task Q01)" && exit 1
```

The stubs must exist with these exact names so that I01 and Q01 only replace the body.

### 3. `.golangci.yml` (golangci-lint v2)

```yaml
version: "2"
run:
  timeout: 5m
  build-tags: [integration, e2e]
linters:
  default: standard        # errcheck, govet, ineffassign, staticcheck, unused
  enable:
    - bodyclose
    - errorlint
    - misspell
    - noctx
    - unconvert
    - revive
    - gocritic
  settings:
    revive:
      rules:
        - name: exported
          disabled: true
    misspell:
      locale: US
  exclusions:
    rules:
      - path: _test\.go
        linters: [noctx, bodyclose]
formatters:
  enable: [gofmt, goimports]
  settings:
    goimports:
      local-prefixes: [ridematching]
```

`misspell` with US locale must not flag Portuguese comments; if it does, disable `misspell` and note it.

### 4. `Dockerfile`

```dockerfile
# syntax=docker/dockerfile:1.7
FROM golang:1.23-bookworm AS build
ARG SERVICE
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN test -n "$SERVICE" || (echo "build-arg SERVICE required" && false)
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/app ./cmd/${SERVICE}

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
USER nonroot:nonroot
ENTRYPOINT ["/app"]
```

The same base image serves all Go services, including `migrate`. Agreed tag: `ridematching/<service>:dev`.

### 5. `.gitignore` and `.dockerignore`

`.gitignore`, minimum: `/bin/`, `/dist/`, `*.out`, `coverage*`, `.env`, `.env.*`, `tilt_modules/`, `.tilt-dev/`, `node_modules/`, `web/panel/.output/`, `web/panel/.vinxi/`, `.idea/`, `.vscode/`, `*.osm.pbf`, `*.osrm*`.

`.dockerignore` (F01 owns it, `CHANGES.md` C26), minimum: `.git`, `web/`, `loadtest/`, `tests/e2e/`, `**/node_modules`, `*.osm.pbf`, `*.osrm*`, `tilt_modules/`, `.tilt-dev/`. The panel has its own Dockerfile (W01) with context in `web/panel`, so excluding `web/` here does not affect it.

### 6. `internal/platform/config`

Reads the common variables from `config.md` and offers a reader for the specific ones. No global state; injectable read for testing.

```go
package config

type Common struct {
    ServiceName       string   // SERVICE_NAME, default = defaultService passed to Load
    HTTPAddr          string   // HTTP_ADDR, default ":8080"
    AdminAddr         string   // ADMIN_ADDR, default ":9090"
    LogLevel          string   // LOG_LEVEL, default "info" (debug|info|warn|error)
    KafkaBrokers      []string // KAFKA_BROKERS, default "redpanda.rm-infra.svc:9092", comma-separated, items with TrimSpace, empty ones discarded
    ValkeyAddr        string   // VALKEY_ADDR, default "valkey.rm-infra.svc:6379"
    PGDSN             string   // PG_DSN, default "postgres://rm:rm@postgres.rm-infra.svc:5432/rm?sslmode=disable"
    TemporalAddr      string   // TEMPORAL_ADDR, default "temporal-frontend.rm-infra.svc:7233"
    TemporalNamespace string   // TEMPORAL_NAMESPACE, default "default"
    OTLPEndpoint      string   // OTEL_EXPORTER_OTLP_ENDPOINT, default "http://otel-collector.rm-obs.svc:4317"; empty disables traces
    DevMode           bool     // DEV_MODE, default false
    DevJWTSecret      string   // DEV_JWT_SECRET, required if DevMode
    TimeWarp          int      // TIME_WARP, default 1, integer >= 1
    SimEpochMS        int64    // SIM_EPOCH_MS, default 1767225600000 (2026-01-01 UTC), see CHANGES.md C23
    PodName           string   // POD_NAME (Downward API in all pods, C20), default os.Hostname()
}

// LookupFunc has the signature of os.LookupEnv.
type LookupFunc func(key string) (string, bool)

// Load reads the common variables from the process environment.
func Load(defaultService string) (Common, error)
// LoadFrom is Load with an injectable source (tests).
func LoadFrom(defaultService string, lookup LookupFunc) (Common, error)

// Reader reads specific variables accumulating parse errors.
type Reader struct { /* lookup + []error */ }
func NewReader() *Reader                       // uses os.LookupEnv
func NewReaderFrom(lookup LookupFunc) *Reader
func (r *Reader) String(key, def string) string
func (r *Reader) Int(key string, def int) int
func (r *Reader) Int64(key string, def int64) int64
func (r *Reader) Float64(key string, def float64) float64
func (r *Reader) Bool(key string, def bool) bool
func (r *Reader) Float64List(key string, def []float64) []float64 // "1000,2000,3000"
func (r *Reader) StringList(key string, def []string) []string
func (r *Reader) DurationMS(key string, def time.Duration) time.Duration // value in integer ms
func (r *Reader) DurationS(key string, def time.Duration) time.Duration  // value in integer s
func (r *Reader) Required(key string) string   // accumulated error if missing/empty
func (r *Reader) Err() error                    // errors.Join of all errors; nil if none
```

Rules:

- A variable **defined but empty** uses the default, **except** `OTEL_EXPORTER_OTLP_ENDPOINT`: defined and empty means "disabled" (`OTLPEndpoint == ""`). Use `lookup` (not `os.Getenv`) to distinguish.
- `Load` fails (error with the variable name) if: `TIME_WARP` is not an integer ≥ 1; `SIM_EPOCH_MS` is not an integer ≥ 0; `LOG_LEVEL` is outside `debug|info|warn|error`; `DEV_MODE` is not parseable by `strconv.ParseBool`; `DEV_MODE=true` without `DEV_JWT_SECRET`.
- Error messages: `config: TIME_WARP: must be integer >= 1, got "0"`.
- Example of use in a `main` (document in `doc.go`):

```go
cfg, err := config.Load("ingest")
r := config.NewReader()
maxBatch := r.Int("INGEST_MAX_BATCH", 5000)
if err := errors.Join(err, r.Err()); err != nil { log.Fatal(err) }
```

### 7. `internal/platform/logx`

```go
package logx

const (
    KeyService  = "service"
    KeyTraceID  = "trace_id"
    KeySpanID   = "span_id"
    KeyRideID   = "ride_id"
    KeyDriverID = "driver_id"
)

// New creates a JSON logger in w with fixed attribute service=<service> and level level.
// An invalid level falls back to info. Records made with *Context(ctx, ...) get
// trace_id and span_id from the active OTel span in ctx, if any (valid span).
func New(service, level string, w io.Writer) *slog.Logger
func ParseLevel(s string) (slog.Level, error)
// WithRide/WithDriver return a logger with the corresponding attribute.
func WithRide(l *slog.Logger, rideID string) *slog.Logger
func WithDriver(l *slog.Logger, driverID int) *slog.Logger
```

Implementation: a `slog.Handler` that wraps `slog.NewJSONHandler` and, in `Handle(ctx, rec)`, reads `trace.SpanContextFromContext(ctx)`; if `IsValid()`, adds `trace_id` (hex) and `span_id`. `WithAttrs`/`WithGroup` must preserve the wrapping. Time field `time` in RFC 3339 (slog default), `msg`, `level`.

### 8. `internal/platform/otelx`

```go
package otelx

type Options struct {
    ServiceName string // resource service.name
    Version     string // resource service.version (optional, default "dev")
    Endpoint    string // OTEL_EXPORTER_OTLP_ENDPOINT; "" = noop
    PodName     string // resource k8s.pod.name (optional)
}

// Setup configures globals: TracerProvider, MeterProvider and TextMapPropagator
// (TraceContext + Baggage). With an empty Endpoint, installs noop providers, but
// ALWAYS installs the propagator (to forward traceparent even without exporting).
// Returns shutdown that flushes; safe to call with an empty Endpoint.
func Setup(ctx context.Context, opts Options) (shutdown func(context.Context) error, err error)

func Tracer(name string) trace.Tracer   // shortcut for otel.Tracer
func Meter(name string) metric.Meter    // shortcut for otel.Meter
```

Details:

- OTLP **gRPC** exporters: `otlptracegrpc.New(ctx, otlptracegrpc.WithEndpointURL(opts.Endpoint))` and `otlpmetricgrpc.New(ctx, otlpmetricgrpc.WithEndpointURL(opts.Endpoint))`. The `http://` scheme implies a connection without TLS.
- Traces with `sdktrace.NewBatchSpanProcessor`, sampler `ParentBased(AlwaysSample)`.
- OTel metrics with `sdkmetric.NewPeriodicReader` (15 s interval). The project's "official" metrics (`rm_` prefix) are Prometheus via `httpx`; the MeterProvider exists for library instrumentation (e.g., Temporal SDK).
- `Setup` must not block if the Collector does not exist: the gRPC exporter connects lazily. Do not use `WithBlock`.
- Resource: `semconv` `service.name`, `service.version`, `k8s.pod.name` if present.

### 9. `internal/platform/httpx`

Admin server, middleware and JSON helpers used by all services.

```go
package httpx

// Check is a readiness check (Postgres, Kafka, Valkey, Temporal...).
type Check struct {
    Name string
    Fn   func(ctx context.Context) error
}

type Admin struct {
    Registry   *prometheus.Registry   // served at /metrics
    Registerer prometheus.Registerer  // = Registry wrapped with constant label service=<service>
    Mux        *http.ServeMux         // for extra routes (e.g.: worker /debug/pause)
    // private: addr, checks, server
}

// NewAdmin creates the admin at addr with /healthz, /readyz and /metrics. The Registry
// already includes collectors.NewGoCollector() and collectors.NewProcessCollector(...).
func NewAdmin(service, addr string, checks ...Check) *Admin
func (a *Admin) AddCheck(c Check)
func (a *Admin) Server() *http.Server

// Run starts all servers and blocks until ctx is canceled or a server
// fails. On cancellation, calls Shutdown on all of them with a 20 s timeout.
// Returns nil on clean shutdown (http.ErrServerClosed is not an error).
func Run(ctx context.Context, servers ...*http.Server) error

// SignalContext = signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM).
func SignalContext(parent context.Context) (context.Context, context.CancelFunc)

// Middleware for the public API: OTel span (otelhttp, W3C propagation),
// rm_http_* metrics and panic recovery (500 + log).
func Middleware(service string, reg prometheus.Registerer, next http.Handler) http.Handler

// Response helpers. Error body always {"error": code, "message": msg} (http-api.md).
func WriteJSON(w http.ResponseWriter, status int, v any)
func WriteError(w http.ResponseWriter, status int, code, message string)
func DecodeJSON(r *http.Request, v any, maxBytes int64) error // DisallowUnknownFields NO; empty body = error
```

Behavior:

- `GET /healthz` → `200 {"status":"ok"}` whenever the process is up.
- `GET /readyz` → runs all checks in parallel with a 2 s timeout each; all OK → `200 {"status":"ok"}`; any fails → `503 {"status":"unavailable","failed":{"<name>":"<erro>"}}`.
- `GET /metrics` → `promhttp.HandlerFor(a.Registry, promhttp.HandlerOpts{})`.
- `Middleware` uses the `http.ServeMux` pattern (Go 1.22+: `r.Pattern`) as `route` to avoid high cardinality; without a pattern, `"unmatched"`.

Example of `main` (document in `doc.go` of `httpx`):

```go
ctx, stop := httpx.SignalContext(context.Background())
defer stop()
admin := httpx.NewAdmin(cfg.ServiceName, cfg.AdminAddr, httpx.Check{Name: "kafka", Fn: pingKafka})
api := &http.Server{Addr: cfg.HTTPAddr, Handler: httpx.Middleware(cfg.ServiceName, admin.Registerer, mux)}
if err := httpx.Run(ctx, admin.Server(), api); err != nil { logger.Error("run", "err", err) }
```

## Metrics and logs

Emitted by `httpx.Middleware` (all with label `service`, applied by the `Registerer`):

| Metric | Type | Labels |
|---|---|---|
| `rm_http_requests_total` | counter | `route`, `method`, `code` |
| `rm_http_request_duration_seconds` | histogram (Prometheus default buckets) | `route`, `method` |
| `rm_http_inflight_requests` | gauge | — |

Logs: JSON to stdout with `time`, `level`, `msg`, `service`, and `trace_id`/`span_id` when there is a span. A panic recovered in the middleware logs at `error` with `route` and `panic`.

## Acceptance criteria

- [x] `go build ./...` passes with `go 1.23` in `go.mod` (without a higher `go` directive).
- [x] `make lint` passes (golangci-lint v2).
- [x] `make test` passes; each package in `internal/platform/{config,logx,otelx,httpx}` has tests.
- [x] `config`: table tests covering defaults, override, `KAFKA_BROKERS` with spaces and a trailing comma, `OTEL_EXPORTER_OTLP_ENDPOINT=""` disables, `TIME_WARP=0` fails, `SIM_EPOCH_MS` with default `1767225600000`, `POD_NAME` read from the environment (and `os.Hostname()` without it), `DEV_MODE=true` without a secret fails, `Reader` accumulating two errors.
- [x] `logx`: test that writes to a `bytes.Buffer`, decodes the JSON and checks `service`, and checks `trace_id` is present when the ctx has a valid span (use `sdktrace.NewTracerProvider()` in memory) and absent without a span.
- [x] `otelx`: `Setup` with `Endpoint: ""` returns without error and `shutdown` works; `otel.GetTextMapPropagator()` injects `traceparent` into a carrier after `Setup`; `Setup` with an unreachable endpoint (`http://127.0.0.1:1`) returns in < 1 s.
- [x] `httpx`: tests with `httptest` for `/healthz` 200, `/readyz` 200 with check OK and 503 with check failing (JSON with `failed`), `/metrics` contains `go_goroutines`; `Middleware` increments `rm_http_requests_total` with `route` from the pattern; `WriteError` generates `{"error","message"}`.
- [x] `Run`: test that cancels the ctx and verifies `nil` return in < 2 s.
- [x] `docker build --build-arg SERVICE=<x> .` works (verify with a temporary **uncommitted** `cmd/hello/main.go`, see "How to test").
- [x] `.dockerignore` exists and excludes at least `.git`, `web/`, `**/node_modules`, `*.osm.pbf` and `*.osrm*`.
- [x] `make up`, `make down`, `make e2e` exist and exit with code ≠ 0 and a message pointing to I01/Q01.

## How to test

```bash
go build ./...
make lint
make test            # on Windows without gcc: make test RACE=
go test ./internal/platform/... -run . -v

# Dockerfile (do not commit cmd/hello)
mkdir -p cmd/hello && printf 'package main\nfunc main(){println("ok")}\n' > cmd/hello/main.go
docker build --build-arg SERVICE=hello -t ridematching/hello:dev .
docker run --rm ridematching/hello:dev     # prints ok
rm -rf cmd/hello
```

## Pitfalls

- **`go` directive creeping up on its own.** `go get` of new OTel/testify versions can rewrite `go 1.23` to `go 1.24`. Check `go.mod` after each `go get` and pin compatible versions.
- **`-race` on Windows** requires cgo/gcc; that is why `RACE ?= -race` is overridable.
- **Empty `OTEL_EXPORTER_OTLP_ENDPOINT`** must disable traces; `os.Getenv` does not distinguish empty from absent: use `LookupFunc`.
- **`WithEndpointURL` vs `WithEndpoint`.** `WithEndpoint` expects `host:port` without a scheme; the contract uses a URL with `http://`. Use `WithEndpointURL`.
- **Global registry.** Do not use `prometheus.DefaultRegisterer`; each `Admin` has its own. Tests create several `Admin` instances in the same process and the global one would cause `duplicate metrics collector registration`.
- **`r.Pattern`** is only populated when the handler is called via `http.ServeMux`; the middleware must read the pattern **after** `next.ServeHTTP` (or wrap each route). Test this.
- **Large Docker build context**: without `.dockerignore`, `web/panel/node_modules` and `.osrm` files enter the context. That is why `.dockerignore` is part of this task (section 5).
- Distroless `nonroot` has no shell: no `HEALTHCHECK` with `curl`; probes live in Kubernetes.

## Implementer notes

- **Dependencies pinned for Go 1.23.** `go mod tidy` with unpinned imports selected the newest modules and rewrote `go 1.23` to `go 1.26.0`. Pinned OTel/OTLP to v1.34.0, `otelhttp` to v0.59.0, `client_golang` to v1.21.1 and `testify` to v1.10.0; `go.mod` now has `go 1.23`, no `toolchain` line, and `go mod tidy` is stable.
- **Verification run on Windows:** `go build ./...` OK; `make lint` (golangci-lint v2.16.0) 0 issues; `make test RACE=` OK (`-race` needs gcc, unavailable here); `make build` OK. `make up`/`make down`/`make e2e` each exit 2 with messages pointing to I01/Q01.
- **Dockerfile verified with podman** (docker is not installed): `podman build --build-arg SERVICE=hello -t ridematching/hello:dev .` succeeded and `podman run --rm ridematching/hello:dev` printed `ok`. The temporary `cmd/hello/main.go` was removed afterwards and is not committed.
- **`logx`:** with `WithGroup`, slog applies the group to attributes added inside `Handle` too, so dynamic `trace_id`/`span_id` appear inside the group while `service` stays at the top level. `WithAttrs`/`WithGroup` preserve the wrapping handler; a test covers this.
- **`otelx`:** with an empty Endpoint the global tracer is a noop, so locally started spans have no valid context; the propagator is still installed and the test injects a valid remote span context. `Setup` uses `WithEndpointURL` and lazy gRPC connections; `http://127.0.0.1:1` returns in milliseconds (shutdown of that provider is bounded by the caller's context).
- **`httpx.Middleware`:** `otelhttp` clones the request before calling the next handler, so a per-request holder in the context captures `r.Pattern` set by `ServeMux` and the route label is correct. Metrics are registered through `Admin.Registerer` (wrapped with the constant `service` label), never the global registry. `statusRecorder` forwards `Unwrap`, `Flush` and `Hijack` so the future WebSocket gateway still works.
- No contract changes were needed; `.dockerignore` ownership follows CHANGES.md C26.
