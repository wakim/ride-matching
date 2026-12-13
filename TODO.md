# TODO

Task index. **Status lives in the frontmatter of each file in `tasks/`**, not here. Read [AGENTS.md](AGENTS.md) before picking up a task.

> Historical note: the I01/I06 rows below mention Tilt, which was the workflow at the time. It has been replaced by the Helm-only `make up` flow in [deploy/kind/README.md](deploy/kind/README.md).

## How to parallelize

Tasks are designed to run in parallel after the foundation. What makes that possible:

- **Contracts first.** Everything that crosses a boundary (topics, payloads, routes, Updates, tables, Valkey keys, env vars) is already in `docs/contracts/`. F02 turns that into shared Go types.
- **Tests without a cluster.** Services are tested with testcontainers (ADR-10); nobody needs to wait for the kind infrastructure to move forward.
- **Decoupled deploy.** I06 creates the generic chart and the values for **all** services from `config.md`; service tasks do not touch `deploy/`.
- **File owners.** Each task lists the paths it can touch; two tasks in the same wave do not share files (except additions to `go.mod`/`go.sum`). Explicit exceptions: B03 and B12 change **one marked line** in the service's `main.go` (B02 and B11 leave the marker); B05 delivers `internal/ride/activities/repo.go` in a first small PR and B06 rebases on it.
- **Contracts change by record.** Every contract change after this version goes into [docs/contracts/CHANGES.md](docs/contracts/CHANGES.md).

## Waves

| Wave | Can start when | Tasks (all in parallel within the wave) |
|---|---|---|
| 1 | already | F01 |
| 2 | F01 ready | F02, I01, W01 |
| 3 | F02 and I01 ready | I02, I03, I04, I06, I07, I08, I09, B01, B02, B04, B05, B06, B08, B09, B10, B11 |
| 4 | dependencies of each one | I05, I10, B03, B07, B12, W02, W03, Q02, Q03 |
| 5 | milestone M4 | Q01, B13 |

## Milestones

| Milestone | Visible result | Tasks |
|---|---|---|
| M0 Foundation | repository compiles, lint and tests run | F01, F02 |
| M1 Infra | `make up` brings up kind with Kafka, Valkey, Postgres, Temporal, KEDA, observability, and OSRM | I01–I10 |
| M2 GPS on the map | cars driving around Rio in the panel | B01, B02, B10, B11, W01 (+ M1) |
| M3 Matching | request a ride, receive an offer, accept | B04–B09, W02 |
| M4 Full cycle | ride ends on its own via GPS and is charged | B03, B12 |
| M5 Quality | E2E, load, dashboards, test controls | Q01–Q03, W03, B13 |

## Tasks

| ID | Title | Track | Depends on | Owner of |
|---|---|---|---|---|
| [F01](tasks/F01-scaffold.md) | Repository scaffold, Makefile, lint, Dockerfile, basic platform | foundation | — | `go.mod`, `Makefile`, `.golangci.yml`, `Dockerfile`, `.gitignore`, `internal/platform/{config,logx,otelx,httpx}` |
| [F02](tasks/F02-contracts-and-clients.md) | Contract types, infrastructure clients, `geo`, outbox, devauth | foundation | F01 | `internal/contracts/**`, `internal/platform/{kafkax,valkeyx,pgx,temporalx,outbox,devauth}`, `internal/geo` |
| [I01](tasks/I01-kind-tilt.md) | kind cluster, namespaces, base Tiltfile, `make up/down` targets | infra | F01 | `deploy/kind/**`, `Tiltfile`, targets in `Makefile` |
| [I02](tasks/I02-redpanda.md) | Redpanda and topic creation | infra | I01 | `deploy/infra/redpanda/**` |
| [I03](tasks/I03-postgres-migrations.md) | Postgres, migrations, seed, and `cmd/migrate` Job | infra | I01, F02 | `deploy/infra/postgres/**`, `db/**`, `cmd/migrate/**` |
| [I04](tasks/I04-valkey.md) | Valkey | infra | I01 | `deploy/infra/valkey/**` |
| [I05](tasks/I05-temporal.md) | Temporal (server + UI) on top of Postgres | infra | I03 | `deploy/infra/temporal/**` |
| [I06](tasks/I06-service-chart.md) | Generic Helm chart, values for all services, builds in Tilt | infra | I01 | `deploy/helm/**`, services section of `Tiltfile` |
| [I07](tasks/I07-observability.md) | Prometheus, Grafana, Tempo, OTel Collector | infra | I01 | `deploy/observability/**` (except dashboards) |
| [I08](tasks/I08-keda.md) | KEDA and ScaledObjects | infra | I01 | `deploy/infra/keda/**`, `deploy/helm/scaling/**` |
| [I09](tasks/I09-osrm.md) | OSRM with the Rio map | infra | I01 | `deploy/osrm/**` |
| [I10](tasks/I10-loki.md) | Loki and Alloy for logs | infra | I07 | `deploy/observability/**` (Loki/Alloy), minimal additions to `deploy/kind/**` |
| [B01](tasks/B01-ingest.md) | Location Ingest | backend | F02 | `cmd/ingest/**`, `internal/ingest/**` |
| [B02](tasks/B02-processor-geo.md) | Location Processor: consumption, GEO, last_seen | backend | F02 | `cmd/processor/**`, `internal/location/**` (except `trip*`) |
| [B03](tasks/B03-processor-trip.md) | Location Processor: ride, Lua, geofence, Updates | backend | B02 | `internal/location/trip*`, `internal/platform/valkeyx/scripts/apply_trip_position.lua` |
| [B04](tasks/B04-ride-workflow.md) | `RideWorkflow` (deterministic) and tests with testsuite | backend | F02 | `internal/ride/workflow/**` |
| [B05](tasks/B05-matching-activities.md) | Matching activities: lock, fence, offers, debug pause | backend | F02 | `internal/ride/activities/{matching,pause,repo}*` |
| [B06](tasks/B06-lifecycle-activities.md) | Lifecycle activities: arrival, start, end, fare, payment, cancellation | backend | F02 | `internal/ride/activities/lifecycle*` |
| [B07](tasks/B07-worker.md) | Worker binary, registration, admin `/debug/pause` | backend | B04, B05, B06 | `cmd/worker/**` |
| [B08](tasks/B08-ride-api.md) | Ride API | backend | F02 | `cmd/rideapi/**`, `internal/rideapi/**` |
| [B09](tasks/B09-outbox-relay.md) | Outbox Relay with advisory lock | backend | F02 | `cmd/relay/**`, `internal/relay/**` |
| [B10](tasks/B10-gateway.md) | Realtime Gateway (WebSocket) | backend | F02 | `cmd/gateway/**`, `internal/gateway/**` |
| [B11](tasks/B11-simulator-engine.md) | Simulator: engine, OSRM, sharding, batches, control API | backend | F02 | `cmd/simulator/**`, `internal/simulator/**` (except `rides*`) |
| [B12](tasks/B12-simulator-rides.md) | Simulator: follow rides and recovery on restart | backend | B11 | `internal/simulator/rides*` |
| [B13](tasks/B13-sim-time-warp.md) | Runtime time warp: SimConfig.time_warp, monotonic clock, ride timers, panel | backend | B08, B11, W03 | `internal/simulator/**` (clock, engine, simconfig), `internal/rideapi/**`, `cmd/rideapi/**`, `web/panel/src/features/sim/**`, `web/panel/src/lib/contracts.ts` |
| [W01](tasks/W01-panel-map.md) | Panel: scaffold, server-side API, live map | web | F01 | `web/panel/**` (base, map, WS client) |
| [W02](tasks/W02-panel-rides.md) | Panel: request ride, offers, cycle, mode | web | W01 | `web/panel/src/features/rides/**` |
| [W03](tasks/W03-panel-sim-tests.md) | Panel: simulator controls and tests tab | web | W01 | `web/panel/src/features/sim/**` |
| [Q01](tasks/Q01-e2e.md) | E2E tests for critical scenarios | quality | M4 | `tests/e2e/**`, `make e2e` and `make chaos-*` targets |
| [Q02](tasks/Q02-load.md) | Load tests with k6 | quality | B01, B08 | `loadtest/**` |
| [Q03](tasks/Q03-dashboards.md) | Grafana dashboards and alerts | quality | I07 | `deploy/observability/dashboards/**`, `deploy/observability/rules/**` |

## Extras (after M5)

Seven follow-up tasks implemented in parallel on the `extras` track. All are merged.

| ID | Title | PR |
|---|---|---|
| [E01](tasks/E01-cancel-dialog.md) | Cancel dialog and reject confirmation in the panel | #43 |
| [E02](tasks/E02-dlq-replay.md) | DLQ inspection and replay | #49 |
| [E03](tasks/E03-fault-injection.md) | Fault injection from the panel | #48 |
| [E04](tasks/E04-schema-registry.md) | Redpanda Schema Registry for the domain topics | #46 |
| [E05](tasks/E05-search-attributes.md) | Temporal Search Attributes for rides | #45 |
| [E06](tasks/E06-idempotency-demo.md) | Demonstrable idempotency in the panel | #47 |
| [E07](tasks/E07-rate-limiting.md) | Rate limiting and backpressure in the HTTP services | #44 |

## Task file format

```markdown
---
id: B05
title: Activities de matching
track: backend
status: todo            # todo | in_progress | blocked | review | done
assignee: ""
depends_on: [F02]
contracts: [temporal.md, database.md, valkey.md]
---

## Context             why it exists and where it fits
## Objective           the result in one or two sentences
## Scope               in / out
## Files               what it can create or change
## Specification       detailed, with exact contract names
## Metrics and logs    required names
## Acceptance criteria verifiable checklist
## How to test         commands
## Pitfalls            likely errors and how to avoid them
## Implementer notes   (filled in by whoever implements it)
```
