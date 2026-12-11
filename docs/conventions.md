# Conventions

## Repository layout

```
go.mod                         module ridematching (Go 1.23)
Makefile                       common targets (see below)
Tiltfile                       development in kind
cmd/
  ingest/      main.go         Location Ingest
  processor/   main.go         Location Processor
  rideapi/     main.go         Ride API
  worker/      main.go         Temporal Worker
  relay/       main.go         Outbox Relay
  gateway/     main.go         Realtime Gateway
  simulator/   main.go         GPS Simulator
  migrate/     main.go         applies migrations and seed (Job)
internal/
  platform/                    shared infrastructure (created in F01 and F02)
    config/                    reading env vars with defaults (contracts/config.md)
    logx/                      slog JSON with trace_id
    otelx/                     tracer + meter providers, OTLP
    httpx/                     HTTP server with /healthz, /readyz, /metrics on ADMIN_ADDR
    kafkax/                    franz-go client, synchronous produce and consume helpers
    valkeyx/                   valkey-go client, Lua script loading
    pgx/                       pgx pool, transaction helper
    temporalx/                 Temporal client with OTel interceptor
    outbox/                    Insert(ctx, tx, Envelope) used by activities
    devauth/                   dev JWT issuance and validation
  contracts/                   Go types for contracts (created in F02)
    events/                    Envelope, payloads, LocationItem
    api/                       HTTP requests/responses
    ride/                      workflow names and types, Updates, activities
  geo/                         haversine, bearing, interpolation, geofence (pure)
  ride/
    workflow/                  RideWorkflow (deterministic)
    activities/                activities (I/O)
  location/                    Processor logic
  gateway/                     WebSocket hub, viewport filter
  relay/                       outbox loop
  simulator/                   engine, routes, sharding, OSRM client
db/
  migrations/                  NNN_descricao.up.sql / .down.sql
  seed/                        seed.sql (drivers and passengers)
deploy/
  kind/kind-config.yaml
  helm/service/                generic chart for the Go services
  helm/values/<servico>.yaml   values per service
  infra/                       values for third-party charts
  osrm/                        preparation Job and Deployment
  observability/               dashboards and rules
web/panel/                     TanStack Start
tests/e2e/                     end-to-end tests against the cluster
loadtest/                      k6 scripts
```

Each task lists under "Files" what it may create or change. Outside that list, only with a note in the PR explaining why.

## Go

- Go 1.23, `log/slog`, `context` in every function with I/O, no global state beyond `main`.
- Libraries: `github.com/twmb/franz-go`, `github.com/valkey-io/valkey-go`, `github.com/jackc/pgx/v5`, `go.temporal.io/sdk`, `github.com/golang-jwt/jwt/v5`, `github.com/coder/websocket`, `github.com/google/uuid`, `go.opentelemetry.io/otel`, `github.com/prometheus/client_golang`, `github.com/testcontainers/testcontainers-go`, `github.com/stretchr/testify`.
- Errors with `fmt.Errorf("contexto: %w", err)`. Domain errors as `var ErrX = errors.New(...)` variables.
- Each `main` reads config with `internal/platform/config`, starts the admin server (`/healthz`, `/readyz`, `/metrics`) and handles `SIGTERM` with graceful shutdown (max. 20 s).
- `golangci-lint` with the root configuration must pass.

## Tests

- Unit: `go test ./...` without external dependencies.
- Integration: build tag `integration`, using testcontainers (Redpanda `docker.redpanda.com/redpandadata/redpanda:v24.2.7`, `valkey/valkey:8.0`, `postgres:16`). Temporal: `testsuite` for workflow logic; `temporal server start-dev` via testcontainers (`temporalio/temporal`) when a real client is needed.
- E2E: `tests/e2e`, build tag `e2e`, against the kind cluster.
- Every task delivers tests; the acceptance criteria say which ones.

## Observability

- Prometheus metrics with prefix `rm_` and label `service`. Required names per service are in each task.
- OTLP traces to the Collector (`OTEL_EXPORTER_OTLP_ENDPOINT`). Propagate context over HTTP (W3C) and in Kafka headers (`traceparent`).
- JSON logs to stdout with `service`, `trace_id` and, when present, `ride_id`, `driver_id`.

## Images and deploy

- A multi-stage `Dockerfile` at the root with `ARG SERVICE`, producing `ridematching/<service>:dev` (distroless static).
- Each Go service is installed with `deploy/helm/service` + `deploy/helm/values/<service>.yaml`.
- Namespaces: `rm` for the project services and OSRM; `rm-infra` for Redpanda, Valkey, Postgres, Temporal and KEDA; `rm-obs` for observability.

## Makefile (minimum targets)

```
make lint            golangci-lint
make test            unit tests
make test-int        integration tests (Docker)
make up              kind create + tilt up
make down            tilt down + kind delete
make e2e             E2E tests against the cluster
```

## Git

- One branch per task: `task/<ID>-<slug>` (e.g.: `task/B05-matching-activities`).
- Small commits; message starts with the task ID: `B05: reserva com fence no Postgres`.
- PR with: link to the task file, acceptance checklist checked off, how to test.
