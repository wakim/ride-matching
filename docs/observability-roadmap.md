# Observability roadmap for AI agents

How to make the system easier for an AI agent to debug. Roadmap and status tracker: several Phase 0 items, the MCP config and observability additions have landed in the working tree, and each item marks what is done and what remains. Grounded in what exists today (metrics with exemplars on admin `:9090` and log-derived counters from Alloy on disk-backed Prometheus, OTLP traces through tail-sampled Collector to Tempo, JSON logs via Alloy to Loki, Prometheus/Tempo/Loki/Pyroscope persisted on `local-path` PVCs, Grafana with `prometheus`/`tempo`/`loki`/`pyroscope` datasources, dashboards, alert rules and SLO burn-rate rules in `deploy/observability/`, Alertmanager with a null receiver, Pyroscope continuous profiling from dev-only pprof, read-only MCP config in `opencode.json` and `docs/mcp.md` for Grafana, Kubernetes, Postgres and Temporal) and in the gaps listed below.

## Goal and principle

**Goal:** an agent that has never seen this cluster can answer "which ride failed, why, on which pod, and which dependency caused it" in a few minutes, using typed tools and the same data humans use.

**Principle:** agents need low-friction, typed access to good data. MCP is access, not data. Wiring an MCP server to spans that lack `ride_id` or to a dead-end pipeline only makes bad data faster to reach. Phase 0 fixes the data before Phase 1 opens the doors.

Two rules follow from this:

- **Data first, access second.** Every work item must make an answer possible without a human reading logs; MCP servers, runbooks and scripts only remove the friction of reaching it.
- **Read-only by default.** Agents get read access (query, logs, events, histories, read-only SQL). Mutations stay with humans and with the existing `make chaos-*` / `make dlq-replay` targets.

Where we stand:

| Signal | Exists | Gap |
|---|---|---|
| Metrics | Prometheus (`rm_*`), 7d retention on a 2Gi `local-path` PVC, alert rules (`ride-matching` and `ride-matching.slo`: 30 recording rules, 21 alerts), dashboards, HTTP request-duration exemplars carrying `trace_id`, `/metrics` as OpenMetrics, Alloy log-derived counters `rm_log_lines_total`/`rm_log_errors_total` remote-written to Prometheus, Alertmanager enabled (null receiver, UI on `localhost:9093` via `make forwards`) | no Grafana exemplar-to-Tempo click-through check yet; no SLO dashboard (attainment/remaining budget) and no live verification of SLO rules; log-derived counters not yet dashboarded/alerted; no live verification of PVC survival across restarts |
| Traces | OTel to Collector with tail sampling to Tempo, 7d retention on a 1Gi `local-path` PVC, service graph/span metrics, domain attributes and Kafka offsets on produce/consume spans | no live verification of sampled volume or trace completeness; Collector keeps 100% of error/slow/`ride_id` traces and 20% of the rest, so Tempo metrics-generator/span metrics only see sampled traces (counts undercount and latency/error distributions are skewed); tail sampling assumes a single Collector replica |
| Logs | JSON stdout -> Alloy -> Loki, 7d retention on a 2Gi `local-path` PVC, trace correlation, single log path (Collector logs pipeline and `debug` exporter removed), log-derived counters `rm_log_lines_total`/`rm_log_errors_total` (labels `namespace`, `pod`, `container`, `service`, `level`) | log-derived counters not yet dashboarded/alerted and not live-verified; no external notification path (Alertmanager null receiver) |
| Profiles | Pyroscope 2.5.1 in `rm-obs` (service port 4040, 2Gi PVC, 72h retention), Grafana datasource UID `pyroscope`, Alloy scrapes Go pprof from service pods' admin `:9090` every 30s; dev-only pprof when `DEV_MODE=true` | only `rideapi` sets `DEV_MODE=true`, so other service pods are discovered but their pprof endpoints return 404 until `DEV_MODE` is enabled; no pod-level label or drill-down verification; no span-to-profile links; no live verification |
| Access | Grafana, Alertmanager UI (9093), Pyroscope UI (4040), Temporal UI, Redpanda Console, `kubectl`, Postgres NodePort 15432; read-only Grafana, Kubernetes, Postgres (DBHub 2.2.0, role `mcp_ro`) and Temporal (`temporal-mcp` v0.0.8, port-forward 7233) MCP documented in `docs/mcp.md` and registered in `opencode.json` (Grafana connected; Kubernetes needs the documented kubeconfig/TOML/RBAC; Postgres/Temporal need the documented manual setup) | Kubernetes MCP not usable until RBAC/kubeconfig/TOML are applied; Postgres/Temporal MCP not live-verified; no Kafka/Redpanda host-side MCP (fallback only, broker not reachable from host); no triage script |

## Phase 0: make the data answerable

### P0.1 Domain attributes on spans (M) — done (working tree)

- **Problem:** traces show service, HTTP route and latency, but not which ride, driver or offer a span belongs to, nor the Kafka partition/offset. An agent cannot start from a `ride_id`.
- **Change:** add `ride_id`, `driver_id`, `offer_id`, `event_id`, `workflow_id`, `update_id` and Kafka `topic`/`partition`/`offset` to the relevant spans and link errors to the domain IDs. Keep them off Prometheus labels and off high-volume location-tick spans unless sampled.
- **Files/areas:** `internal/platform/otelx` (attribute helpers), `internal/platform/kafkax` (consume/produce spans with topic/partition/offset), `internal/platform/temporalx`, span creation in `internal/ride`, `internal/location`, `internal/gateway`, `internal/relay`.
- **Payoff:** Tempo search by `ride_id` returns the whole ride across services; failures carry the entities needed to reproduce.
- **Risk:** attribute cardinality grows Tempo index size; avoid adding attributes to per-position spans for every driver. The location processor creates its `processor.trip.apply` span lazily with explicit timestamps and only for meaningful outcomes (script/init errors, trip initialization or phase transition, geofence confirmations code 1/2, unexpected script code); plain per-tick positions (code 0/-1) emit no apply span, and the span is parented to the record's extracted trace context. Per-position consume traffic still scales with tick volume; see P2.3.
- **Status:** domain attributes are implemented across ride activities, location processor, Kafka produce/consume, relay, gateway and rideapi; pgx spans carry `db.operation` and `db.namespace`.
- **Acceptance:** a TraceQL query `{ span.ride_id = "<id>" }` returns spans from Ride API, worker, processor, gateway and relay for one ride, with Kafka offsets on produce/consume spans; processor span volume (consume spans plus meaningful `processor.trip.apply` spans) is checked against the P2.3 sampling target.

### P0.2 Metric exemplars to traces (S) — partially done (working tree)

- **Problem:** a latency spike on a dashboard is a dead end; you cannot click through to the slow request's trace.
- **Change:** attach the active `trace_id` as an exemplar on `rm_http_request_duration_seconds`, Kafka/batch duration and workflow activity histograms; configure the Prometheus datasource with `exemplarTraceIdDestinations` pointing at Tempo.
- **Files/areas:** `internal/platform/httpx` middleware, service metric registration in `internal/*`, `deploy/observability/kps-values.yaml` (datasource config).
- **Payoff:** Grafana histogram spike to exact trace in one click, no manual time-range search.
- **Risk:** exemplars are dropped if metrics pass through the Collector or remote-write without exemplar support; verify on native scrape.
- **Status:** HTTP request-duration exemplars carry `trace_id` and `/metrics` is served as OpenMetrics. Remaining: Prometheus datasource `exemplarTraceIdDestinations` link to Tempo, exemplars on Kafka/batch/activity histograms if still needed, and the Grafana click-through check.
- **Acceptance:** a Grafana panel shows exemplar dots on request latency and clicking one opens the corresponding Tempo trace.

### P0.3 Dev-only pprof on admin port (S) — done (working tree)

- **Problem:** services are distroless and expose only `/healthz`, `/readyz`, `/metrics`, so CPU or goroutine blowups during lag cannot be inspected.
- **Change:** mount `/debug/pprof/*` on the admin mux only when `DEV_MODE=true`; document the port-forward command. Keep it off the public service port.
- **Files/areas:** `internal/platform/httpx` (`Admin`), `internal/platform/config`, `docs/debugging.md` (runbook: endpoint and port-forward), `deploy/kind/README.md`.
- **Payoff:** immediate goroutine, heap and CPU profiles for a stuck pod.
- **Risk:** profile endpoints leak memory contents if `DEV_MODE` is enabled in a shared environment; gate strictly and log at startup.
- **Status:** `Admin.EnableProfiling` mounts `/debug/pprof/*` on the admin mux only when `DEV_MODE=true` (not on the public port); documented in `docs/debugging.md` (section 3.11). `docs/contracts/config.md` only mentions `DEV_MODE` enabling `/debug` endpoints generically and does not list the pprof route or its gating.
- **Acceptance:** `curl` to `/debug/pprof/goroutine?debug=1` through a port-forward returns data with `DEV_MODE=true`, and 404 with `DEV_MODE=false`.

### P0.4 Collector logs pipeline cleanup (S) — done (working tree)

- **Problem:** the Collector has a `logs` pipeline `otlp -> debug`, a dead end; logs already flow via Alloy to Loki (ADR-11), and a reader may assume OTLP logs are stored.
- **Change:** remove the unused logs pipeline and the `debug` exporter from the active config, or route OTLP logs to Loki if a service starts sending them. State the single log path in the runbook.
- **Files/areas:** `deploy/observability/otel-collector-values.yaml`.
- **Payoff:** no phantom log path; less noise and CPU in the Collector.
- **Risk:** low; if an app emits OTLP logs later they are dropped, so document the decision.
- **Status:** the `logs` pipeline and `debug` exporter are removed from `deploy/observability/otel-collector-values.yaml`; the single path is stdout -> Alloy -> Loki.
- **Acceptance:** Collector starts clean with no dead-end exporter; logs for a known request are still queryable in Loki by `trace_id`.

### P0.5 Retention and persistence (M) — partially done (working tree)

- **Problem:** Tempo and Loki run on `emptyDir` with 24h retention and Prometheus 2d, so a pod restart erases evidence and yesterday's incident cannot be compared with today's.
- **Change:** add a storage class or hostPath-backed PVCs for Tempo, Loki and Prometheus; raise retention (for example 7d for traces/logs, 15d for metrics) within a documented laptop disk budget. Keep compaction and retention enabled and set volume sizes.
- **Files/areas:** `deploy/observability/tempo-values.yaml`, `loki-values.yaml`, `kps-values.yaml`, `deploy/kind/dev.sh` (storage provisioning and disk notes), `deploy/kind/README.md`.
- **Payoff:** post-restart and day-over-day debugging; agents can read an incident from last week.
- **Risk:** disk pressure on the kind node; cap retention and PVC sizes, document cleanup (`make down` removes the cluster).
- **Status:** `dev.sh` installs `local-path-provisioner` 0.0.39 as the default `local-path` StorageClass; Prometheus (2Gi), Tempo (1Gi) and Loki (2Gi) now use PVCs with 7d retention. PVC sizes and the "lost with the cluster" caveat are documented in `deploy/kind/README.md`. Not yet live-verified that a component restart preserves earlier data, and the disk budget is capped by the PVC sizes but not yet measured against observed usage; metric retention stays 7d (not extended to 15d).
- **Acceptance:** restarting Loki/Tempo/Prometheus preserves earlier data; a trace and a log line older than 24h are still returned; documented disk budget matches observed usage.

## Phase 1: remove access friction

### P1.1 Grafana MCP, read-only (M) — partially done (config/docs)

- **Problem:** no observability MCP is connected; an agent must hand-craft PromQL, LogQL and TraceQL and HTTP calls to Grafana.
- **Change:** run `mcp-grafana` (or equivalent) against Grafana with a read-only service account token (Viewer), exposing query, dashboard, alert and datasource tools, no mutation tools. Document connection in the agent setup and runbook.
- **Files/areas:** new manifest under `deploy/observability/` (or `deploy/kind/`), Grafana service account provisioning in `kps-values.yaml`, MCP client config, runbook.
- **Payoff:** typed dashboard search, PromQL, LogQL and Tempo queries without guessing URLs or auth.
- **Risk:** write tools or admin credentials leaking to an agent; disable write tools, use Viewer token, keep the endpoint cluster-local or behind port-forward.
- **Status:** read-only `mcp-grafana` is registered in `opencode.json` and documented in `docs/mcp.md` (Viewer token, `--disable-write --disable-api`); Grafana MCP is connected. Service-account provisioning in manifests/values and the acceptance checks remain.
- **Acceptance:** an agent lists dashboards, runs one PromQL, one LogQL and one TraceQL query successfully, and is denied any dashboard/alert mutation.

### P1.2 Kubernetes MCP, read-only (M) — partially done (config/docs)

- **Problem:** pod status, restart counts, events, `kubectl top` and logs are only reachable through shell and a human-crafted `kubectl` context.
- **Change:** connect a Kubernetes MCP with a dedicated read-only ServiceAccount/ClusterRole: `get/list/watch` on pods, pods/log, events, deployments, statefulsets, replicasets, nodes, metrics; deny secrets, `exec`, create, update, delete. Point it at `kind-rm`.
- **Files/areas:** new RBAC and manifest under `deploy/observability/` or `deploy/kind/`, MCP client config, runbook.
- **Payoff:** "which pod restarted, why, and what did it log" becomes a typed call instead of a sequence of shell commands.
- **Risk:** secrets or env values exposed through describe/list; restrict resources and never grant secret access.
- **Status:** read-only `kubernetes-mcp-server` is registered in `opencode.json`; `docs/mcp.md` documents the RBAC, kubeconfig and TOML setup. It connects only after those manual steps are applied.
- **Acceptance:** an agent reports which pod restarted/OOMKilled with events and recent logs, and calls to delete, exec or read Secrets fail.

### P1.3 Debugging runbook for agents (S) — in progress (separate change)

- **Problem:** each failure mode is diagnosed with different tools (Grafana, Temporal UI, Postgres, `rpk`, DLQ Make target) and that knowledge lives in human heads.
- **Change:** write `docs/observability-runbook.md`: the 5 standard questions, symptoms, exact clicks/queries/MCP calls, expected values and escalation. Cover dashboard UIDs, Loki `| json` filters by `ride_id`/`trace_id`, Tempo TraceQL, workflow history, outbox/fence SQL, consumer lag, `make dlq-list`.
- **Files/areas:** new `docs/observability-runbook.md`, linked from `README.md` and this document.
- **Payoff:** an agent follows a deterministic path instead of rediscovering the stack; runbook gaps surface as failed acceptance runs.
- **Risk:** drift from the cluster; add a check that referenced dashboards, queries and Make targets still exist.
- **Status:** being written separately as `docs/debugging.md`.
- **Acceptance:** a context-free agent answers all 5 standard questions using only the runbook within the target times below.

### P1.4 Postgres, Kafka and Temporal access (M)

- **Problem:** Postgres is a NodePort with the application superuser, Kafka only through `kubectl exec redpanda-0 -- rpk` or Console, Temporal only through the UI; each is a separate manual path and none is safe for agents.
- **Change:** create a read-only Postgres role (`SELECT` on rides, drivers, outbox, and fence columns) and document connection; wrap Kafka reads (consumer-group lag, topic tail, DLQ list) and Temporal reads (workflow history, describe, list) as documented Make targets or read-only MCP tools. Prefer typed MCP tools where an official read-only server exists.
- **Files/areas:** `db/` read-only role migration or bootstrap in `deploy/kind/`, `Makefile` targets, `docs/contracts/config.md` and `database.md` notes, runbook.
- **Payoff:** an agent checks outbox pending rows, fence values, processor/gateway lag and a ride's workflow history without `kubectl exec` or write risk.
- **Risk:** write access to fence/outbox tables or destructive Kafka commands; enforce read-only credentials and avoid admin tokens.
- **Status:** Postgres and Temporal read-only MCP access is documented in `docs/mcp.md` and registered in `opencode.json`: Postgres via DBHub 2.2.0 (`@bytebase/dbhub`, read-only role `mcp_ro`, `MCP_POSTGRES_DSN` on `localhost:15432`), Temporal via `temporal-mcp` v0.0.8 (read-only, requires port-forward `7233`). Kafka/Redpanda has no verified host-side MCP server and is documented as CLI/Console/`make dlq-*` fallback only (broker not reachable from host). Role/config provisioning is manual by the operator, the Temporal `state` query remains UI/CLI, and none of this is live-verified yet; Kafka access stays fallback-only.
- **Acceptance:** an agent shows pending outbox rows for a ride, lag for the `processor` and `gateway-*` groups, and the workflow event history of a ride, with all writes rejected.

## Phase 2: deepen signal and automate triage

### P2.1 Continuous profiling with Pyroscope (L)

- **Problem:** pprof is per-pod and manual; sustained CPU, memory and goroutine trends across pods are invisible.
- **Change:** deploy Pyroscope in `rm-obs` and ship profiles from Go services (SDK push or Alloy ebpf/pull) labeled by service and pod; add a Grafana Pyroscope datasource and optional span-to-profile links.
- **Files/areas:** `deploy/observability/` (Pyroscope values, datasource), `deploy/kind/dev.sh`, service `main`/`otelx` profiling init, `docs/conventions.md`.
- **Payoff:** see which function or lock causes lag or GC pauses, not just that a pod is hot.
- **Risk:** CPU/memory overhead on a laptop cluster; use low sample rate and per-service enablement.
- **Status:** Pyroscope 2.5.1 is deployed in `rm-obs` (`deploy/observability/pyroscope-values.yaml`, service port 4040, 2Gi PVC, 72h retention) with Grafana datasource UID `pyroscope`; Alloy scrapes Go pprof profiles from service pods' admin port `:9090` every 30s. Only `rideapi` currently sets `DEV_MODE=true`, so other services' `/debug/pprof/*` return 404 until `DEV_MODE` (and `DEV_JWT_SECRET`) is enabled in their values; profiles carry `service_name`/`namespace` labels but pod-level drill-down and span-to-profile links are not verified. Acceptance (flame graphs for every Go service, live-verified) is not met yet.
- **Acceptance:** flame graphs for each Go service over the last hour in Grafana, with labels allowing drill-down to one pod.

### P2.2 SLOs and error budgets (M)

- **Problem:** dashboards and alerts are metric-centric; there is no agreed definition of "healthy" per journey or a budget for judging whether an incident matters.
- **Change:** define SLIs from existing `rm_*` metrics (ride request success, match latency, geofence-to-Update latency, ride-event delivery, DLQ rate), add recording rules, an SLO dashboard (attainment and remaining budget) and burn-rate alert rules. Start as review-only since Alertmanager is disabled.
- **Files/areas:** `deploy/observability/rules/ride-matching.yaml`, new dashboard JSON in `deploy/observability/dashboards/`, `deploy/observability/rules/tests/`.
- **Payoff:** an agent and a human share one severity scale; "is it broken?" becomes a budget lookup.
- **Risk:** poorly chosen SLOs create noisy alerts; review thresholds with existing E2E/load results before enabling alerts.
- **Status:** `deploy/observability/rules/ride-matching.yaml` has the `ride-matching.slo` group with 30 recording rules (`rm:slo_http_availability|http_latency|ride_completion:error_ratio` and `:burn_rate` over 5m/30m/1h/6h/3d) and 9 alerts (`RmSloHttpAvailability|HttpLatency|RideCompletion` x `FastBurn`/`SlowBurn`/`BudgetExhausted`). Targets: HTTP availability 99.5%, HTTP latency 99% under 500ms, ride completion 95%, all over 28d. PromQL unit tests are in `deploy/observability/rules/tests/ride-matching.test.yaml` but were not executed because `promtool` is not installed. Alertmanager is now enabled with a null receiver (UI on `localhost:9093` via `make forwards`; no external notifications). Remaining: an SLO dashboard with attainment/error budget, `promtool test` execution and a simulated live failure check.
- **Acceptance:** dashboard shows attainment and remaining error budget per SLI; rules pass `promtool test` and fire on a simulated failure.

### P2.3 Sampling strategy (M)

- **Problem:** every service uses `ParentBased(AlwaysSample)`; per-position Kafka traffic and simulator ticks will exceed a single-node Tempo, and retention growth makes it worse.
- **Change:** keep head sampling for high-volume location/tick traffic at a low fixed ratio, and add tail sampling at the Collector: keep 100% of traces with errors, slow spans or ride lifecycle events, drop the rest after a decision window. Keep trace context propagation intact.
- **Files/areas:** `internal/platform/otelx/otelx.go`, `deploy/observability/otel-collector-values.yaml`, `tempo-values.yaml`, runbook notes on what is guaranteed kept.
- **Payoff:** traces stay affordable and searchable for failures instead of degrading Tempo for everything.
- **Risk:** tail sampling needs correct routing and can drop a trace the agent wanted; never sample errors, slow spans or workflow-boundary traces, and document the policy.
- **Status:** tail sampling is configured in `deploy/observability/otel-collector-values.yaml` with `decision_wait: 10s` and policies keeping 100% of traces with an error span, trace duration `>=2s`, or a non-empty `ride_id` attribute, plus 20% of the rest (`baseline-20-percent`). SDK sampling is unchanged (`ParentBased(AlwaysSample)`), so this only changes what Tempo stores; it assumes the single Collector replica. Consequences: a missing Tempo trace may simply have been sampled out, and Tempo's metrics-generator/span metrics only see sampled traces. The acceptance measurements (span volume drop, forced-error/slow trace completeness) were not live-verified.
- **Acceptance:** measured span volume drops to the agreed target while a forced error and a slow request still produce complete traces found by `ride_id`.

### P2.4 Log-based metrics (S)

- **Problem:** some domain failures exist only as log lines (validation rejects, specific activity errors), so they cannot be alerted on or charted without LogQL.
- **Change:** where a counter is cheap, add an explicit `rm_*` counter in code; only derive metrics from Loki logs (ruler) for the remaining cases, with low-cardinality labels (`service`, `reason`), never `ride_id`.
- **Files/areas:** service instrumentation for new counters, `deploy/observability/loki-values.yaml` (ruler if used), `rules/ride-matching.yaml`, dashboards.
- **Payoff:** previously invisible failures become SLO inputs and alertable signals.
- **Risk:** brittle regexes and label cardinality explosion; prefer code counters over parsing, cap label values.
- **Status:** Alloy's `loki.process` emits `rm_log_lines_total` (every tailed line) and `rm_log_errors_total` (lines whose level is `ERROR`/`FATAL`) with labels inherited from the stream (`namespace`, `pod`, `container`, `service`, `level`; no `trace_id`/`ride_id`) and remote-writes them to Prometheus at `http://kps-prometheus.rm-obs.svc:9090/api/v1/write`. Remaining: expose at least one of them on a dashboard and alert rule, and live-verify metric names and labels.
- **Acceptance:** at least one new log-derived or explicit counter appears on a dashboard and alert rule with no high-cardinality labels.

### P2.5 Cost and retention budget (S)

- **Problem:** added retention, exemplars, profiles and sampling can silently exceed the laptop's CPU, memory and disk.
- **Change:** document a per-signal resource and retention budget (Prometheus, Tempo, Loki, Pyroscope, Collector), set explicit limits and scrape/cardinality filters, and add a small check for disk usage and series count.
- **Files/areas:** `deploy/observability/*-values.yaml`, `deploy/kind/README.md`, runbook.
- **Payoff:** the stack stays usable during long test sessions; agents do not hit timeouts from an overloaded observability namespace.
- **Risk:** trimming too aggressively loses evidence; budget must follow the success measurements below.
- **Status:** PVC sizes and retention caps are fixed in the values files (Prometheus 2Gi/7d, Tempo 1Gi/7d, Loki 2Gi/7d, Pyroscope 2Gi/72h) and documented in `deploy/kind/README.md`; no measured resource/disk budget table or usage check yet.
- **Acceptance:** budget table published; observed memory, CPU and disk stay inside it; retention limits enforced in config.

### P2.6 Agent triage script (L)

- **Problem:** even with MCP and runbook, every triage repeats the same evidence gathering across Grafana, Kubernetes, Postgres, Kafka and Temporal.
- **Change:** add a read-only script (or Make target) that takes a `ride_id` or a symptom and returns a single structured report: recent spans, correlated logs, pod state/events, workflow status, outbox/fence rows, consumer lag, DLQ hits and the suspected failing stage. Build it on the MCP tools and SQL from Phase 1, not on a second query layer.
- **Files/areas:** new `scripts/` entry and `Makefile` target, runbook section, MCP/tool configuration.
- **Payoff:** one call produces the evidence bundle; triage time and missed steps drop; output is stable for tests.
- **Risk:** brittle APIs or duplicated logic; keep queries thin, reuse runbook queries, fail loudly on missing access.
- **Acceptance:** given a ride stuck in matching, a stuck outbox and a gateway DLQ case, the script identifies the failing stage and evidence in each without manual steps.

## How we measure success

Time an agent with no prior context to answer the 5 standard questions using only the runbook and MCP tools. Baseline today is measured manually once before Phase 1; targets are after Phase 1, tightened after Phase 2.

| # | Question | Today | Target | Evidence it must cite |
|---|---|---|---|---|
| 1 | Which rides are failing or stalled right now? | manual dashboards and SQL | < 2 min | PromQL/LogQL result or SQL rows with `ride_id` |
| 2 | Why did ride X fail or stall? | manual trace and log hunt | < 3 min | trace span with error or stage, matching logs |
| 3 | Which pod/instance handled it? | `kubectl` and Grafana guesswork | < 1 min | pod name from trace resource or logs |
| 4 | Which dependency caused it (Postgres, Valkey, Kafka, Temporal, OSRM)? | experience and cross-checking | < 2 min | dependency span, latency, lag or fence/outbox evidence |
| 5 | Is it new or ongoing since a deploy? | compare by hand | < 2 min | time series or event timeline around rollout |

Secondary measures: number of tool calls and hand-written queries per answer (should fall after Phase 1), share of questions answered without shell access, and count of runbook gaps found per trial. Any trial that exceeds target creates a work item in the relevant phase.

## Out of scope

No code, manifests, contracts or Makefile changes in this document. Each work item should become its own task with its own acceptance check; contract changes (`docs/contracts/config.md`, attribute names, new endpoints) must land in the same PR as the code that needs them.
