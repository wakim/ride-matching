---
id: Q03
title: "Grafana dashboards and alerts"
track: quality
status: review
assignee: subagent-Q03
depends_on: [I07]
contracts: [config.md, kafka.md, temporal.md, valkey.md]
---

## Context

Each Go service exposes `rm_*` metrics with the `service` label at `:9090/metrics` (`docs/conventions.md#observability`). I07 installs kube-prometheus-stack, Tempo, and the OTel Collector in `rm-obs` and readies the **loaders**:

- every `deploy/observability/dashboards/**/*.json` becomes a ConfigMap in `rm-obs` with label `grafana_dashboard: "1"` and annotation `grafana_folder: ride-matching` (Grafana sidecar);
- every `deploy/observability/rules/*.yaml` is applied with `k8s_yaml` (it must be a `PrometheusRule`; Prometheus selects rules from any namespace/label: `ruleSelectorNilUsesHelmValues: false`);
- Prometheus datasource with `uid: prometheus`; Tempo with `uid: tempo`.

This task writes the **content**: six dashboards and the alert rules, so that the study scenarios (contention, worker pause, relay failure, Valkey restart, k6 load) are visible in Grafana (`localhost:3001`).

## Objective

Open Grafana and, in the `ride-matching` folder, see in real time: GPS flow and Kafka lag, matching (offers, acceptances, time to assign), locks and fence, relay/outbox, gateway and simulator; and have alerts for high lag, relay without a leader and lost-fence spike.

## Scope

**In scope**

- 6 JSON dashboards: `overview`, `kafka-lag`, `matching`, `locks-fence`, `gateway`, `simulator`.
- `PrometheusRule` with alerts (high lag, relay without a leader, two leaders, lost-fence spike, delayed outbox, simulator unable to send, processor with bad messages).
- Rule tests with `promtool test rules` and JSON checks.

**Out of scope**

- Installation and loaders (I07); the services' `ServiceMonitor`/`PodMonitor` (I06/I07).
- Creating or renaming metrics in the services. If a name does not exist in the implementation, adjust the dashboard (not the service) and record it.

## Files

```
deploy/observability/dashboards/
  overview.json
  kafka-lag.json
  matching.json
  locks-fence.json
  gateway.json
  simulator.json
  check.sh                 validates JSON, unique uid, datasource, list of metrics used
  metrics.txt              inventory of metrics used (generated/checked by check.sh)
deploy/observability/rules/
  ride-matching.yaml       PrometheusRule (namespace rm-obs)
  tests/ride-matching.test.yaml   promtool tests (outside the rules/*.yaml glob, not applied)
  check.sh                 extracts .spec from the PrometheusRule and runs promtool check/test
```

## Specification

### 1. Dashboard conventions

- Grafana 11 dashboard JSON (schemaVersion ≥ 39), **without** `id` (null) and with fixed `uid` `rm-<nome>` (e.g., `rm-overview`), `title` "RM · <Nome>", `tags: ["ride-matching"]`, `refresh: "5s"`, `time: { from: "now-15m", to: "now" }`.
- Datasource always `{"type":"prometheus","uid":"prometheus"}` (or `${datasource}` variable with default `prometheus`); no random uid exported from another instance.
- Variables: `service` (`label_values(up{namespace="rm"}, service)` — when applicable), `pod` (`label_values(..., pod)`), multi + "All".
- Panels with the correct unit (`s`, `ops`, `short`, `percentunit`), a short description in Portuguese explaining what to observe, visual thresholds where there is a corresponding alert.
- Links between dashboards (`links` with tag `ride-matching`) and, in latency panels, exemplars/link to Tempo (`uid: tempo`) when the histogram has exemplars.
- Rate over `1m` windows (`$__rate_interval` where it makes sense); scrape is 15 s.

### 2. Metrics inventory

Names taken from tasks B01–B12 (the "Metrics and logs" section of each, checked against the version aligned with `docs/contracts/CHANGES.md`) and from the contracts. **The services are implemented in parallel; the names may change in the implementation.** Before closing the task, check with `curl :9090/metrics` from each service in the cluster and reconcile (`check.sh` lists what the dashboard uses; compare with `kubectl -n rm port-forward` + `curl`).

| Service | Metrics used (source) |
|---|---|
| ingest (B01) | `rm_ingest_items_total{result}`, `rm_ingest_rejected_total{reason}`, `rm_ingest_batches_total{code}`, `rm_ingest_batch_size`, `rm_ingest_produce_duration_seconds{result}`, `rm_ingest_request_duration_seconds{code}` |
| processor (B02, B03) | B02: `rm_processor_records_total{result=ok\|bad}`, `rm_processor_bad_messages_total` (`kafka.md`), `rm_processor_batch_duration_seconds`, `rm_processor_batch_records`, `rm_processor_partition_duration_seconds`, `rm_processor_batch_retries_total`, `rm_processor_lag_records{partition}`, `rm_processor_commit_errors_total`, `rm_processor_fetch_errors_total`, `rm_processor_geo_writes_total{key}`, `rm_processor_partitions_assigned`, `rm_processor_rebalances_total{event}`. B03: `rm_processor_trip_items_total{result=applied\|passenger_ignored}`, `rm_processor_trip_results_total{code}`, `rm_processor_trip_init_total{result,phase}`, `rm_processor_trip_state_lost_total`, `rm_processor_updates_total{update,result}` (`result` = `accepted`, `rejected_invalid_state`, `rejected_too_far`, `not_found`, `manual_skip`, `gave_up`), `rm_processor_update_retries_total{update}`, `rm_processor_update_duration_seconds{update}`, `rm_processor_trip_script_duration_seconds` |
| rideapi (B08) | `rm_rideapi_requests_total{route,code}`, `rm_rideapi_request_seconds{route}`, `rm_rideapi_workflow_starts_total{result}`, `rm_rideapi_updates_total{update,result}` (`update` includes `set-mode`, C11), `rm_rideapi_trip_fallback_total` |
| worker (B05, B06, B07) | `rm_worker_lock_denied_total` (`valkey.md`), `rm_worker_lock_errors_total`, `rm_worker_fence_lost_total`, `rm_worker_fenced_noop_total{activity}`, `rm_worker_offers_total{result}`, `rm_worker_reserve_total{result}`, `rm_worker_activity_idempotent_total{activity}`, `rm_worker_invalid_state_total{activity}`, `rm_worker_candidates`, `rm_ride_matching_seconds{result}`, `rm_worker_pause_active` (gauge: `ReserveDriver` stopped at the pause point in the pod), `rm_worker_pause_blocked_total` (no label: only `ReserveDriver` pauses, C05), `rm_rides_finished_total{status}`, `rm_ride_fare_cents`, `rm_payments_captured_total`, `rm_worker_ready`, `rm_worker_debug_pause_total` |
| relay (B09) | `rm_relay_is_leader`, `rm_relay_leader_changes_total{transition}`, `rm_relay_published_total{type}`, `rm_relay_errors_total{stage}`, `rm_relay_pending_rows`, `rm_relay_oldest_pending_seconds`, `rm_relay_batch_size`, `rm_relay_publish_duration_seconds` |
| gateway (B10) | `rm_gateway_connections`, `rm_gateway_connections_total`, `rm_gateway_messages_sent_total{t}`, `rm_gateway_client_messages_total{t,result}`, `rm_gateway_dropped_total{kind}`, `rm_gateway_slow_client_closes_total{reason}`, `rm_gateway_ride_events_total{result}`, `rm_gateway_location_records_total`, `rm_gateway_bad_messages_total{topic}`, `rm_gateway_entities`, `rm_gateway_push_duration_seconds`, `rm_gateway_push_items` |
| simulator (B11, B12) | `rm_sim_tick_seconds`, `rm_sim_entities{kind,state}`, `rm_sim_ingest_errors_total{reason}`, `rm_sim_osrm_seconds{endpoint,result}`, `rm_sim_ingest_items_total{result}`, `rm_sim_tick_overruns_total`, `rm_sim_paused`, `rm_sim_ride_events_total{type,result}`, `rm_sim_rides_tracked{phase}`, `rm_sim_ride_conflicts_total`, `rm_sim_recovered_rides{phase}`, `rm_sim_recovery_seconds`, `rm_sim_follow_lookup_errors_total` |
| all HTTP services (F01, `httpx`) | `rm_http_requests_total{route,method,code}`, `rm_http_request_duration_seconds{route,method}`, `rm_http_inflight_requests` (generic alternative to per-service metrics) |
| Redpanda (I02) | `redpanda_kafka_consumer_group_lag_sum{redpanda_group}` and `redpanda_kafka_consumer_group_lag_max{redpanda_group}` (require consumer group metrics enabled in Redpanda; the exact name depends on the version — check at `/public_metrics`) |
| KEDA / k8s | `kube_deployment_status_replicas{namespace="rm"}`, `kube_horizontalpodautoscaler_status_desired_replicas`, `keda_scaler_metrics_value` |

All `rm_*` metrics have the `service` label; dashboards aggregate by `service` and/or `pod`.

### 3. Dashboards (panels and PromQL)

**3.1 `overview.json` — RM · Overview**

| Panel | Type | PromQL |
|---|---|---|
| Services up | stat per service | `sum by (service) (up{namespace="rm"})` |
| Replicas | time series | `sum by (deployment) (kube_deployment_status_replicas{namespace="rm"})` and `kube_statefulset_status_replicas{namespace="rm"}` |
| Accepted GPS items/s | time series | `sum(rate(rm_ingest_items_total{result="accepted"}[1m]))` |
| Rejected items/s by reason | time series | `sum by (reason) (rate(rm_ingest_rejected_total[1m]))` |
| Processor lag | time series | `sum(redpanda_kafka_consumer_group_lag_sum{redpanda_group="processor"})` and, alternatively, `sum(rm_processor_lag_records)` |
| Finished rides/min by status | stacked time series | `sum by (status) (increase(rm_rides_finished_total[1m]))` |
| Time to assign p50/p95 | time series | `histogram_quantile(0.95, sum by (le) (rate(rm_ride_matching_seconds_bucket{result="assigned"}[5m])))` |
| Lost fence (5 min) | stat | `sum(increase(rm_worker_fence_lost_total[5m]))` |
| Relay leader | stat | `sum(rm_relay_is_leader)` (green = 1, red ≠ 1) |
| Pending outbox | stat | `max(rm_relay_pending_rows)` and `max(rm_relay_oldest_pending_seconds)` |
| WS connections | stat | `sum(rm_gateway_connections)` |
| Ride API: req/s and 5xx | time series | `sum by (code) (rate(rm_rideapi_requests_total[1m]))` |

**3.2 `kafka-lag.json` — RM · Kafka and Processor**

- Lag per consumer group: `sum by (redpanda_group) (redpanda_kafka_consumer_group_lag_sum)` (groups `processor`, `gateway-*`).
- `processor` lag per partition (from the service itself): `max by (partition) (rm_processor_lag_records)`.
- Processor replicas vs. desired by KEDA: `kube_deployment_status_replicas{namespace="rm",deployment="processor"}`, `kube_horizontalpodautoscaler_status_desired_replicas{horizontalpodautoscaler="keda-hpa-processor"}`.
- Partitions per pod: `rm_processor_partitions_assigned` by `pod`; rebalances: `sum by (event) (increase(rm_processor_rebalances_total[5m]))`.
- Throughput: `sum(rate(rm_processor_records_total{result="ok"}[1m]))` vs. `sum(rate(rm_ingest_items_total{result="accepted"}[1m]))` (the two lines should overlap in steady state).
- Batch duration p95: `histogram_quantile(0.95, sum by (le) (rate(rm_processor_batch_duration_seconds_bucket[5m])))`.
- Bad messages: `sum(rate(rm_processor_bad_messages_total[5m]))`.
- Ingest: produce p95 `histogram_quantile(0.95, sum by (le) (rate(rm_ingest_produce_duration_seconds_bucket[5m])))`, batches by code `sum by (code) (rate(rm_ingest_batches_total[1m]))` (503 = Kafka unavailable).
- Geofence/Updates: `sum by (update, result) (rate(rm_processor_updates_total[5m]))` (`manual_skip` = ride in manual mode), retries `sum by (update) (rate(rm_processor_update_retries_total[5m]))`, `sum by (code) (rate(rm_processor_trip_results_total[5m]))`, `increase(rm_processor_trip_state_lost_total[15m])` (increases after `make chaos-valkey`).

**3.3 `matching.json` — RM · Matching and rides**

- Requests/s: `sum(rate(rm_rideapi_workflow_starts_total[1m])) by (result)`.
- Offers by result: `sum by (result) (rate(rm_worker_offers_total[1m]))` (`offered`, `accepted`, `rejected`, `expired`, `lost`; a `lost` also generates `expired`, because the workflow calls `ExpireOffer`, C04).
- Acceptance rate: `sum(rate(rm_worker_offers_total{result="accepted"}[5m])) / sum(rate(rm_worker_offers_total{result="offered"}[5m]))`.
- Reservations: `sum by (result) (rate(rm_worker_reserve_total[1m]))`.
- Candidates per search p50/p95: `histogram_quantile(0.5|0.95, sum by (le) (rate(rm_worker_candidates_bucket[5m])))`.
- Time to assign / to `NO_DRIVER`: heatmap `sum by (le) (rate(rm_ride_matching_seconds_bucket{result="assigned"}[1m]))`; quantiles by `result`.
- Ride API updates: `sum by (update, result) (rate(rm_rideapi_updates_total[1m]))` (`rejected` = 409 from the validator).
- Ride API p95 latency per route: `histogram_quantile(0.95, sum by (le, route) (rate(rm_rideapi_request_seconds_bucket[5m])))`.
- Completed rides by status, average fare `sum(rate(rm_ride_fare_cents_sum[15m])) / sum(rate(rm_ride_fare_cents_count[15m]))`, payments `sum(increase(rm_payments_captured_total[15m]))`.
- Distance fallback (manual mode without `trip:*`): `sum(increase(rm_rideapi_trip_fallback_total[15m]))`.
- Idempotent activities/invalid state: `sum by (activity) (rate(rm_worker_activity_idempotent_total[5m]))`, `sum by (activity) (rate(rm_worker_invalid_state_total[5m]))`.

**3.4 `locks-fence.json` — RM · Locks, fence and outbox**

Made to monitor "Two requests at the same location" and "Pause reservations 35 s" (W03 4.4, Q01 6.5; global pause of `ReserveDriver`, CHANGES.md C05).

- Lock denied/s: `sum(rate(rm_worker_lock_denied_total[1m]))`; lock errors (Valkey down, fail-open): `sum(rate(rm_worker_lock_errors_total[1m]))`.
- Lost fence (counter and rate): `sum(increase(rm_worker_fence_lost_total[1m]))`.
- Conditional writes with no effect by activity: `sum by (activity) (increase(rm_worker_fenced_noop_total[1m]))`.
- Pause: `ReserveDriver` stopped now `sum by (pod) (rm_worker_pause_active)` (region annotation when the sum > 0; the pause is global, so all pods with reservations in progress stop together) and reservations that stopped `sum(increase(rm_worker_pause_blocked_total[1m]))`.
- Reservations by result `sum by (result) (increase(rm_worker_reserve_total[1m]))`: in the pause demonstration, a `taken` at the end (the delayed write receives `ErrDriverTaken`) and `lock_denied` while the first ride's lock holds.
- Relay: `rm_relay_is_leader` by `pod` (state timeline), `sum by (transition) (increase(rm_relay_leader_changes_total[5m]))`, `max(rm_relay_pending_rows)`, `max(rm_relay_oldest_pending_seconds)`, published/s by type `sum by (type) (rate(rm_relay_published_total[1m]))`, errors by stage `sum by (stage) (rate(rm_relay_errors_total[1m]))`, publish p95.
- Duplicates seen by consumers: `sum(rate(rm_gateway_ride_events_total{result="duplicate"}[5m]))` and `sum(rate(rm_sim_ride_events_total{result="duplicate"}[5m]))` (increase after `make chaos-relay`).
- Conflicts in the simulator (should be 0): `sum(increase(rm_sim_ride_conflicts_total[15m]))`.

**3.5 `gateway.json` — RM · Gateway**

- Connections per pod: `rm_gateway_connections`; new connections/min `sum(increase(rm_gateway_connections_total[1m]))`.
- Messages sent/s by type: `sum by (t) (rate(rm_gateway_messages_sent_total[1m]))`.
- Ride events by result: `sum by (result) (rate(rm_gateway_ride_events_total[1m]))` (`forwarded`, `duplicate`, `stale`, `dlq`).
- Positions consumed/s: `sum by (pod) (rate(rm_gateway_location_records_total[1m]))`; entities in the store: `rm_gateway_entities`.
- Push: p95 `histogram_quantile(0.95, sum by (le) (rate(rm_gateway_push_duration_seconds_bucket[5m])))`, items per message p95.
- Slow clients: `sum by (kind) (rate(rm_gateway_dropped_total[5m]))`, `sum by (reason) (increase(rm_gateway_slow_client_closes_total[15m]))`.
- Lag of the `gateway-*` groups: `sum by (redpanda_group) (redpanda_kafka_consumer_group_lag_sum{redpanda_group=~"gateway-.*"})`.
- Bad messages: `sum by (topic) (rate(rm_gateway_bad_messages_total[5m]))`.

**3.6 `simulator.json` — RM · Simulator**

- Entities by state (stacked): `sum by (kind, state) (rm_sim_entities)`; per pod in a table.
- Paused: `max(rm_sim_paused)`.
- Tick p50/p95/max: `histogram_quantile(0.95, sum by (le) (rate(rm_sim_tick_seconds_bucket[5m])))` with a reference line at 2 s; overruns `sum by (pod) (increase(rm_sim_tick_overruns_total[5m]))`.
- Sending to Ingest: items/s by result `sum by (result) (rate(rm_sim_ingest_items_total[1m]))`; errors by reason `sum by (reason) (rate(rm_sim_ingest_errors_total[1m]))`.
- OSRM p95 by endpoint and error rate: `histogram_quantile(0.95, sum by (le, endpoint) (rate(rm_sim_osrm_seconds_bucket[5m])))`, `sum by (endpoint) (rate(rm_sim_osrm_seconds_count{result="error"}[5m]))`.
- Rides tracked by phase: `sum by (phase) (rm_sim_rides_tracked)`; events by type/result `sum by (type, result) (rate(rm_sim_ride_events_total[5m]))`; recovered on the last boot `sum by (phase) (rm_sim_recovered_rides)`.

### 4. Alerts (`rules/ride-matching.yaml`)

```yaml
apiVersion: monitoring.coreos.com/v1
kind: PrometheusRule
metadata:
  name: ride-matching
  namespace: rm-obs
  labels: { app.kubernetes.io/part-of: ride-matching }
spec:
  groups:
    - name: ride-matching.kafka
      rules: [...]
    - name: ride-matching.relay
      rules: [...]
    - name: ride-matching.matching
      rules: [...]
    - name: ride-matching.simulator
      rules: [...]
```

| Alert | Expression | `for` | Severity | Summary |
|---|---|---|---|---|
| `RmProcessorLagHigh` | `sum(redpanda_kafka_consumer_group_lag_sum{redpanda_group="processor"}) > 5000` (alternative if the Redpanda metric does not exist: `sum(rm_processor_lag_records) > 5000`) | `2m` | warning | Processor lagging: outdated geofence and GEO |
| `RmProcessorLagCritical` | same expression `> 50000` | `5m` | critical | Processor cannot keep up with ingestion |
| `RmGatewayLagHigh` | `max by (redpanda_group) (redpanda_kafka_consumer_group_lag_sum{redpanda_group=~"gateway-.*"}) > 2000` | `2m` | warning | Gateway lagging (dashboard sees stale positions) |
| `RmRelayNoLeader` | `sum(rm_relay_is_leader) < 1` **or** `absent(rm_relay_is_leader)` | `30s` | critical | No relay publishing: events stuck in the outbox |
| `RmRelayTwoLeaders` | `sum(rm_relay_is_leader) > 1` | `0m` | critical | Two leaders (should not be possible; ADR-04) |
| `RmOutboxStuck` | `max(rm_relay_oldest_pending_seconds) > 30` | `1m` | warning | Event pending for more than 30 s |
| `RmFenceLostSpike` | `sum(increase(rm_worker_fence_lost_total[5m])) > 5` | `0m` | warning | Many lost fence confirmations (contention or slow worker) |
| `RmSimConflicts` | `sum(increase(rm_sim_ride_conflicts_total[10m])) > 0` | `0m` | critical | Car received two active rides (possible double-match) |
| `RmSimIngestFailing` | `sum(rate(rm_sim_ingest_errors_total[1m])) > 0` | `2m` | warning | Simulator cannot send to Ingest |
| `RmProcessorBadMessages` | `sum(rate(rm_processor_bad_messages_total[5m])) > 0` | `5m` | warning | Invalid messages in `locations` |

Each rule with `labels: { severity, service }` and `annotations: { summary, description, dashboard: "/d/rm-<nome>" }` in Portuguese.

### 5. Tests and verification

- `rules/check.sh`: extracts `.spec` from the `PrometheusRule` (`yq '.spec'`) into a temporary file, runs `promtool check rules` and `promtool test rules tests/ride-matching.test.yaml` (the test references the extracted file). It can be run with `docker run --rm -v ... prom/prometheus --entrypoint promtool` if `promtool` is not installed.
- `tests/ride-matching.test.yaml` covers, with `input_series`:
  - `RmRelayNoLeader` fires with `rm_relay_is_leader` = 0 on both pods for 1 min and **does not** fire with one pod at 1;
  - `RmRelayTwoLeaders` fires with both at 1;
  - `RmProcessorLagHigh` fires with lag 6000 for 3 min and does not fire with 6000 for 1 min;
  - `RmFenceLostSpike` fires with 6 increments in 5 min and not with 3.
- `dashboards/check.sh`: for each JSON, `jq empty` (valid JSON), `uid` starts with `rm-` and is unique, no `datasource.uid` other than `prometheus`/`${datasource}`/`tempo`, `id` null; extracts all `rm_[a-z0-9_]+` from the expressions and writes/compares with `metrics.txt` (sorted).

## Metrics and logs

Not applicable (this task consumes metrics). `metrics.txt` is the inventory that must be reconciled with the services.

## Acceptance criteria

- [ ] Six dashboards with the panels from §3, uid `rm-*`, datasource `prometheus`, appearing in the Grafana `ride-matching` folder after `tilt up` (I07 loader).
- [ ] `PrometheusRule` applied and visible under `Prometheus → Alerts` with the alerts from §4.
- [ ] `rules/check.sh` passes (`promtool check rules` + `promtool test rules` with the §5 cases).
- [ ] `dashboards/check.sh` passes and `metrics.txt` is up to date.
- [ ] Reconciliation done: every metric in `metrics.txt` exists in at least one `/metrics` of the cluster (list divergences and the adjustment in "Implementer notes").
- [ ] Demonstration: `make chaos-relay` shows the leader change in `locks-fence`; `k6 run loadtest/ingest.js` (Q02) shows lag rising and falling in `kafka-lag`; "Pause reservations 35 s" (W03) shows the pause (`rm_worker_pause_active`) and the delayed reservation as `rm_worker_reserve_total{result="taken"}`.
- [ ] No panel with "No data" in the cluster at M4 with the simulator running (except rare-event counters, which show 0).

## How to test

```bash
deploy/observability/rules/check.sh
deploy/observability/dashboards/check.sh
make up    # or tilt up; open http://localhost:3001 (admin/admin), ride-matching folder
kubectl -n rm-obs get prometheusrules ride-matching
kubectl -n rm-obs port-forward svc/kps-prometheus 9091:9090   # Service name according to I07
# Prometheus → Status → Rules / Alerts
```

## Pitfalls

- **Divergent names**: the metrics came from the specifications, not the code. An empty panel is usually a wrong name or a missing label; check `/metrics` before changing the query.
- **Redpanda lag metric**: consumer group metrics may need to be enabled (Redpanda cluster configuration, I02) and the name varies between versions. Keep the `rm_processor_lag_records` alternative in the panel and in the rule.
- **`rm_processor_lag_records` disappears with 0 replicas**: if the processor goes down, the gauge disappears and the alert based on it does not fire; that is why the Redpanda one is the primary, and a complementary `absent()` is worthwhile.
- **`absent()` and multiple pods**: `sum(rm_relay_is_leader) < 1` does not fire if there is no series at all; combine it with `absent(rm_relay_is_leader)`.
- **Exported uid/id**: exporting a dashboard from the UI brings a numeric `id` and instance datasource uids; clean them up before committing (`check.sh` catches it).
- **Histograms**: `histogram_quantile` needs `sum by (le)`; forgetting `le` yields empty series.
- **Loader glob**: I07 applies `rules/*.yaml` (top level only). The promtool tests live in `rules/tests/` so they are not applied as manifests.

## Implementer notes

Implementado no worktree `rm-Q03`, branch `task/Q03-dashboards` (assignee `subagent-Q03`). Apenas `deploy/observability/dashboards/**`, `deploy/observability/rules/**` e este arquivo foram alterados; nenhum contrato mudou.

Os itens de "Acceptance criteria" ficaram desmarcados de propósito: todos dependem do cluster/Grafana (ou de ferramentas que não existem nesta máquina). O que foi verificado localmente está abaixo.

### Arquivos
- `dashboards/{overview,kafka-lag,matching,locks-fence,gateway,simulator}.json` - Grafana 11 (schemaVersion 39), `uid` `rm-<nome>`, título `RM · <Nome>`, tag `ride-matching`, `refresh: 5s`, janela `now-15m`, datasource fixo `{"type":"prometheus","uid":"prometheus"}`.
- `dashboards/check.sh` - valida JSON, `uid rm-*` único, `id` null, datasources permitidos e compara os `rm_*` usados nas expressões com `metrics.txt`.
- `dashboards/metrics.txt` - 81 nomes extraídos das expressões (sufixos `_bucket`/`_sum`/`_count` incluídos, como o regex do `check.sh`).
- `rules/ride-matching.yaml` - PrometheusRule (namespace `rm-obs`), 4 grupos e 10 alertas.
- `rules/tests/ride-matching.test.yaml` - 7 casos / 12 checagens de alerta: sem líder, um líder, dois líderes, lag 6000 por 3 min (dispara) vs 1 min (não), 10 vs 3 fence perdidos em 5 min.
- `rules/check.sh` - extrai `.spec` com yq, roda `promtool check rules` e `promtool test rules`.

### Decisões e ajustes
- A query `label_values(up{namespace="rm"}, service)` do §1 não funciona: `up` não tem label `service` (o PodMonitor de `deploy/helm/service/templates/podmonitor.yaml` não faz relabeling). As variáveis usam `label_values({__name__=~"rm_.*", namespace="rm"}, service)` e o painel "Serviços up" agrega `up` por `job` (`rm/<serviço>`), o rótulo que existe. O resto segue o §3.
- `dashboards/check.sh` ignora o datasource embutido `-- Grafana --` das annotations; qualquer outro datasource fora de `prometheus`/`${datasource}`/`tempo` é erro.
- Sem data link para o Tempo: os histogramas `rm_*` são do client Go padrão e não gravam exemplars; `"exemplar": true` foi setado nos alvos de latência, mas linkar o valor de latência ao Tempo seria enganoso. O uid `tempo` continua sendo o único não-Prometheus permitido.
- Stats de contadores raros usam `or vector(0)` para mostrar 0 antes do primeiro evento. Painéis com múltiplas séries (CounterVec/GaugeVec sem filhos) ainda mostram "No data" até o primeiro evento com label - não dá para verificar sem cluster.
- `redpanda_kafka_consumer_group_lag_sum{redpanda_group=...}` foi mantido como no §3; o nome depende da versão do Redpanda e precisa ser conferido em `/public_metrics` no cluster.
- Nenhum nome de métrica foi inventado: os 81 nomes vêm das métricas já mergeadas no código.

### Verificação local (feita)
- JSON dos 6 dashboards válido (`ConvertFrom-Json`); checagem equivalente ao `check.sh` (sem jq): 6 uids únicos, `id` null, datasources só `prometheus`/`tempo` (fora a annotation embutida), `metrics.txt` em dia com as expressões.
- Reconciliação contra o código do worktree: todo nome base de `metrics.txt` existe em `internal/*/metrics.go` ou `internal/platform/httpx` (nenhum divergente).
- YAML das regras e dos testes parseado com `go.yaml.in/yaml/v3`: 4 grupos, 10 alertas, 7 casos, 12 checagens; expressões com parênteses/chaves balanceados.
- `bash -n` nos dois `check.sh`.

### Pendente (cluster/Grafana - não executado neste ambiente)
- `dashboards/check.sh` com jq e `rules/check.sh` com promtool/yq: jq, yq, promtool e docker não estão instalados nesta máquina e não há rede para baixá-los. Falta rodar `promtool check rules` + `promtool test rules`.
- `tilt up` e a pasta `ride-matching` no Grafana; `Prometheus → Alerts` com os 10 alertas.
- Reconciliação real com `curl :9090/metrics` de cada serviço e com `/public_metrics` do Redpanda.
- Demonstrações: `make chaos-relay` (líder no `locks-fence`), `k6 run loadtest/ingest.js` (lag no `kafka-lag`) e pause de 35 s (`rm_worker_pause_active` + `reserve_total{result="taken"}`).
- Nenhum painel "No data" no M4 com o simulador rodando.
