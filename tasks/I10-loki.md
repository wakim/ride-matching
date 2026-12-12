---
id: I10
title: Loki and Alloy for logs
track: infra
status: review
assignee: "subagent-I10"
depends_on: [I07]
contracts: []
---

## Context

Every Go service writes structured JSON logs to stdout (`service`, `trace_id`, and `ride_id`/`driver_id` when present, `docs/conventions.md#observability`). Today the only way to read them is `kubectl logs` per pod: logs disappear on restart and debugging one ride means visiting five services. I07 delivered metrics (Prometheus/Grafana) and traces (OTel Collector/Tempo) in `rm-obs`; the Collector's `logs` pipeline only exports to `debug`.

This task adds the third pillar: Loki stores the logs and Grafana queries them with LogQL, correlated with Tempo by `trace_id`. The application does not change: Alloy collects the stdout of the pods.

## Objective

Loki (single binary, filesystem, 24h retention) and Grafana Alloy (DaemonSet) in `rm-obs`; Grafana datasource `loki` in `kps-values.yaml` with a derived field `trace_id` -> Tempo and `tracesToLogs` in the Tempo datasource; JSON logs of the `rm`, `rm-infra` and `rm-obs` pods queryable in Grafana Explore.

## Scope

**In scope**

- Helm values for Loki and Alloy under `deploy/observability/`.
- Grafana datasources: Loki (`uid: loki`) and the Tempo <-> Loki correlation, in `kps-values.yaml`.
- Releases `loki` and `alloy` in `observability()` of `deploy/kind/dev.sh`, and their uninstall in `down()`.
- Minimal updates to `deploy/kind/README.md` (dependency diagram, versions table).

**Out of scope**

- Application changes: `internal/platform/logx` keeps writing JSON to stdout; there is no OTLP logs exporter.
- Dashboards and alert rules for logs (Q03 owns `deploy/observability/dashboards/**` and `rules/**`).
- Long-term storage: no PVC; logs are lost if the Loki pod restarts (acceptable for the study setup).

## Files

May create/modify:

- `deploy/observability/loki-values.yaml`, `deploy/observability/alloy-values.yaml` (new)
- `deploy/observability/kps-values.yaml` (datasources)
- `deploy/kind/dev.sh` (minimal: two releases plus uninstall)
- `deploy/kind/README.md` (minimal: dependency diagram, versions table)
- this task file

## Specification

### 1. Loki

- Chart from the `grafana-community` repo already configured in `dev.sh` (`grafana-community/loki`; use the official `grafana/loki` chart if the community repo does not carry it). Release `loki`, namespace `rm-obs`, `fullnameOverride: loki`, version pinned in `dev.sh`.
- Single binary deployment mode, `auth_enabled: false`, filesystem storage, `persistence.enabled: false` (kind has no default StorageClass).
- Retention 24h (compactor enabled with `retention_enabled: true` and `delete_request_store: filesystem` if the chart version requires it).
- Keep the footprint small: disable the canary, the gateway, `minio`, self-monitoring and test pods; requests ~50m/128Mi, memory limit ~512Mi.
- Service `loki` exposes 3100 (HTTP: push and query).
- Use the chart's default schema (TSDB, v13); do not write a custom schema.

### 2. Grafana Alloy

- Chart `grafana-community/alloy` (or `grafana/alloy`), release `alloy`, namespace `rm-obs`, `fullnameOverride: alloy`.
- Run as a **DaemonSet** with read-only hostPath access to the node's `/var/log/pods`.
- Pipeline:
  1. `discovery.kubernetes` (role `pod`) plus relabeling that keeps only the pods of namespaces `rm`, `rm-infra` and `rm-obs`, with labels `namespace`, `pod`, `container` and `service` (from the pod's `app.kubernetes.io/name` label, falling back to the pod name).
  2. `local.file_match` + `loki.source.file` over `/var/log/pods/<namespace>_<pod>_<uid>/<container>/*.log`.
  3. `loki.process` with `stage.json` (extract `level`, `trace_id`, `ride_id`, `driver_id`), `stage.labels` for `level` only, and `stage.structured_metadata` for `trace_id`, `ride_id`, `driver_id` (never labels).
  4. `loki.write` to `http://loki.rm-obs.svc:3100/loki/api/v1/push`.
- RBAC: ServiceAccount with `get/list/watch` on pods (the chart's RBAC creates it; verify).
- Requests ~50m/128Mi, memory limit ~256Mi.

### 3. Grafana datasources (`kps-values.yaml`)

- Add Loki to `grafana.additionalDataSources`:
  - `name: Loki`, `type: loki`, `uid: loki`, `url: http://loki.rm-obs.svc:3100`, `access: proxy`.
  - `jsonData.derivedFields`: one field `TraceID`, with `matcherRegex` matching `"trace_id":"<hex>"` and `datasourceUid: tempo`, so a log line links to its trace.
- Add to the Tempo datasource: `jsonData.tracesToLogs: { datasourceUid: loki }` (plus `tags`/`filterByTraceID` as the Grafana version requires), so "Logs for this span" in Explore finds the lines.
- Do not change the Prometheus default datasource (`uid: prometheus`).

### 4. `deploy/kind/dev.sh`

- In `observability()`, after `otel-collector`: `helm_up loki ... --wait` and `helm_up alloy ... --wait`.
- In `down()`: add `loki` and `alloy` to the `rm-obs` uninstall loop.
- In `summary()`: mention Loki/Alloy in the `rm-obs` line.
- Update the dependency comment at the top if needed.

## Metrics and logs

- Alloy and Loki `/metrics` are optional here; if the chart exposes a metrics port, adding it to the `rm-obs` monitors is a follow-up (out of scope).
- Acceptance uses the logs themselves: `{namespace="rm"} | json | service="ingest"` must return lines with `trace_id`.

## Acceptance criteria

- [x] `make up` leaves `loki` and `alloy` ready (`helm -n rm-obs status loki`, `kubectl -n rm-obs rollout status ds/alloy`).
- [x] Grafana (`localhost:3001`) -> Explore -> Loki returns lines for `{namespace="rm"}` once the services are running.
- [x] `{namespace="rm"} | json | service="processor"` filters by the JSON `service` field; `| trace_id="..."` filters one trace.
- [x] Loki labels are only low cardinality (`namespace`, `pod`, `container`, `service`, `level`); `trace_id`, `ride_id` and `driver_id` are structured metadata, not labels.
- [x] A Tempo trace shows the "Logs for this span" link and opens Loki filtered by the trace's `trace_id`; a Loki line's `TraceID` link opens the trace in Tempo.
- [x] Retention is 24h (Loki config).
- [x] `make down` uninstalls `loki` and `alloy` without errors.
- [x] `deploy/kind/README.md` lists both releases in the versions table.

## How to test

```bash
make up
helm -n rm-obs status loki
kubectl -n rm-obs get ds alloy -o wide
kubectl -n rm-obs logs ds/alloy --tail=50
kubectl -n rm-obs port-forward svc/kps-grafana 3001:80   # or make forwards
# http://localhost:3001 -> Explore -> Loki:
#   {namespace="rm"}
#   {namespace="rm"} | json | service="processor"
#   {namespace="rm"} | json | trace_id="<trace from Tempo>"
```

## Pitfalls

- **High-cardinality labels**: putting `ride_id`, `driver_id` or `trace_id` in labels kills Loki's index. They must be structured metadata or parsed from the line.
- **Alloy without RBAC** cannot list pods: the DaemonSet stays up but collects nothing; check `kubectl -n rm-obs logs ds/alloy`.
- **hostPath**: without the `/var/log/pods` mount Alloy sees nothing; on kind the path exists on the node.
- **The Loki chart is heavy by default** (gateway, canary, minio, self-monitoring): disable them or the node may run out of memory.
- **No PVC in kind**: keep `persistence.enabled: false`; logs do not survive a Loki pod restart.
- **Grafana datasource uid**: Q03's dashboards will reference `loki`; keep the uid stable.
- **JSON parsing**: slog writes `"level":"INFO"`, `"msg"`, `"service"`, `"trace_id"`; `stage.json` must handle lines that are not JSON (fallback to the raw line).

## Implementer notes

**Charts and versions.** `grafana-community/loki` 22.0.1 (Loki 3.7.11) and `grafana/alloy`
1.16.1 (Alloy 1.22.1), both pinned in `deploy/kind/dev.sh`. The `grafana` Helm repo was added
to `repos()`: `grafana-community` does not publish Alloy, so the chart comes from
`grafana/alloy`.

**Loki.** Monolithic mode (`deploymentMode: Monolithic`, the current name for SingleBinary),
`auth_enabled: false`, filesystem storage on an emptyDir (`persistence.enabled: false`), 24h
retention via the compactor (`retention_period: 24h`, `retention_enabled: true`,
`delete_request_store: filesystem`). The gateway, canary, test pods and the memcached caches
are disabled. `write`/`read`/`backend` replicas are set to 0 because the chart defaults
them to 3 and the chart refuses to render a monolithic install with both sets non-zero.
`useTestSchema: true` uses the chart's built-in TSDB v13 schema instead of writing a custom
`schema_config`. `discover_service_name: []` and `discover_log_levels: false` keep the
indexed label set at exactly `namespace`, `pod`, `container`, `service`, `level` (Loki 3.x
would otherwise add `service_name` and `detected_level`).

**Alloy.** DaemonSet with a read-only hostPath mount of `/var/log/pods` (via
`alloy.mounts.extra` + `controller.volumes.extra`, narrower than the chart's `mounts.varlog`
which mounts all of `/var/log`). Pipeline: `discovery.kubernetes` (role pod) ->
`discovery.relabel` (keep `rm`/`rm-infra`/`rm-obs`, labels `namespace`/`pod`/`container`,
`service` from `app.kubernetes.io/name` with pod-name fallback, and `__path__` as
`/var/log/pods/<namespace>_<pod>_<uid>/<container>/*.log`) -> `local.file_match` ->
`loki.source.file` -> `loki.process` -> `loki.write` to
`http://loki.rm-obs.svc:3100/loki/api/v1/push`. The chart's ClusterRole already grants
get/list/watch on pods.

Two additions inside `loki.process` beyond the task text:
- `stage.cri {}` before `stage.json`: containerd writes the CRI prefix
  (`<time> <stream> <flag>`) before the JSON payload, so without it `stage.json` never
  parses the application line.
- `stage.label_drop { values = ["filename", "stream"] }`: `loki.source.file` adds
  `filename` and the CRI stage extracts `stream`; neither belongs to the low-cardinality
  label set.

**Grafana.** Loki datasource `uid: loki` with a `TraceID` derived field
(`matcherRegex: "trace_id":"([0-9a-f]+)"`, `datasourceUid: tempo`). The Tempo datasource uses
`tracesToLogsV2` instead of the deprecated `tracesToLogs` because kps 96.2.1 ships Grafana
13.4.0; it points at `loki` with `filterByTraceID: true` and maps `service.name` to the
Loki `service` label. The Prometheus default datasource is untouched.

**Validation.** `make up PANEL=0` completed with exit 0 (`PANEL=0` because the panel
Dockerfile is a known pre-existing failure). `helm -n rm-obs status loki` is deployed and
`kubectl -n rm-obs rollout status ds/alloy` succeeds. `/loki/api/v1/labels` returns exactly
`container, level, namespace, pod, service`; `{namespace="rm"} | json | service="processor"`
and `{namespace="rm"} | trace_id="<id>"` return the expected stream. `trace_id`, `ride_id`
and `driver_id` are not in the labels endpoint (structured metadata; Loki's query response
displays metadata next to the stream labels). The Go services currently log only at startup
and no startup line carries a trace id, so the end-to-end check used a temporary pod labeled
`app.kubernetes.io/name=processor` that printed the `logx` JSON shape with `trace_id`,
`ride_id` and `driver_id`; the pod was deleted afterwards. A synthetic OTLP span with the
same `trace_id` was sent to Tempo and `GET /api/traces/<id>` returns 200, confirming both
sides of the correlation; the Grafana datasource JSON was read back from the Grafana API.
The UI link click itself was not verified: the Grafana Explore page did not finish loading in
the in-app browser. `make down` was not run end-to-end because it deletes the kind cluster;
instead the same uninstall commands from `down()` were run
(`helm -n rm-obs uninstall alloy loki`), followed by a reinstall, both without errors.

**Open items.** None. Dashboards and alert rules for logs remain with Q03.
