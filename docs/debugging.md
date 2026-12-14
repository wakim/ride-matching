# Debugging runbook

Symptom-first runbook for an AI agent or a human debugging this repository's
kind cluster. It assumes the stack is up (`make up`) and the hosts entries from
`make hosts` are present; every query is read-only unless marked otherwise.

> Verification note (2026-12-14): the PromQL, LogQL and TraceQL below were
> checked against the dashboard JSON in `deploy/observability/dashboards/`, the
> alert rules in `deploy/observability/rules/ride-matching.yaml`, the contracts
> in `docs/contracts/` and the Go source. They were **not executed against a live
> cluster** while writing this revision, because `grafana.rm.local` did not
> resolve in the authoring environment. `promtool` is also not installed in the
> authoring environment, so the PromQL unit tests in
> `deploy/observability/rules/tests/ride-matching.test.yaml` were not executed.
> Treat the syntax as repository-verified and confirm result shapes on the
> running cluster.

## 1. Get oriented in 5 minutes

### Where each signal lives

| Signal | Path | Store / retention | Main entry point |
|---|---|---|---|
| Metrics | Every Go service admin port `:9090`, `/metrics` (OpenMetrics, `rm_*` prefix, label `service`) -> Prometheus; also Redpanda, Valkey, Temporal, Collector, node-exporter, kube-state-metrics; Alloy log-derived counters `rm_log_lines_total`/`rm_log_errors_total` remote-written to Prometheus | Prometheus, 7d on a 2Gi `local-path` PVC | Grafana datasource UID `prometheus`; dashboard UIDs `rm-overview`, `rm-matching`, `rm-kafka-lag`, `rm-locks-fence`, `rm-gateway`, `rm-simulator`; SLO recording rules `rm:slo_*` |
| Traces | OTel SDK -> Collector (tail sampling) -> Tempo; W3C `traceparent` over HTTP and Kafka headers | Tempo, 7d on a 1Gi `local-path` PVC; sampled (see §6) | Grafana datasource UID `tempo` |
| Logs | JSON on stdout (`internal/platform/logx`) -> Alloy -> Loki; only low-cardinality labels are indexed (`namespace`, `pod`, `container`, `service`, `level`); `trace_id`, `ride_id`, `driver_id` are structured metadata | Loki, 7d on a 2Gi `local-path` PVC | Grafana datasource UID `loki`; parse lines with `| json` |
| Profiles | Pyroscope 2.5.1 (Alloy scrapes Go pprof from admin `:9090` every 30s; only pods with `DEV_MODE=true` answer, currently `rideapi`); per-pod `/debug/pprof/` on admin `:9090` **only when `DEV_MODE=true`** | Pyroscope, 72h on a 2Gi `local-path` PVC | Grafana datasource UID `pyroscope`; Pyroscope UI `http://localhost:4040` via `make forwards` or port-forward `svc/pyroscope 4040:4040`; `go tool pprof` for on-demand |
| Alerts | `PrometheusRule` `ride-matching` in `rm-obs` (groups `ride-matching` and `ride-matching.slo`) | Prometheus, Grafana and Alertmanager (null receiver: **no external notifications**); Alertmanager UI `http://localhost:9093` via `make forwards` | `ALERTS{alertstate="firing"}`; Alertmanager UI or `kubectl -n rm-obs port-forward svc/kps-alertmanager 9093:9093` |
| State | Postgres `rm` on `localhost:15432` (`postgres://rm:rm@localhost:15432/rm?sslmode=disable`); Temporal UI `http://temporal.rm.local:8000`; Redpanda Console `http://redpanda.rm.local:8000`; Valkey `valkey.rm-infra.svc:6379` | Postgres/Temporal/Redpanda are sources of truth | SQL / Temporal UI / `rpk` / WebSocket / Valkey (cache only) |

Access:

- Grafana: `http://grafana.rm.local:8000` (`admin/admin`), datasource UIDs
  `prometheus`, `tempo`, `loki`, `pyroscope`. Read-only MCP servers for
  Grafana, Kubernetes, Postgres and Temporal are documented in
  [docs/mcp.md](mcp.md); when their tools are present in the session, prefer
  them for querying, pod inspection, read-only SQL and workflow history/search.
  Kafka has no host-side MCP server (fallback below). Shell/API/psql/rpk
  fallbacks are in the same document.
- Alertmanager: `http://localhost:9093` with `make forwards`
  (`kubectl -n rm-obs port-forward svc/kps-alertmanager 9093:9093` otherwise).
  It routes everything to the `null` receiver: alerts are visible there and in
  Prometheus/Grafana, but no external notification leaves the cluster.
- Pyroscope: UI `http://localhost:4040` with `make forwards`
  (`kubectl -n rm-obs port-forward svc/pyroscope 4040:4040` otherwise), or
  Grafana Explore with the `pyroscope` datasource.
- Temporal UI: `http://temporal.rm.local:8000` (namespace `default`); the
  read-only `temporal` MCP server needs
  `kubectl -n rm-infra port-forward svc/temporal-frontend 7233:7233`, and the
  `state` query remains UI/Temporal CLI only.
- Redpanda Console: `http://redpanda.rm.local:8000`. Kafka is not reachable
  from the host; use Console or
  `kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk ...`.
- Panel: `http://panel.rm.local:8000`.
- Postgres: NodePort on `localhost:15432`; any SQL client, `psql` in
  examples, or the read-only `postgres` MCP server (DBHub, role `mcp_ro`;
  see [docs/mcp.md](mcp.md)).

### The 5-minute loop

1. **Is something broken now?** Check firing alerts and pod state:
   ```promql
   ALERTS{alertstate="firing"}
   ```
   ```bash
   kubectl -n rm get pods -o wide
   ```
   Open `rm-overview` in Grafana. If the question is "why is this one ride
   broken", get its `ride_id` (next section), not a dashboard average.
2. **Find the ride.** Get `ride_id` from the panel/API response, the database
   (`rides`), or logs. `offer_id` has the form `<ride_id>:<seq>`.
3. **Follow the trace.** In Tempo (Grafana Explore, UID `tempo`):
   ```traceql
   { span.ride_id = "<ride_id>" }
   ```
   Widen the time range if needed (Tempo keeps 7d; the MCP search defaults to 1h).
   Tail sampling keeps 100% of error/slow (`>=2s`)/`ride_id` traces and only
   20% of the rest, with a 10s `decision_wait`; a trace that just ended may not
   be stored yet, and a missing trace may simply have been sampled (see §4 and
   §6).
4. **Read the logs for the same trace or ride:**
   ```logql
   { namespace="rm" } | json | trace_id="<trace_id>"
   { namespace="rm" } | json | ride_id="<ride_id>"
   ```
5. **Confirm against the source of truth.** Postgres row(s) (`execute_sql` on
   the `postgres` MCP server, or psql), Temporal workflow `ride-<ride_id>`
   (`get_workflows`/`get_workflow_history_summary` on the `temporal` MCP
   server, query `state` in the UI), outbox and offers. Valkey is a cache, not
   a source of truth.

Correlation path:

```text
HTTP request (W3C traceparent) -> rideapi HTTP span -> Temporal start/Update
  -> worker activity span (ride_id, workflow_id, driver_id, offer_id)
  -> Postgres/outbox (traceparent stored per event)
  -> relay.publish span (continues outbox traceparent) -> Kafka ride-events (keeps outbox traceparent header)
  -> gateway kafka.consume span (same trace; child of the stored outbox traceparent, sibling of relay.publish)
     (simulator consumes ride-events with no group and emits no consume span)
Logs: slog JSON gets trace_id/span_id from the active span; ride_id/driver_id when present.
Loki: {namespace="rm"} | json | trace_id="<trace_id>"  <->  Tempo trace <trace_id>
Grafana Loki datasource derives a TraceID link from "trace_id":"<hex>" to Tempo.
```

## 2. Start here: symptom -> first signal -> exact query/command

| Symptom | First signal | Exact query / command |
|---|---|---|
| Anything, first check | Alerts + pods | PromQL `ALERTS{alertstate="firing"}`; `kubectl -n rm get pods -o wide` |
| SLO burn-rate alert (`RmSlo*`) | `ALERTS` + SLO recording rule | `ALERTS{alertname=~"RmSlo.*"}`; `rm:slo_http_availability:burn_rate1h{service="<svc>"}` (likewise `http_latency`, `ride_completion`) |
| Ride stuck in a state | Postgres `rides`, then trace | `SELECT id,status,mode,driver_id,fence,version,updated_at FROM rides WHERE id='<ride_id>';` and `{ span.ride_id = "<ride_id>" }` |
| Ride rejected / no driver | Postgres `rides`/`offers`, matching metrics | Status `NO_DRIVER`; `sum by (result) (increase(rm_worker_offers_total[5m]))`; `sum by (result) (increase(rm_worker_reserve_total[5m]))` |
| Double-match suspicion | Fence/conflict metrics, then DB invariants | `sum(increase(rm_worker_fence_lost_total[5m]))`; `sum(increase(rm_sim_ride_conflicts_total[10m]))`; active-rides-per-driver SQL |
| Offer accepted but not assigned | `offers`/`rides` rows + worker log | `SELECT id,status FROM offers WHERE ride_id='<ride_id>' ORDER BY seq;`; LogQL `{ namespace="rm", service="worker" } \| json \| ride_id="<ride_id>"` |
| Processor lag or bad messages | Lag metric + processor logs | `sum(redpanda_kafka_consumer_group_lag_sum{redpanda_group="processor"})`; `sum(rate(rm_processor_bad_messages_total[5m]))`; LogQL `{ namespace="rm", service="processor" } \| json \| level=~"WARN\|ERROR"` |
| Worker not progressing / paused | Worker metrics + Temporal | `max(rm_worker_ready)`; `max(rm_worker_pause_active)`; `sum(increase(rm_worker_pause_blocked_total[5m]))`; Temporal UI `ride-<ride_id>` |
| Relay not publishing / outbox stuck | Relay metrics + `outbox` | `sum by (pod) (rm_relay_is_leader)`; `max(rm_relay_pending_rows)`; `max(rm_relay_oldest_pending_seconds)`; pending-outbox SQL |
| Gateway not pushing to panel | Gateway metrics + WebSocket logs | `sum by (result) (rate(rm_gateway_ride_events_total[1m]))`; `sum by (pod) (rm_gateway_connections)`; `{ namespace="rm", service="gateway" } \|= "websocket"` |
| DLQ event | Alert/metric, then DLQ tool | `sum(increase(rm_gateway_ride_events_total{result="dlq"}[5m]))`; `make dlq-list LIMIT=20` |
| Pod crashloop / OOM | kubectl | `kubectl -n rm get pods -o wide`; `kubectl -n rm describe pod <pod>`; `kubectl -n rm logs <pod> --previous --tail=100` |
| Latency spike | PromQL histogram + exemplar + pprof/Pyroscope | `histogram_quantile(0.95, sum by (le, service, route) (rate(rm_http_request_duration_seconds_bucket[5m])))`; click exemplar -> trace; pprof on admin `:9090` / Pyroscope (§3.11) |
| What changed since deploy? | Pod ages/events + rollout history | `kubectl -n rm get pods --sort-by=.metadata.creationTimestamp`; `kubectl -n rm rollout history deployment/<svc>`; `kubectl -n rm get events --sort-by=.lastTimestamp` |

## 3. Recipes

All SQL examples use:

```bash
psql "postgres://rm:rm@localhost:15432/rm?sslmode=disable"
```

Use `SELECT` only. When the read-only `postgres` MCP server is connected, send
the same queries to `execute_sql` (role `mcp_ro`, rows capped at 200) and use
`search_objects` to discover tables/columns; do not use the `rm` owner through
the agent. Simulated-clock seconds come from `sim_ts_ms`; `TIME_WARP` changes
workflow timers when a ride is created (rides in flight keep their `Timing`).

### 3.1 Ride stuck in a state

Check the authoritative row, the workflow state and the trace side by side.

```sql
SELECT id, passenger_id, status, mode, driver_id, fence, version,
       created_at, updated_at, now() - updated_at AS age
  FROM rides WHERE id = '<ride_id>';

SELECT id, driver_id, seq, round, fence, status, expires_at, created_at
  FROM offers WHERE ride_id = '<ride_id>' ORDER BY seq;

SELECT event_id, type, version, traceparent IS NOT NULL AS has_traceparent,
       created_at, published_at
  FROM outbox WHERE ride_id = '<ride_id>' ORDER BY created_at;
```

Temporal UI: namespace `default`, WorkflowID `ride-<ride_id>`, workflow type
`RideWorkflow`, query `state` -> `{Status, Sub, Round, CurrentOffer,
DriverID, Mode}`. With the read-only `temporal` MCP server (port-forward 7233,
see [docs/mcp.md](mcp.md)), use `get_workflows` (`workflow_id:
"ride-<ride_id>"`), `get_workflow_history_summary` and `get_task_queues`;
the `state` query remains UI/CLI only. Dev search (only when `DEV_MODE=true`
on rideapi) can list by search attribute:

```bash
curl -sS -H "Authorization: Bearer <ops-token>" \
  'http://rideapi.rm.local:8000/v1/dev/rides/search?query=RideID%3D%22<ride_id>%22'
```

Trace:

```traceql
{ span.ride_id = "<ride_id>" }
{ span.ride_id = "<ride_id>" && status = error }
```

Logs for the ride, then services in its trace:

```logql
{ namespace="rm" } | json | ride_id="<ride_id>"
{ namespace="rm", service="worker" } | json | ride_id="<ride_id>"
{ namespace="rm", service="rideapi" } | json | ride_id="<ride_id>"
```

By status:

- `REQUESTED`/`MATCHING`: worker activity spans (`CreateRide`,
  `FindCandidates`, `ReserveDriver`, `ExpireOffer`), check worker readiness
  and pause (3.6), offers and outbox. `Sub=OFFERING` means an offer is
  waiting for `answer-offer`; `Sub=CONFIRMING` means an accept/reject Update
  is executing.
- `ASSIGNED`: simulator must have received `DriverAssigned` from
  `ride-events` (check relay/outbox and simulator logs/trace with `ride_id`),
  and driver positions must arrive through ingest -> `locations` -> processor.
  Geofence: 50 m, `speed_kmh < 5`, 2 consecutive readings when `auto`.
- `ARRIVED`: wait for `start` Update (panel) or arrival timeout
  `ARRIVAL_WAIT_S`; in `manual` mode the processor skips auto updates
  (`rm_processor_updates_total{result="manual_skip"}`).
- `IN_PROGRESS`: processor accumulates distance from driver locations with
  `ride_id` and `phase="trip"`; check `trip:{ride_id}` hash (see 4) and
  `rm_processor_updates_total`.
- Terminal states should not advance; a stuck non-terminal row with no new
  spans usually means no events/positions are being delivered.

### 3.2 Ride rejected / no driver

Confirm terminal status and see whether offers were made and what happened:

```sql
SELECT id, status, mode, driver_id, version, created_at, updated_at
  FROM rides WHERE id = '<ride_id>';

SELECT id, driver_id, seq, round, fence, status, expires_at
  FROM offers WHERE ride_id = '<ride_id>' ORDER BY seq;

SELECT id, status, fence, offer_ride, updated_at
  FROM drivers WHERE id IN (
    SELECT driver_id FROM offers WHERE ride_id = '<ride_id>'
  );
```

Metrics:

```promql
sum by (result) (increase(rm_worker_offers_total[5m]))
sum by (result) (increase(rm_worker_reserve_total[5m]))
histogram_quantile(0.95, sum by (le) (rate(rm_worker_candidates_bucket[5m])))
histogram_quantile(0.95, sum by (le, result) (rate(rm_ride_matching_seconds_bucket[5m])))
sum by (status) (increase(rm_rides_finished_total[5m]))
```

Interpretation: `NO_DRIVER` is emitted by `MarkNoDriver` after
`MAX_ROUNDS` rounds without a confirmed driver. Common causes: no fresh
`AVAILABLE` drivers in `drivers:all` (stale `last_seen` > `DRIVER_STALE_S`
or processor lag/GEO empty), offers all `expired`/`rejected`/`lost`
(`rm_worker_offers_total`), or reservation contention
(`rm_worker_reserve_total{result=~"taken|lock_denied"}`). Check worker logs:

```logql
{ namespace="rm", service="worker" } | json | ride_id="<ride_id>"
{ namespace="rm", service="worker" } | json | level=~"WARN|ERROR"
```

Key messages: `driver reserved` (with `driver_id`, `offer_id`, `seq`,
`round`, `fence`), `lock denied`, `invalid state`, `fence lost`,
`activity already applied`. Trace:

```traceql
{ span.ride_id = "<ride_id>" }
{ resource.service.name = "worker" && span.activity = "MarkNoDriver" }
```

### 3.3 Double-match suspicion (fence lost, simulator conflicts)

Start with contention and conflict signals:

```promql
sum(increase(rm_worker_fence_lost_total[5m]))
sum by (activity) (increase(rm_worker_fenced_noop_total[5m]))
sum(increase(rm_worker_lock_denied_total[5m]))
sum(increase(rm_worker_lock_errors_total[5m]))
sum(increase(rm_sim_ride_conflicts_total[10m]))
sum by (activity) (increase(rm_worker_invalid_state_total[5m]))
```

Verify the database invariants (fence is in Postgres, the Valkey lock is only
an optimization):

```sql
-- More than one active ride for the same driver: must be empty.
SELECT driver_id, count(*), array_agg(id ORDER BY created_at) AS rides
  FROM rides
 WHERE driver_id IS NOT NULL
   AND status IN ('ASSIGNED','ARRIVED','IN_PROGRESS')
 GROUP BY driver_id HAVING count(*) > 1;

-- Non-available driver whose offer_ride is not an active/offered ride: should be empty.
SELECT d.id, d.status, d.fence, d.offer_ride, r.status AS ride_status
  FROM drivers d LEFT JOIN rides r ON r.id = d.offer_ride
 WHERE d.status <> 'AVAILABLE'
   AND (r.id IS NULL OR r.status NOT IN ('MATCHING','ASSIGNED','ARRIVED','IN_PROGRESS'));

-- Fence/ownership history for a suspect driver.
SELECT id, status, fence, offer_ride, updated_at FROM drivers WHERE id = <driver_id>;
SELECT id, ride_id, driver_id, seq, round, fence, status, expires_at
  FROM offers WHERE driver_id = <driver_id> ORDER BY created_at DESC LIMIT 20;
```

Logs:

```logql
{ namespace="rm", service="worker" } |= "fence lost"
{ namespace="rm", service="worker" } |= "fenced write affected 0 rows"
{ namespace="rm", service="worker" } |= "reserve paused before write"
{ namespace="rm", service="simulator" } |= "driver assigned while still on another ride"
{ namespace="rm", service="simulator" } | json | ride_id="<ride_id>"
```

The simulator conflict log carries `driver_id`, `ride_id`,
`previous_ride_id`. Trace the suspect confirmation/expiry:

```traceql
{ span.activity = "ConfirmRide" && span.ride_id = "<ride_id>" }
{ span.offer_id = "<offer_id>" }
{ span.ride_id = "<ride_id>" && status = error }
```

Expected vs. real: an expired offer rejected by the validator, or a single
`fence lost` when an accept races with expiry, is a normal loss, not a double
match. A double match requires the SQL invariant above or a simulator conflict
where two `DriverAssigned` events for the same car were applied. Remember
`POST /debug/pause` (worker, `DEV_MODE=true`) deliberately freezes
`ReserveDriver` between lock and UPDATE so two rides race; the fence must let
exactly one win.

### 3.4 Offer accepted but not assigned

Check the offer row, ride row and driver row:

```sql
SELECT id, ride_id, driver_id, seq, round, fence, status, expires_at, created_at
  FROM offers WHERE ride_id = '<ride_id>' ORDER BY seq;

SELECT id, status, driver_id, fence, version, updated_at
  FROM rides WHERE id = '<ride_id>';

SELECT id, status, fence, offer_ride, updated_at
  FROM drivers WHERE id = <driver_id>;
```

API semantics from `http-api.md`: `POST /v1/offers/{offer_id}/accept`
returns `200 {"status":"ASSIGNED","ride_id":...}` on success, `409
offer_not_current` when the validator rejects (`Sub != OFFERING` or the offer
is not current, e.g. expired/replaced/cancelled), `409 offer_lost` when
`ConfirmRide` lost the fence and the workflow returned `LOST`, and `409
invalid_state` for impossible state. A `200` accept means `ConfirmRide`
committed (ride `ASSIGNED`, driver `ON_TRIP`, offer `ACCEPTED`).

Metrics:

```promql
sum by (update, result) (increase(rm_rideapi_updates_total[5m]))
sum by (result) (increase(rm_worker_offers_total[5m]))
sum by (activity) (increase(rm_worker_fenced_noop_total[5m]))
sum by (status) (increase(rm_rides_finished_total[5m]))
```

Logs and trace:

```logql
{ namespace="rm", service="rideapi" } | json | offer_id="<offer_id>"
{ namespace="rm", service="rideapi" } | json | ride_id="<ride_id>"
{ namespace="rm", service="rideapi" } |= "validator rejection"
{ namespace="rm", service="worker" } | json | offer_id="<offer_id>"
{ namespace="rm", service="worker" } |= "fence lost"
```

```traceql
{ span.offer_id = "<offer_id>" }
{ span.ride_id = "<ride_id>" }
{ span.ride_id = "<ride_id>" && status = error }
```

Look for `ConfirmRide` vs `ExpireOffer` activity spans, and the
`answer-offer` Update on the rideapi HTTP span (`span.update = "answer-offer"`).
If the offer is `PENDING` and the driver is `OFFERED`, the accept request
may not have reached Temporal or is still executing (`Sub=CONFIRMING`).

### 3.5 Processor lag or bad messages

```promql
sum(redpanda_kafka_consumer_group_lag_sum{redpanda_group="processor"})
max by (partition) (rm_processor_lag_records)
sum(rate(rm_processor_bad_messages_total[5m]))
sum by (result) (rate(rm_processor_records_total[1m]))
sum(rate(rm_ingest_items_total{result="accepted"}[1m]))
sum by (reason) (rate(rm_ingest_rejected_total[1m]))
sum by (pod) (rm_processor_partitions_assigned)
sum by (event) (increase(rm_processor_rebalances_total[5m]))
sum(increase(rm_processor_commit_errors_total[5m]))
sum(increase(rm_processor_fetch_errors_total[5m]))
histogram_quantile(0.95, sum by (le) (rate(rm_processor_batch_duration_seconds_bucket[5m])))
sum by (update, result) (rate(rm_processor_updates_total[5m]))
sum by (result, phase) (increase(rm_processor_trip_init_total[5m]))
increase(rm_processor_trip_state_lost_total[5m])
```

Check replicas (KEDA scales processor on lag, max 12):

```bash
kubectl -n rm get pods -l app.kubernetes.io/name=processor -o wide
kubectl -n rm get scaledobject -o wide
# Broker-side group offsets/lag (read-only; Kafka has no host MCP server):
kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk group describe processor
```

Logs:

```logql
{ namespace="rm", service="processor" } | json | level=~"WARN|ERROR"
{ namespace="rm", service="processor" } |= "bad location message"
{ namespace="rm", service="processor" } |= "commit failed"
{ namespace="rm", service="processor" } |= "fetch error"
{ namespace="rm", service="processor" } |= "trip:"
{ namespace="rm", service="processor" } | json | ride_id="<ride_id>"
```

Notes: `bad location message` is rate-limited to one log per second; the rest
are counted in `rm_processor_bad_messages_total` and
`rm_processor_records_total{result="bad"}`. `locations` has **no DLQ**:
invalid location records are logged and dropped. Pipeline order is ingest ->
`locations` -> processor; compare accepted ingest rate to processor
`records_total{result="ok"}`. Plain tick positions (script code 0/-1) emit
no `processor.trip.apply` span; it is created lazily only for script/init
errors, trip initialization or phase transition, geofence confirmations
(script code 1/2) and unexpected script codes. Trace a lagging partition via
the `kafka.consume_batch` span or a meaningful trip span:

```traceql
{ resource.service.name = "processor" && span.ride_id = "<ride_id>" }
{ name = "kafka.consume_batch" && resource.service.name = "processor" }
{ name = "processor.trip.apply" && span.phase = "pickup" }
```

### 3.6 Worker not progressing / paused

```promql
max(rm_worker_ready)
max(rm_worker_pause_active)
sum by (pod) (rm_worker_pause_active)
sum(increase(rm_worker_pause_blocked_total[5m]))
sum(increase(rm_worker_debug_pause_total[15m]))
sum by (result) (increase(rm_worker_reserve_total[5m]))
sum by (result) (increase(rm_worker_offers_total[5m]))
sum by (activity) (increase(rm_worker_activity_idempotent_total[5m]))
sum by (activity) (increase(rm_worker_invalid_state_total[5m]))
```

Checks:

```bash
kubectl -n rm get pods -l app.kubernetes.io/name=worker -o wide
kubectl -n rm logs deploy/worker --tail=100
# Distroless pod health (readyz returns a failed dependency map on 503):
kubectl -n rm port-forward pod/<worker-pod> 19090:9090
curl -sS http://127.0.0.1:19090/readyz
# Global debug pause key (Valkey is shared by all worker pods):
kubectl -n rm-infra exec deploy/valkey -c valkey -- valkey-cli GET debug:pause_until_ms
```

Logs:

```logql
{ namespace="rm", service="worker" } | json | level=~"WARN|ERROR"
{ namespace="rm", service="worker" } |= "reserve paused before write"
{ namespace="rm", service="worker" } |= "debug pause"
{ namespace="rm", service="worker" } |= "dependency unavailable"
{ namespace="rm", service="worker" } |= "worker started"
```

`POST /debug/pause` on a worker admin port only exists when `DEV_MODE=true`
(not set by default in `deploy/helm/values/worker.yaml`); it writes
`debug:pause_until_ms` in Valkey for 1-60 s. Pause blocks `ReserveDriver`
between the Valkey lock and the Postgres UPDATE. Also check Temporal UI for
the workflow's pending activity / retry backoff and task queue `ride` (or
the read-only `temporal` MCP tools `get_workflows`,
`get_workflow_history_summary` and `get_task_queues`; the `state` query is
still UI/CLI only). A worker pod can be Running while `rm_worker_ready=0`
(not registered, or a dependency check failing), so check `/readyz` and
`kubectl -n rm describe pod`. Inspect the workflow:

```traceql
{ span.workflow_id = "ride-<ride_id>" }
{ resource.service.name = "worker" && span.ride_id = "<ride_id>" }
```

### 3.7 Relay not publishing / outbox stuck

```promql
sum by (pod) (rm_relay_is_leader)
max(rm_relay_pending_rows)
max(rm_relay_oldest_pending_seconds)
sum by (stage) (rate(rm_relay_errors_total[5m]))
sum by (type) (rate(rm_relay_published_total[1m]))
sum by (transition) (increase(rm_relay_leader_changes_total[5m]))
histogram_quantile(0.95, sum by (le) (rate(rm_relay_publish_duration_seconds_bucket[5m])))
```

Pending outbox rows and the oldest:

```sql
SELECT event_id, ride_id, type, version, created_at, traceparent IS NOT NULL AS has_traceparent
  FROM outbox WHERE published_at IS NULL
 ORDER BY created_at, event_id LIMIT 20;

SELECT count(*) AS pending, min(created_at) AS oldest, now() - min(created_at) AS age
  FROM outbox WHERE published_at IS NULL;

SELECT event_id, ride_id, type, version, created_at, published_at
  FROM outbox WHERE ride_id = '<ride_id>' ORDER BY created_at;
```

Logs and trace:

```logql
{ namespace="rm", service="relay" } |= "relay:"
{ namespace="rm", service="relay" } | json | level=~"WARN|ERROR"
{ namespace="rm", service="relay" } |= "relay: acquired leadership"
```

```traceql
{ name = "relay.publish" && span.ride_id = "<ride_id>" }
```

Healthy state: exactly one relay pod reports `rm_relay_is_leader == 1`;
`rm_relay_pending_rows` near 0; `rm_relay_oldest_pending_seconds` < 30. If
no leader: leadership is `pg_try_advisory_lock(727274)` on a dedicated
Postgres connection, retried every 2 s; a stale lock dies with its connection.
If publishing fails: `rm_relay_errors_total{stage="produce"}` or
`stage="mark"`; relay does not mark rows published until Kafka acks, so
republishing is safe and consumers deduplicate by `event_id`. Trace
`relay.publish` continues the outbox row's stored `traceparent` and carries
`ride_id`, `event_id`, `event_type` and Kafka topic/partition/offset.

### 3.8 Gateway not pushing to the panel

```promql
sum by (pod) (rm_gateway_connections)
sum by (t) (rate(rm_gateway_messages_sent_total[1m]))
sum by (result) (rate(rm_gateway_ride_events_total[1m]))
sum by (pod) (rate(rm_gateway_location_records_total[1m]))
sum by (kind) (rate(rm_gateway_dropped_total[5m]))
sum by (reason) (increase(rm_gateway_slow_client_closes_total[15m]))
sum by (topic) (rate(rm_gateway_bad_messages_total[5m]))
sum by (redpanda_group) (redpanda_kafka_consumer_group_lag_sum{redpanda_group=~"gateway-.*"})
histogram_quantile(0.95, sum by (le) (rate(rm_gateway_push_duration_seconds_bucket[5m])))
```

Logs and trace:

```logql
{ namespace="rm", service="gateway" } |= "websocket"
{ namespace="rm", service="gateway" } | json | level=~"WARN|ERROR"
{ namespace="rm", service="gateway" } |= "failed to produce to the DLQ"
{ namespace="rm", service="gateway" } |= "bad location record"
```

```traceql
{ resource.service.name = "gateway" && span.ride_id = "<ride_id>" }
```

Checks by symptom:

- No `positions` messages: check `rm_gateway_location_records_total` per pod,
  the client's `viewport` message and `rm_gateway_entities`; positions are
  sent at most once per second (`GATEWAY_PUSH_MS`) only for entities in the
  viewport and changed; `removed` lists stale entities (> `GATEWAY_STALE_S`).
  Slow clients increment `rm_gateway_dropped_total` and slow closes. Also check
  simulator -> ingest -> `locations` -> processor pipeline for fresh positions.
- No `ride_event` messages: check `rm_gateway_ride_events_total`:
  `forwarded` vs `duplicate` vs `dlq`. The gateway forwards all ride-events
  (no filter); each pod has its own group `gateway-<POD_NAME>`, see 3.7 for
  outbox/relay. Panel reconnect order is WebSocket -> viewport -> snapshot ->
  stored events with `version` > snapshot version; discarding lower versions
  is expected.
- WebSocket connection flapping: `kubectl -n rm logs gateway-0 --tail=100`
  (and `gateway-1`), look for `websocket connected` / `websocket
  disconnected` (`duration_ms`, `reason`). Gateway consume spans for ride
  events carry `ride_id`, `event_id`, `event_type` and
  `messaging.kafka.consumer.group=gateway-<POD_NAME>`; gateway `locations`
  records are not spanned.

### 3.9 DLQ event

```promql
sum(increase(rm_gateway_ride_events_total{result="dlq"}[5m]))
sum(increase(rm_sim_ride_events_total{result="bad_message"}[5m]))
```

```bash
make dlq-list LIMIT=20
# Inspect what replay would send; replay is read-only over the DLQ:
make dlq-replay LIMIT=20 DRY_RUN=1
make dlq-replay LIMIT=20
```

`make dlq-list` prints `offset`, key, `error` header, `type` header and
`listed n`; `make dlq-replay` prints `replayed n, failed m` and both emit a
JSON log line with `count` and `topic`. DLQ topic is `ride-events.dlq`
(key `ride_id`); replay republishes to `ride-events` with original key and
headers, drops `error`, adds `replayed_at`; the DLQ is not drained and
replay is safe because consumers deduplicate by `event_id` and ignore
`version` <= last seen.

Cross-check the bad event:

```sql
SELECT event_id, ride_id, type, version, created_at, published_at
  FROM outbox WHERE ride_id = '<ride_id>' ORDER BY created_at;
```

```logql
{ namespace="rm", service="gateway" } |= "failed to produce to the DLQ"
{ namespace="rm", service="simulator" } |= "ride event payload failed"
{ namespace="rm", service="simulator" } | json | ride_id="<ride_id>"
```

```traceql
{ span.ride_id = "<ride_id>" }
{ span.event_id = "<event_id>" }
{ resource.service.name = "gateway" && status = error }
```

The alert names are `RmGatewayRideEventsDLQ` and
`RmSimulatorRideEventsDLQ`. Invalid `locations` records do **not** go to a
DLQ; see 3.5.

### 3.10 Pod crashloop / OOM

```bash
kubectl -n rm get pods -o wide
kubectl -n rm describe pod <pod>
kubectl -n rm logs <pod> --tail=100
kubectl -n rm logs <pod> --previous --tail=100
kubectl -n rm get events --sort-by=.lastTimestamp
kubectl -n rm top pods
```

`describe` shows restart count, last state reason (`OOMKilled`, exit code) and
events. The Go images are distroless; there is no shell to exec into. Check
`/healthz` and `/readyz` on the admin port:

```bash
kubectl -n rm port-forward pod/<pod> 19090:9090
curl -sS http://127.0.0.1:19090/healthz
curl -sS http://127.0.0.1:19090/readyz
```

`/readyz` returns `503 {"status":"unavailable","failed":{...}}` naming the
dependency that failed (Postgres, Valkey, Temporal, worker startup, Kafka,
etc., per service). In-cluster dependencies: Postgres
`postgres.rm-infra.svc:5432`, Valkey `valkey.rm-infra.svc:6379`, Redpanda
`redpanda.rm-infra.svc:9092`, Temporal
`temporal-frontend.rm-infra.svc:7233`, Collector
`otel-collector.rm-obs.svc:4317`. Pod status metric checks:
`up{namespace="rm"}` and `rm_worker_ready` for the worker. For observability
pods, check `kubectl -n rm-obs get pods -o wide` too. Prometheus, Tempo, Loki
and Pyroscope use `local-path` PVCs, so data survives a pod restart (up to
7d retention, Pyroscope 72h) but is lost if the kind cluster is recreated.

### 3.11 Latency spike (exemplar + pprof/Pyroscope)

Find the slow symptom with histograms:

```promql
histogram_quantile(0.95, sum by (le, service, route) (rate(rm_http_request_duration_seconds_bucket[5m])))
histogram_quantile(0.95, sum by (le, route) (rate(rm_rideapi_request_seconds_bucket[5m])))
histogram_quantile(0.95, sum by (le) (rate(rm_processor_batch_duration_seconds_bucket[5m])))
histogram_quantile(0.95, sum by (le, update) (rate(rm_processor_update_duration_seconds_bucket[5m])))
histogram_quantile(0.95, sum by (le) (rate(rm_processor_trip_script_duration_seconds_bucket[5m])))
histogram_quantile(0.95, sum by (le) (rate(rm_relay_publish_duration_seconds_bucket[5m])))
histogram_quantile(0.95, sum by (le) (rate(rm_ingest_produce_duration_seconds_bucket[5m])))
histogram_quantile(0.95, sum by (le) (rate(rm_gateway_push_duration_seconds_bucket[5m])))
histogram_quantile(0.95, sum by (le) (rate(rm_sim_tick_seconds_bucket[5m])))
histogram_quantile(0.95, sum by (le, endpoint) (rate(rm_sim_osrm_seconds_bucket[5m])))
```

Exemplar -> trace: `/metrics` is served as OpenMetrics and the HTTP request
duration histogram carries a `trace_id` exemplar
(`rm_http_request_duration_seconds_bucket`). In Grafana (Explore or an
overview/matching histogram panel with the Prometheus datasource), enable
exemplars and click the exemplar dot on the slow bucket to open the matching
Tempo trace. Raw fallback: port-forward a pod's admin port and read the
exemplar line from `/metrics`; then open that trace in Tempo with
`get_tempo_trace`/TraceQL. Exemplar is attached to the HTTP duration
histogram only; other histograms are not a trace entry point.

Then inspect the slow trace for dependency spans:

```traceql
{ span.ride_id = "<ride_id>" && duration > 1s }
{ span.ride_id = "<ride_id>" }
```

Postgres spans are named `pgx.query` and carry `db.statement`,
`db.operation`, `db.namespace` (no query arguments). HTTP, Kafka, Temporal
and simulator HTTP-client spans (ingest/Ride API via otelhttp) show where
time is spent; OSRM calls have no span, use `rm_sim_osrm_seconds_bucket`.
Compare with the service logs by `trace_id`:

```logql
{ namespace="rm" } | json | trace_id="<trace_id>"
```

Continuous profiles (Pyroscope): Alloy scrapes `/debug/pprof/*` from every
`rm` pod's admin port `:9090` every 30s and writes to Pyroscope (72h
retention, 2Gi PVC, Grafana datasource UID `pyroscope`). Open Grafana Explore
with the `pyroscope` datasource (labels `service_name`, `namespace`) or the
Pyroscope UI at `http://localhost:4040` via `make forwards` (or
`kubectl -n rm-obs port-forward svc/pyroscope 4040:4040`), pick the service
and the CPU, memory or goroutine profile over the incident window. Only pods
with `DEV_MODE=true` answer pprof; currently only `rideapi` does, so other
services are discovered by Alloy but return 404 until `DEV_MODE=true` (and
`DEV_JWT_SECRET`) is added to their values.

Profiling on a pod (only when `DEV_MODE=true`; by default only
`deploy/helm/values/rideapi.yaml` sets `DEV_MODE: "true"`; other services
need `DEV_MODE=true` and `DEV_JWT_SECRET` and return 404 otherwise):

```bash
kubectl -n rm port-forward pod/<pod> 9090:9090
go tool pprof http://127.0.0.1:9090/debug/pprof/goroutine
go tool pprof http://127.0.0.1:9090/debug/pprof/profile?seconds=30
go tool pprof http://127.0.0.1:9090/debug/pprof/heap
```

Available admin endpoints: `/debug/pprof/` (index), `cmdline`, `profile`,
`symbol`, `trace`, `goroutine`, `heap`, `allocs`, `block`, `mutex`,
`threadcreate` (all under `/debug/pprof/`). Importing `net/http/pprof` also
registers handlers on `http.DefaultServeMux` at init regardless of
`DEV_MODE`; services never serve that mux, and pprof is never registered on
the public HTTP server. Remember `TIME_WARP` scales simulated timers; do not
interpret a 10 s offer timeout as wall-clock when `TIME_WARP > 1`.

### 3.12 What changed since deploy?

```bash
kubectl -n rm get pods --sort-by=.metadata.creationTimestamp -o wide
kubectl -n rm get deploy,statefulset -o wide
kubectl -n rm rollout history deployment/<svc>
kubectl -n rm rollout history statefulset/<svc>
kubectl -n rm get events --sort-by=.lastTimestamp
kubectl -n rm-obs get pods -o wide
kubectl -n rm-infra get pods -o wide
git log --oneline -10
```

Compare pod creation times/restarts with the incident window and check
firing alerts and their start times with:

```promql
ALERTS{alertstate="firing"}
```

Also compare rates over time in `rm-overview`, `rm-matching`,
`rm-kafka-lag`, `rm-locks-fence`, `rm-gateway`, `rm-simulator`; watch
`rm_relay_leader_changes_total`, `rm_processor_rebalances_total`,
`rm_worker_fence_lost_total`, `rm_sim_ride_conflicts_total`,
`rm_worker_ready`, and `up{namespace="rm"}`. `make deploy` rebuilds/reloads
service images and rolls out services, leaving infra/observability alone;
`make up` re-applies everything, including Jobs and Helm releases. If a
service restarted, compare the new log stream's startup lines (for example
`worker started`, `relay starting`, `relay: acquired leadership`) with the
old pod's logs. Observability stores (Prometheus, Tempo, Loki, Pyroscope) sit
on `local-path` PVCs, so a pod restart keeps earlier data within retention
(7d; Pyroscope 72h); a cluster recreate (`make down`/`make up`) erases it.

## 4. Correlation cheat sheet

### Get a `ride_id`

- Panel/API: `POST /v1/rides` returns `201 {"ride_id":"..."}` (same
  `Idempotency-Key` -> same `ride_id`, `ride_id = UUIDv5(RIDE_ID_NAMESPACE,
  Idempotency-Key)`). `GET /v1/rides/{id}` returns `RideView.id`; offer id
  is `<ride_id>:<seq>`; accept returns `{"status":"ASSIGNED","ride_id":...}`.
- Database:

  ```sql
  SELECT id, status, driver_id, version, created_at, updated_at
    FROM rides ORDER BY created_at DESC LIMIT 20;
  SELECT id, status, passenger_id FROM rides WHERE id = '<ride_id>';
  SELECT ride_id, driver_id, id, status FROM offers WHERE driver_id = <driver_id>
   ORDER BY created_at DESC LIMIT 20;
  ```

- Logs: any rideapi request line has `ride_id`; worker logs `driver reserved`
  have `ride_id`, `driver_id`, `offer_id`; `relay.publish` spans and gateway
  consume spans have `ride_id` and `event_id`.

### Find its trace

1. If you have a log line: copy `trace_id` from the JSON line (or use the
   Loki `TraceID` derived field in Grafana). Open Tempo by trace ID (Grafana
   Explore, `get_tempo_trace`, or the HTTP API fallback in `docs/mcp.md`).
2. If you only have a domain id, use TraceQL:

   ```traceql
   { span.ride_id = "<ride_id>" }
   { span.offer_id = "<offer_id>" }
   { span.driver_id = <driver_id> }
   { span.activity = "ConfirmRide" }
   { span.workflow_id = "ride-<ride_id>" }
   { span.event_id = "<event_id>" }
   { span.ride_id = "<ride_id>" && status = error }
   ```

3. If the trace is missing, first check the sampling policy: the Collector's
   tail sampling keeps 100% of traces with an error span, duration `>=2s`, or
   a `ride_id` attribute, and only 20% of the rest, deciding after
   `decision_wait: 10s`. A missing trace is not proof of a bug—it may have been
   sampled out or not stored yet. Also check the time window (7d retention, 1h
   default in MCP/Explore), that Tempo/Collector are running, and that the pod
   had `OTEL_EXPORTER_OTLP_ENDPOINT` configured (default points to
   `otel-collector.rm-obs.svc:4317`). A log line only has `trace_id` when
   the call had an active OTel span.

### Find its logs

```logql
{ namespace="rm" } | json | trace_id="<trace_id>"
{ namespace="rm" } | json | ride_id="<ride_id>"
{ namespace="rm" } | json | driver_id=<driver_id>
{ namespace="rm", service="worker" } | json | ride_id="<ride_id>"
{ namespace="rm", service="processor" } | json | ride_id="<ride_id>"
{ namespace="rm", service="simulator" } | json | ride_id="<ride_id>"
{ namespace="rm", service="gateway" } | json | ride_id="<ride_id>"
```

`ride_id`, `driver_id` and `trace_id` are not Loki labels; the stream
selectors above use only `namespace`, `service`, `pod`, `container`,
`level`; `| json` parses the line fields. The pipeline is defined in
`deploy/observability/alloy-values.yaml` and `loki-values.yaml`.

### Temporal and Valkey

- Temporal: WorkflowID `ride-<ride_id>`, workflow type `RideWorkflow`, task
  queue `ride`, namespace `default`; query `state`; search attributes
  `RideID`, `PassengerID`, `DriverID`, `RideStatus` (for example
  `RideStatus = "ASSIGNED" AND PassengerID = "7"`). `GET /v1/dev/rides/search`
  is available only on a `DEV_MODE=true` rideapi with an `ops` token.
- Valkey (debugging only; never source of truth):

  ```bash
  kubectl -n rm-infra exec deploy/valkey -c valkey -- valkey-cli GET debug:pause_until_ms
  kubectl -n rm-infra exec deploy/valkey -c valkey -- valkey-cli HGETALL trip:<ride_id>
  kubectl -n rm-infra exec deploy/valkey -c valkey -- valkey-cli GET lock:driver:<driver_id>
  kubectl -n rm-infra exec deploy/valkey -c valkey -- valkey-cli GET ride:<ride_id>:mode
  kubectl -n rm-infra exec deploy/valkey -c valkey -- valkey-cli ZSCORE drivers:last_seen <driver_id>
  ```

  `drivers:last_seen` scores are `sent_at_ms`; a driver older than
  `DRIVER_STALE_S` (30 s default) is not a candidate. `trip:{ride_id}` has
  TTL 6 h and `ride:{ride_id}:mode` has TTL 24 h (absent means `auto`).

## 5. Reading the data

### Important metric families (all from `deploy/observability/dashboards/metrics.txt`, all carry `service`)

| Service | Metrics |
|---|---|
| Shared HTTP | `rm_http_request_duration_seconds_bucket` (route/method; `trace_id` exemplar) |
| Ingest | `rm_ingest_items_total` (result), `rm_ingest_rejected_total` (reason), `rm_ingest_batches_total` (code), `rm_ingest_batch_size_bucket`, `rm_ingest_produce_duration_seconds_bucket`, `rm_ingest_request_duration_seconds_bucket` |
| Processor | `rm_processor_records_total` (result ok/bad), `rm_processor_bad_messages_total`, `rm_processor_lag_records` (partition), `rm_processor_partitions_assigned`, `rm_processor_rebalances_total` (event), `rm_processor_commit_errors_total`, `rm_processor_fetch_errors_total`, `rm_processor_geo_writes_total` (key), `rm_processor_batch_duration_seconds_bucket`, `rm_processor_partition_duration_seconds_bucket`, `rm_processor_trip_items_total` (result), `rm_processor_trip_results_total` (code), `rm_processor_trip_init_total` (result, phase), `rm_processor_trip_state_lost_total`, `rm_processor_updates_total` (update, result), `rm_processor_update_retries_total` (update), `rm_processor_update_duration_seconds_bucket`, `rm_processor_trip_script_duration_seconds_bucket` |
| Worker / ride | `rm_worker_ready`, `rm_worker_reserve_total` (result), `rm_worker_offers_total` (result), `rm_worker_candidates_bucket`, `rm_worker_fence_lost_total`, `rm_worker_fenced_noop_total` (activity), `rm_worker_lock_denied_total`, `rm_worker_lock_errors_total`, `rm_worker_activity_idempotent_total` (activity), `rm_worker_invalid_state_total` (activity), `rm_worker_pause_active`, `rm_worker_pause_blocked_total`, `rm_worker_debug_pause_total`, `rm_ride_matching_seconds_bucket` (result), `rm_rides_finished_total` (status), `rm_ride_fare_cents_sum`/`rm_ride_fare_cents_count`, `rm_payments_captured_total` |
| Ride API | `rm_rideapi_request_seconds_bucket` (route), `rm_rideapi_requests_total` (route, code), `rm_rideapi_workflow_starts_total` (result), `rm_rideapi_updates_total` (update, result), `rm_rideapi_trip_fallback_total` |
| Relay | `rm_relay_is_leader`, `rm_relay_leader_changes_total` (transition), `rm_relay_pending_rows`, `rm_relay_oldest_pending_seconds`, `rm_relay_published_total` (type), `rm_relay_errors_total` (stage), `rm_relay_publish_duration_seconds_bucket` |
| Gateway | `rm_gateway_connections`, `rm_gateway_connections_total`, `rm_gateway_messages_sent_total` (t), `rm_gateway_client_messages_total` (t, result), `rm_gateway_ride_events_total` (result), `rm_gateway_location_records_total`, `rm_gateway_bad_messages_total` (topic), `rm_gateway_dropped_total` (kind), `rm_gateway_slow_client_closes_total` (reason), `rm_gateway_entities`, `rm_gateway_push_duration_seconds_bucket`, `rm_gateway_push_items_bucket` |
| Simulator | `rm_sim_entities` (kind, state), `rm_sim_paused`, `rm_sim_tick_seconds_bucket`, `rm_sim_tick_overruns_total`, `rm_sim_ingest_items_total` (result), `rm_sim_ingest_errors_total` (reason), `rm_sim_osrm_seconds_bucket`/`rm_sim_osrm_seconds_count` (endpoint, result), `rm_sim_ride_events_total` (type, result), `rm_sim_rides_tracked` (phase), `rm_sim_ride_conflicts_total`, `rm_sim_recovered_rides` (phase), `rm_sim_recovery_seconds`, `rm_sim_follow_lookup_errors_total` |
| Log-derived (Alloy -> Prometheus remote-write) | `rm_log_lines_total` (every tailed line), `rm_log_errors_total` (lines with level `ERROR`/`FATAL`); labels inherited from the stream: `namespace`, `pod`, `container`, `service`, `level` (no `trace_id`/`ride_id` labels) |

Useful non-`rm_*` series already used by the dashboards: `up{namespace="rm"}`,
`redpanda_kafka_consumer_group_lag_sum{redpanda_group=...}`,
`kube_deployment_status_replicas{namespace="rm"}`,
`kube_horizontalpodautoscaler_status_desired_replicas{namespace="rm"}`,
`kube_statefulset_status_replicas{namespace="rm"}`.

SLO recording rules in group `ride-matching.slo`: `rm:slo_http_availability:error_ratio{5m,30m,1h,6h,3d}` and
`:burn_rate{5m,30m,1h,6h,3d}`, and the same two families for
`rm:slo_http_latency:*` and `rm:slo_ride_completion:*`, all labeled by
`service`. Targets over a 28d window: HTTP availability 99.5% (0.5% budget),
HTTP latency 99% under 500ms (1% budget), ride completion 95% (5% budget).
Burn-rate thresholds: fast burn > 14.4 on 5m and 1h (critical), slow burn
> 6 on 30m and 6h (warning), budget exhausted > 1 on 3d (warning).

### Alert names (`deploy/observability/rules/ride-matching.yaml`)

| Alert | Severity | Meaning |
|---|---|---|
| `RmProcessorLagHigh` | warning | Processor group lag > 5000 for 2m (Redpanda lag or `rm_processor_lag_records`) |
| `RmProcessorLagCritical` | critical | Processor group lag > 50000 for 5m |
| `RmGatewayLagHigh` | warning | A `gateway-*` group lag > 2000 for 2m |
| `RmProcessorBadMessages` | warning | `rm_processor_bad_messages_total` increasing for 5m |
| `RmGatewayRideEventsDLQ` | warning | Gateway increment of `rm_gateway_ride_events_total{result="dlq"}` in 5m |
| `RmSimulatorRideEventsDLQ` | warning | Simulator increment of `rm_sim_ride_events_total{result="bad_message"}` in 5m |
| `RmRelayNoLeader` | critical | `sum(rm_relay_is_leader) < 1` or absent for 30s |
| `RmRelayTwoLeaders` | critical | `sum(rm_relay_is_leader) > 1` |
| `RmOutboxStuck` | warning | `max(rm_relay_oldest_pending_seconds) > 30` for 1m |
| `RmFenceLostSpike` | warning | `increase(rm_worker_fence_lost_total[5m]) > 5` |
| `RmSimConflicts` | critical | `increase(rm_sim_ride_conflicts_total[10m]) > 0` |
| `RmSimIngestFailing` | warning | `rate(rm_sim_ingest_errors_total[1m]) > 0` for 2m |
| `RmSloHttpAvailabilityFastBurn` | critical | Availability (non-5xx) burn rate > 14.4x the 0.5% budget on 5m and 1h, per `service` |
| `RmSloHttpAvailabilitySlowBurn` | warning | Availability burn rate > 6x on 30m and 6h, per `service` |
| `RmSloHttpAvailabilityBudgetExhausted` | warning | Availability burn rate > 1x on 3d (ticket-level exhaustion), per `service` |
| `RmSloHttpLatencyFastBurn` | critical | HTTP latency (>500ms) burn rate > 14.4x the 1% budget on 5m and 1h, per `service` |
| `RmSloHttpLatencySlowBurn` | warning | HTTP latency burn rate > 6x on 30m and 6h, per `service` |
| `RmSloHttpLatencyBudgetExhausted` | warning | HTTP latency burn rate > 1x on 3d, per `service` |
| `RmSloRideCompletionFastBurn` | critical | Ride completion (non-`COMPLETED` share of `rm_rides_finished_total`) burn rate > 14.4x the 5% budget on 5m and 1h, per `service` |
| `RmSloRideCompletionSlowBurn` | warning | Ride completion burn rate > 6x on 30m and 6h, per `service` |
| `RmSloRideCompletionBudgetExhausted` | warning | Ride completion burn rate > 1x on 3d, per `service` |

Alert annotations are in Portuguese and include `dashboard` links (for example
`/d/rm-kafka-lag`, `/d/rm-service-metrics`, `/d/rm-matching`). The
`ride-matching.slo` group holds 30 recording rules (`rm:slo_*`) and the 9
`RmSlo*` alerts. Alertmanager is enabled with a `null` receiver: alerts are
visible in Prometheus, Grafana and the Alertmanager UI
(`http://localhost:9093` via `make forwards`, or
`kubectl -n rm-obs port-forward svc/kps-alertmanager 9093:9093`) but no
external notification leaves the cluster. The PromQL unit tests in
`deploy/observability/rules/tests/ride-matching.test.yaml` exist but were not
run here because `promtool` is not installed.

### Log fields (`internal/platform/logx` and service logs)

Every line is JSON with `service`, `level`, `msg`, `time`; `logx` adds
`trace_id` and `span_id` when the context has a valid OTel span; `ride_id`
and `driver_id` are present on ride/driver-scoped lines. Other useful fields:
`route`, `code`, `duration_ms` (rideapi `request` line), `update`, `code`
(validator rejection), `activity`, `offer_id`, `seq`, `round`, `fence`,
`event_id`, `type`, `previous_ride_id` (simulator conflict), `err` or
`error`, `pod`, `partition`, `offset`, `dependency`. Example worker lines:
`driver reserved`, `lock denied`, `fence lost`, `fenced write affected 0 rows`,
`activity already applied`, `invalid state`, `ride transition applied`,
`release no-op`, `reserve paused before write`, `ride mode changed`.
Processor lines include `bad location message`, `trip: update accepted`,
`trip: update rejected`, `trip: state lost`, `trip: driver mismatch`,
`fetch error`, `commit failed`, `partitions assigned/revoked/lost`.
Relay lines are prefixed `relay:`. Gateway lines include `websocket
connected/disconnected`, `bad location record`, `failed to produce to the DLQ`.

### Key span attributes and span names

| Span | Attributes / notes |
|---|---|
| Ride API HTTP server spans (`internal/platform/httpx` + otelhttp) | `ride_id`, `offer_id`, `driver_id`, `update` (when known); W3C propagation |
| Worker Temporal activity spans | `activity`, `ride_id`, `workflow_id`, `driver_id`, `offer_id` (when relevant) |
| `processor.trip.apply` | `ride_id`, `driver_id`, `phase`, `seq`; created lazily only on script/init errors, trip init/phase transition, geofence confirmations (codes 1/2) and unexpected codes; plain ticks (code 0/-1) emit no span; parented to the record traceparent (or batch span when absent) |
| `processor.trip.update` | `ride_id`, `driver_id`, `phase`, `seq`, `update` (`arrived`/`complete`); child of `processor.trip.apply` |
| Kafka spans `kafka.produce`, `kafka.consume`, `kafka.consume_batch` | `messaging.system=kafka`, `messaging.destination.name`, `messaging.destination.partition.id` (when known), `messaging.kafka.message.offset` (single record) or `messaging.kafka.message.offset.min`/`.max` (produce batch; per-partition `kafka.produce.partition` events), `messaging.kafka.consumer.group` (consumer; gateway `kafka.consume` is `gateway-<POD_NAME>`, processor batch is `processor`), `messaging.batch.message_count`. `kafka.consume_batch` links up to 8 distinct record traceparents. Gateway `kafka.consume` spans per ride event add `ride_id`, `event_id`, `event_type`. |
| `relay.publish` (one per outbox event) | `ride_id`, `event_id`, `event_type`, Kafka topic/partition/offset; parent is the outbox row's stored `traceparent` when present (otherwise root); the Kafka record header keeps that stored traceparent, not the publish span, so gateway consume spans are siblings under the same trace |
| `pgx.query` | `db.system=postgresql`, `db.statement`, `db.operation`, `db.namespace`; no query arguments |
| Resource attributes | `service.name`, `service.version`, `k8s.pod.name` (from `internal/platform/otelx`) |

## 6. Common false leads and limits

- **PVCs survive pod restarts, not cluster deletion.** Prometheus (2Gi),
  Tempo (1Gi), Loki (2Gi) and Pyroscope (2Gi) use the default `local-path`
  StorageClass (local-path-provisioner 0.0.39, installed by `dev.sh`);
  Prometheus/Tempo/Loki keep 7d, Pyroscope 72h. Data lives on the kind node
  and is lost with the cluster (`make down`), and volume sizes cap it;
  missing data older than the retention or from before a cluster recreate is
  expected.
- **Alertmanager has a null receiver.** It is enabled and the UI is at
  `http://localhost:9093` via `make forwards` (or port-forward
  `svc/kps-alertmanager`), but every alert routes to the `null` receiver:
  no Slack/email/page exists. Use `ALERTS{alertstate="firing"}`, the Grafana
  alert list or the Alertmanager UI as the source.
- **Loki labels are only low-cardinality.** Do not filter by
  `{ride_id="..."}` or `{trace_id="..."}` as stream labels; use
  `{namespace="rm", service="..."} | json | ride_id="..."`.
- **Gateway consume spans use a per-pod consumer group.** They carry
  `messaging.kafka.consumer.group = gateway-<POD_NAME>`, one group per pod,
  so Redpanda lag is per group/pod rather than one shared `gateway` group;
  `resource.service.name` remains `gateway` for every gateway pod. Gateway
  `locations` records have no consume span.
- **pprof is dev-only and admin-only.** It is registered on admin `:9090`
  only when `DEV_MODE=true`; by default only rideapi has it enabled. A 404 on
  the public `:8080` port or on a non-DEV_MODE pod is expected, and Alloy's
  Pyroscope scrape gets 404 from those pods for the same reason. Never enable
  `DEV_MODE` in a shared environment; profiles can leak process memory.
- **Two different "pauses".** `rm_sim_paused` / `sim:config.paused` pauses
  the simulator; worker debug pause is `debug:pause_until_ms` (set through
  worker `POST /debug/pause` only when `DEV_MODE=true`). Simulator paused
  stops GPS updates and hides rides from matching; it does not pause the worker.
- **A single fence loss or lock denial is not proof of a double match.**
  `rm_worker_fence_lost_total` counts `ConfirmRide` writes that affected 0
  rows (late accept, expired offer, contention); `rm_worker_fenced_noop_total`
  counts conditional releases that affected 0 rows (idempotent). Confirm with
  the SQL invariants and simulator conflict evidence before declaring one.
  Valkey locks are optimization; only Postgres fence decides ownership.
- **Valkey is not source of truth.** A restart loses GEO, locks, trips and
  `ride:{id}:mode`; GEO rebuilds as positions arrive, fences live in Postgres,
  trips recreate on the next position (partial distance lost is counted by
  `rm_processor_trip_state_lost_total`); manual complete can fall back to
  haversine/`updated_at` (`rm_rideapi_trip_fallback_total`), which is expected
  after a Valkey loss.
- **`locations` has no DLQ.** Invalid location records are counted and dropped
  by ingest (per-item rejection) or processor/gateway (bad message counters and
  logs); only `ride-events.dlq` exists. `make dlq-list` inspects that DLQ.
- **Kafka is not reachable from the host.** Use Redpanda Console or
  `rpk` inside `redpanda-0`; do not try `localhost:9092`. Postgres is on
  `localhost:15432`.
- **Relay backlog is reported by every replica.** `rm_relay_pending_rows` and
  `rm_relay_oldest_pending_seconds` come from Postgres stats on each relay pod;
  use `max()`/look at the DB, and remember only one pod has
  `rm_relay_is_leader == 1`. `rm_relay_leader_changes_total` increments on
  every leadership transition, including normal restarts/rolls.
- **`TIME_WARP` distorts wall-clock expectations.** Workflow offer timeout,
  arrival wait and round backoff are divided by `TIME_WARP` at ride creation;
  simulated positions and durations use `sim_ts_ms`. A ride created before a
  warp change keeps its `Timing`; do not compare wall durations across a warp
  change.
- **Traces are tail-sampled in the Collector, not dropped by the SDK.** SDK
  sampling is still `ParentBased(AlwaysSample)`, but the Collector's
  `tail_sampling` processor (`deploy/observability/otel-collector-values.yaml`)
  decides after `decision_wait: 10s` and keeps 100% of traces with an error
  span, duration `>=2s`, or a non-empty `ride_id` attribute, plus only 20% of
  the rest. A missing trace is not proof of a bug: it may have been sampled out
  or not stored yet (decision wait + batch). Search windows in MCP/Grafana
  default to 1h; retention is 7d on a PVC.
- **Tempo span metrics and service graph only see sampled traces.** The
  metrics-generator reads stored traces, so error/slow/`ride_id` traces are
  over-represented and 80% of other traces are missing; counts undercount real
  traffic and latency/error distributions are skewed. Do not treat those
  metrics as exact request counts or SLO numbers.
- **Log-derived counters are not request metrics.** `rm_log_lines_total` and
  `rm_log_errors_total` come from Alloy's `loki.process` and inherit the
  stream labels `namespace`, `pod`, `container`, `service`, `level`;
  they have no `trace_id`/`ride_id` labels, `rm_log_errors_total` counts
  only `ERROR`/`FATAL` lines, and both are remote-written to Prometheus from
  Alloy. They are not yet wired into a dashboard or alert rule.
- **`trace_id` is absent on logs outside a span.** `logx` only adds
  `trace_id`/`span_id` when the context has a valid OTel span; background
  or startup logs may have neither. Use `ride_id`/`driver_id` or the pod
  log stream for those.
- **Panel behavior is intentionally lossy/versioned.** Gateway sends positions
  only for the viewport and at most every `GATEWAY_PUSH_MS`; slow clients drop
  positions and may be closed. The panel discards ride events with `version`
  <= the snapshot's version after reconnect; that is normal, not a dropped
  event bug.
- **Simulator consumes `ride-events` with no group**, starting at the end of
  the topic on first start, and recovers ride state from the snapshot and
  `GEOPOS` on restart (`rm_sim_recovery_seconds`,
  `rm_sim_recovered_rides`). Missing events before its start are expected;
  use the gateway/outbox for delivery truth.
- **Queries were not live-validated in this revision.** See the verification
  note at the top; especially confirm TraceQL attribute scoping
  (`span.*`/`resource.*`), exemplar rendering in Grafana, LogQL JSON
  filters, SLO recording-rule series and alert evaluation, and the PVC-backed
  stores on the running cluster before relying on exact result counts. The
  `promtool test` cases for the SLO rules have not been run because
  `promtool` is not installed here.