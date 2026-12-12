---
id: B07
title: Worker binary, registration, admin /debug/pause
track: backend
status: review
assignee: subagent-B07
depends_on: [B04, B05, B06]
contracts: [temporal.md, config.md, http-api.md, valkey.md, database.md]
---

## Context

The `worker` is the Deployment that polls the `ride` task queue in Temporal and runs the `RideWorkflow` (B04) and the 15 activities (B05 + B06, including `SetMode`). It scales via KEDA (task queue backlog, I08) and is deployed by the generic chart (I06). This task brings the pieces together into one binary: configuration, connections (Postgres, Valkey, Temporal), registration, admin with health/metrics and the debug endpoint `POST /debug/pause`, which writes `debug:pause_until_ms` to Valkey through the `Gate` from B05 (global pause, applies to all pods; CHANGES.md C05).

## Objective
Deliver `cmd/worker` production-ready for the project: registers the workflow and all activities with the contract names, exposes `/healthz`, `/readyz` (Postgres, Valkey, Temporal), `/metrics` and `/debug/pause` (only with `DEV_MODE=true`), and terminates with a graceful shutdown within 20 s.

## Scope

**In scope**
- `cmd/worker/**`: `main.go`, dependency wiring, registration, admin, tests.

**Out of scope**
- Workflow and activities (B04, B05, B06). If something is missing in them, open a note in the corresponding task.
- Helm values, Tilt, ScaledObject (I06, I08).

## Files

Only `cmd/worker/**`:

| File | Contents |
|---|---|
| `cmd/worker/main.go` | `main()` → `os.Exit(run(ctx))` |
| `cmd/worker/run.go` | `run(ctx, cfg) error`: wires dependencies, starts admin and worker, waits for signal |
| `cmd/worker/register.go` | `register(r registrar, acts *activities.Activities)` |
| `cmd/worker/admin.go` | `/debug/pause` handler, readiness checks |
| `cmd/worker/config.go` | reads the specific variables (`LOCK_TTL_MS`, `DRIVER_STALE_S`) |
| `cmd/worker/*_test.go` | unit and integration |

Backward-compatibility additions in `internal/platform/httpx` (extra routes in the admin, readiness check list) only if the package doesn't offer this, described in the PR (AGENTS.md).

## Specification

### 1. Configuration

- Common ones via `internal/platform/config`: `SERVICE_NAME` (`worker`), `ADMIN_ADDR` (`:9090`), `LOG_LEVEL`, `VALKEY_ADDR`, `PG_DSN`, `TEMPORAL_ADDR`, `TEMPORAL_NAMESPACE` (`default`), `OTEL_EXPORTER_OTLP_ENDPOINT`, `DEV_MODE`.
- Specific ones: `LOCK_TTL_MS` (default `30000`) → `activities.Config.LockTTL`; `DRIVER_STALE_S` (default `30`) → `activities.Config.DriverStale`; `WriteTimeout` fixed at 5 s (`ReserveDriver` write after the pause).
- The worker does **not** use `HTTP_ADDR` (admin only), nor `TIME_WARP` (the timeouts already arrive split in `RideInput.Timing`, assembled by the Ride API).

### 2. Wiring (`run.go`)

Order:

1. `cfg := config.Load()`; `log := logx.New(...)` with `service=worker`.
2. `otelx.Setup(...)` (OTLP traces, meter); `defer shutdown`.
3. Prometheus registry; activities package metrics with the `service` label: `activities.NewMetrics(prometheus.WrapRegistererWith(prometheus.Labels{"service": "worker"}, reg))` (or whatever `otelx`/`httpx` already does for the label; do not duplicate).
4. `pool := pgx.NewPool(ctx, cfg.PGDSN)` (`internal/platform/pgx`).
5. `vk := valkeyx.New(cfg.ValkeyAddr)` (the client loads the Lua scripts with `SCRIPT LOAD` at start, as per `valkey.md`).
6. `tc := temporalx.Dial(ctx, cfg)` (client with OTel interceptor, namespace `default`).
7. `gate := activities.NewGate(activities.NewValkeyPauseStore(vk), activities.RealClock{}, m)` (pause state only in Valkey).
8. `acts := activities.New(pool, vk, activities.RealClock{}, gate, activities.Config{LockTTL, DriverStale, WriteTimeout: 5 * time.Second}, log, m)`.
9. `w := worker.New(tc, ride.TaskQueue, opts)` with the options from section 3.
10. `register(w, acts)`.
11. Starts the admin (section 4) **before** `w.Start()`; `ready` only becomes true after `w.Start()` without error.
12. Waits for `SIGTERM`/`SIGINT` (`signal.NotifyContext`).

If Postgres, Valkey or Temporal don't respond at start: retry with backoff (1 s, 2 s, 4 s… up to 30 s) instead of exiting; `/readyz` responds 503 meanwhile. The process only exits with an error if the configuration is invalid.

### 3. Worker options

```go
worker.Options{
    MaxConcurrentActivityExecutionSize:     200,
    MaxConcurrentWorkflowTaskExecutionSize: 100,
    MaxConcurrentActivityTaskPollers:       4,
    MaxConcurrentWorkflowTaskPollers:       4,
    WorkerStopTimeout:                      15 * time.Second,
    // OTel interceptors: already come from the temporalx client; add them here only if temporalx doesn't.
}
```

Why: with the debug pause, stuck `ReserveDriver`s (up to 60 s) occupy slots; 200 gives headroom. `WorkerStopTimeout` 15 s fits within the 20 s shutdown limit. Sticky cache default. The activity timeouts (including `ReserveDriver` 60 s / 90 s) are defined in the workflow (B04), not here.

### 4. Registration (`register.go`)

```go
type registrar interface {
    RegisterWorkflowWithOptions(w interface{}, options workflow.RegisterOptions)
    RegisterActivity(a interface{})
}

func register(r registrar, acts *activities.Activities) {
    r.RegisterWorkflowWithOptions(rideworkflow.RideWorkflow, workflow.RegisterOptions{Name: ride.WorkflowType})
    r.RegisterActivity(acts) // registers all exported methods with the method name
}
```

- `worker.Worker` satisfies `registrar`.
- The method names of `*Activities` **are** the contract names: `CreateRide`, `FindCandidates`, `ReserveDriver`, `ExpireOffer`, `RejectOffer`, `ConfirmRide`, `MarkArrived`, `MarkStarted`, `ReleaseDriver`, `CompleteRide`, `ChargePayment`, `CancelRide`, `MarkNoShow`, `MarkNoDriver`, `SetMode`.
- `*Activities` must not have **other** exported methods (they would be registered as activities). Test that (section 7).

### 5. Admin (`ADMIN_ADDR`, `:9090`)

Uses `internal/platform/httpx` for `/healthz`, `/readyz`, `/metrics`.

`GET /healthz` → 200 while the process is alive.

`GET /readyz` → 200 if **all** pass (1 s timeout each, in parallel), otherwise 503 with `{"error":"not_ready","message":"<check>: <erro>"}`:
- `postgres`: `pool.Ping(ctx)`.
- `valkey`: `PING`.
- `temporal`: `tc.CheckHealth(ctx, &client.CheckHealthRequest{})`.
- `worker`: `w.Start()` has already returned without error and shutdown hasn't started.

`POST /debug/pause` (registered **only** with `DEV_MODE=true`; otherwise the route doesn't exist → 404):
- Body `{"seconds": n}`; `n` integer, `1 ≤ n ≤ 60` (the panel and Q01 use the 35 s default, greater than `LOCK_TTL_MS`). Invalid, missing or out-of-range JSON → `400 {"error":"invalid_body","message":"…"}`.
- Effect: `gate.Pause(ctx, time.Duration(n) * time.Second)` writes `SET debug:pause_until_ms <now_ms + n×1000> PX 60000` to Valkey (the last call wins) → `204`. Valkey unavailable → `503 {"error":"dependency_unavailable"}` (C19).
- `WARN` log "debug pause" with `seconds` and `until`.
- The pause is **global** (C05): every `ReserveDriver`, in any pod, that is between acquiring the lock and the `UPDATE` in Postgres while `now < pause_until_ms` waits. There is no pause state in the process, and there's no need to call each pod or reduce replicas.
- The 60 s maximum fits within `ReserveDriver`'s 60 s `StartToCloseTimeout` / 90 s `ScheduleToCloseTimeout` (B04).

### 6. Graceful shutdown (≤ 20 s)

On receiving the signal:

1. Marks not ready (`/readyz` → 503).
2. `gate.Close()` (releases `ReserveDriver`s stuck in a pause in this pod; they write and finish; the key in Valkey is not deleted).
3. `w.Stop()` (stops the pollers and waits for running activities up to `WorkerStopTimeout` 15 s).
4. `tc.Close()`, `vk.Close()`, `pool.Close()`.
5. Shuts down the admin (`Shutdown` with whatever remains of the 20 s) and OTel.

Use a `context.WithTimeout(context.Background(), 20*time.Second)` for the whole set; if it times out, log `ERROR` and exit with code 1.

## Metrics and logs

- All activity metrics (`rm_worker_lock_denied_total`, `rm_worker_lock_errors_total`, `rm_worker_fence_lost_total`, `rm_worker_fenced_noop_total`, `rm_worker_offers_total{result}`, `rm_worker_reserve_total{result}`, `rm_worker_activity_idempotent_total`, `rm_worker_invalid_state_total`, `rm_worker_candidates`, `rm_ride_matching_seconds{result}`, `rm_worker_pause_active`, `rm_worker_pause_blocked_total`, `rm_rides_finished_total{status}`, `rm_ride_fare_cents`, `rm_payments_captured_total`) appear in `/metrics` with `service="worker"`.
- From the binary: `rm_worker_ready` (gauge 0/1), `rm_worker_debug_pause_total` (counter of accepted calls).
- Temporal SDK metrics (optional): if `temporalx` exposes a Prometheus `MetricsHandler`, wire it into the same registry.
- Logs: `INFO` "worker started" (`task_queue`, options); `INFO` "shutdown" with duration; `WARN` "debug pause"; `ERROR` on dependency failure at start (with retry).

## Acceptance criteria

- [x] `go build ./cmd/worker` verified via `go build ./...`; image build via the root `Dockerfile` not run (shared containers out of scope — see notes).
- [x] Workflow registered as `RideWorkflow` and the 15 activities with the contract names, task queue `ride` (registration code + reflection check of exactly the 15 exported methods of `*activities.Activities`; live Temporal registration needs the cluster).
- [x] Worker options as in section 3 (200/100 activities/workflows, 4/4 pollers, `WorkerStopTimeout` 15 s).
- [x] `/healthz`, `/readyz` (Postgres, Valkey, Temporal, worker started), `/metrics` on `ADMIN_ADDR` — manual smoke with unreachable dependencies: 200/503/200, 503 body `not_ready` naming all four checks; `rm_worker_ready`, `rm_worker_debug_pause_total` and activity metrics present with `service="worker"`.
- [x] `POST /debug/pause` only with `DEV_MODE=true` — manual smoke: 400 `invalid_body` for 0, 61, string and empty bodies; 404 without `DEV_MODE`; 503 `dependency_unavailable` while Valkey is unavailable. 204 + Valkey write requires a live Valkey (integration check, pending).
- [x] The pause applies to all pods (state only in Valkey) and only holds `ReserveDriver` (C05) — implemented through the B05 `Gate`/`debug:pause_until_ms` key; no process-local pause state; end-to-end two-pod check pending (needs testcontainers).
- [x] Graceful shutdown in ≤ 20 s, releasing the pause gate — implemented (`gate.Close()` before `w.Stop()`, single 20 s deadline, 15 s `WorkerStopTimeout`); signal timing not measurable on this Windows runner (pending).
- [ ] Tests from the "How to test" section: **out of scope** — AGENTS.md and the task instruction forbid writing automated tests; no `*_test.go` files were added. Build, vet, lint and the non-cluster manual checks listed in "Implementer notes" were run instead.

## How to test

```bash
go test ./cmd/worker/... -race -count=1
go test -tags integration ./cmd/worker/... -race -count=1
make lint
```

Unit:

1. **Registration**: `register(fake, acts)` with a fake `registrar` that records the names → `RideWorkflow` workflow registered; via `reflect`, `*activities.Activities` has exactly the 15 exported methods of the contract (neither more nor less).
2. **Pause**: `httptest` on the handler with `Gate` over a fake `PauseStore`: `DEV_MODE=false` → 404; `{"seconds":35}` → 204 and the store received `now + 35000` (fake clock); `{"seconds":0}`, `{"seconds":61}`, `{"seconds":"x"}`, empty body → 400 `invalid_body`; second call overwrites; store with error → 503 `dependency_unavailable`.
3. **Readiness**: fake checks; one failing → 503 with the check name; all ok + worker started → 200.

Integration (testcontainers `postgres:16`, `valkey/valkey:8.0`, `temporalio/temporal` with `server start-dev`):

4. **End-to-end smoke**: apply schema (migrations from `db/migrations` if they exist, otherwise a copy of the schema from `database.md`) and fixtures (passenger 1, driver 42 `AVAILABLE`); `GEOADD drivers:all` for the driver near the pickup and `ZADD drivers:last_seen` with now; `run(ctx, cfg)` in a goroutine; start `RideWorkflow` via the client (`ride-<uuid>`, task queue `ride`, short `Timing`); wait for `DriverOffered` in the outbox; `UpdateWorkflow("answer-offer", UpdateID=offer_id)` → `ASSIGNED`; `arrived`, `start`, `complete` → `COMPLETED` with `FareCents`; verify the outbox has contiguous versions 1..N and `payments` has one row.
5. **Real pause (global)**: two `run(ctx, cfg)` (two "pods") over the same Valkey/Postgres/Temporal; `POST /debug/pause {"seconds":3}` on the first one's admin; start a `RideWorkflow` → `DriverOffered` only appears in the outbox ≥ 3 s later, whichever pod executed `ReserveDriver`; `GET debug:pause_until_ms` in Valkey ≈ now + 3000; sum of `rm_worker_pause_blocked_total` for the two > 0; accepting the offer afterwards does **not** wait (`ConfirmRide` does not pause).
6. **Shutdown**: cancel the `run` context during a pause → returns in < 20 s.

## Pitfalls

- `RegisterActivity(acts)` registers **every** exported method; helpers must be unexported in B05/B06.
- Do not accidentally register the workflow with the Go function name (`RegisterWorkflow` without options uses the function name, which happens to match today, but set `Name: "RideWorkflow"`).
- `/debug/pause` must not exist outside `DEV_MODE` (nor return 403): the route is simply not registered.
- `gate.Close()` before `w.Stop()`, otherwise `Stop` waits for `ReserveDriver` stuck in the pause until it times out.
- Do not store the pause in process memory or limit it to the pod: the contract is the global key `debug:pause_until_ms` (C05).
- `/readyz` must be cheap: 1 s timeouts and checks in parallel; do not block the Kubernetes probe.
- The `service` label must not be registered twice (registerer wrap **or** `httpx` const label, not both).
- Do not read `TIME_WARP` in the worker: dividing again would shorten the timers twice.

## Implementer notes

Decisions:

- `loadConfig()` runs in `main` so an invalid configuration is the only pre-infra fatal error; `run(ctx, cfg)` follows the task signature. `LOCK_TTL_MS`, `DRIVER_STALE_S` (defaults 30000/30) and the fixed 5 s `WriteTimeout` feed `activities.Config`. `TIME_WARP` and `HTTP_ADDR` are deliberately not read.
- `internal/platform/httpx` received one **additive, backward-compatible** helper: `Admin.SetReadyHandler`. The shared `Admin` already owned the `GET /readyz` route, so a custom handler could not be registered from `cmd/worker` without replacing the shared package. Default behaviour is unchanged. No readiness checks were added to the `Admin`; the four worker checks live in `cmd/worker/admin.go` with 1 s per-check timeouts, in parallel, and the `not_ready` body required by the task.
- `admin.Registerer` already wraps metrics with `service="worker"`; both `activities.NewMetrics` and the binary metrics register there, so the label is not applied twice (verified in `/metrics`).
- Startup: the admin server starts before dependencies, so `/readyz` is 503 while connecting. `pgx.NewPool` and `temporalx.Dial` already retry their dials with backoff; Valkey `PING` and `w.Start()` use the explicit 1 s → 30 s backoff. No exit on dependency failure.
- `gateHolder` lets the dev-only route exist before the B05 gate is created; the gate has no process-local pause state. `api.PauseRequest` and `api.PauseMaxSeconds` come from `internal/contracts/api`; the 1 s minimum is a local constant (no contract constant exists for it).
- OTel interceptors were not added to `worker.Options`: `temporalx.Dial` already supplies them, as specified.
- No new topics, keys, tables, events or environment variables were invented; no contract changes are needed.

Verification performed (no shared infra): `gofmt`, `go build ./...`, `go vet ./...`, `golangci-lint run ./cmd/worker/...` (0 issues), a throwaway reflection program confirming exactly the 15 contract activity names, config-error exits, and an HTTP smoke test of a built binary with unreachable dependencies (healthz/readyz/metrics, 400/404/503 pause cases).

Deviations and open items:

- No `cmd/worker/*_test.go`: automated tests are out of scope per AGENTS.md and the task instruction. The unit/integration cases from "How to test" are therefore not delivered.
- Full-repo `golangci-lint run ./...` fails on pre-existing CRLF/gofmt issues in files outside this task's Files: `db/embed.go`, `internal/contracts/ride/constants.go`, `internal/contracts/ride/doc.go` (and `internal/platform/httpx/doc.go`, which was not touched). They were left untouched to respect file ownership.
- Pending (require containers/cluster, explicitly not run): Dockerfile image build, integration checks 4 (full ride smoke), 5 (two-pod global pause) and 6 (shutdown during pause), plus a real SIGTERM timing measurement — Windows `taskkill` cannot deliver SIGTERM to the Go process.

