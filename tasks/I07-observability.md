---
id: I07
title: Prometheus, Grafana, Tempo, OTel Collector
track: infra
status: review
assignee: subagent-I07
depends_on: [I01]
contracts: [config.md]
---

## Context

Every Go service exposes Prometheus metrics (`rm_*`, label `service`) on the admin `:9090/metrics` and sends OTLP gRPC traces to `otel-collector.rm-obs.svc:4317` (`docs/conventions.md#observability`, `config.md`). This task installs the stack that receives all of this in `rm-obs` and sets up automatic loading of dashboards and rules that Q03 will write in `deploy/observability/dashboards/` and `deploy/observability/rules/`.

## Objective

kube-prometheus-stack (Prometheus + Grafana + operator), Tempo and OpenTelemetry Collector in `rm-obs`; Prometheus discovering `PodMonitor`/`ServiceMonitor`/`PrometheusRule` from any namespace; Grafana at `localhost:3001` with Prometheus and Tempo data sources; service traces visible in Tempo.

## Scope

**In scope**

- Values for `kube-prometheus-stack`, `grafana/tempo`, `open-telemetry/opentelemetry-collector`.
- Infrastructure `PodMonitor`s (Redpanda, Valkey, Temporal, Collector).
- Loader for dashboards (ConfigMaps with the Grafana sidecar label) and rules (`PrometheusRule`) from Q03's folders.
- `deploy/observability/Tiltfile` with resources `kps`, `tempo`, `otel-collector`, `obs-extras`.

**Out of scope**

- Contents of `deploy/observability/dashboards/**` and `deploy/observability/rules/**` (Q03).
- `PodMonitor` for the Go services (comes from the I06 chart).
- metrics-server for HPA (I08, `CHANGES.md` C26).

## Files

May create/modify:

- `deploy/observability/**` **except** `deploy/observability/dashboards/**` and `deploy/observability/rules/**`
  (e.g.: `kps-values.yaml`, `tempo-values.yaml`, `otel-collector-values.yaml`, `monitors/*.yaml`, `Tiltfile`)

## Specification

### 1. kube-prometheus-stack

- Repo `https://prometheus-community.github.io/helm-charts` (name `prometheus-community`), chart `kube-prometheus-stack`, pinned version. Release **`kps`**, namespace `rm-obs`.

`kps-values.yaml`:

```yaml
fullnameOverride: kps
alertmanager:
  enabled: false                 # alerts only visible in Prometheus/Grafana
kubeEtcd: { enabled: false }     # inaccessible in kind
kubeControllerManager: { enabled: false }
kubeScheduler: { enabled: false }
kubeProxy: { enabled: false }
prometheus:
  prometheusSpec:
    retention: 2d
    scrapeInterval: 15s
    evaluationInterval: 15s
    serviceMonitorSelectorNilUsesHelmValues: false
    podMonitorSelectorNilUsesHelmValues: false
    ruleSelectorNilUsesHelmValues: false
    serviceMonitorNamespaceSelector: {}
    podMonitorNamespaceSelector: {}
    ruleNamespaceSelector: {}
    enableRemoteWriteReceiver: false
    resources:
      requests: { cpu: 100m, memory: 512Mi }
      limits:   { memory: 1536Mi }
grafana:
  adminUser: admin
  adminPassword: admin
  defaultDashboardsTimezone: browser
  sidecar:
    dashboards:
      enabled: true
      label: grafana_dashboard
      labelValue: "1"
      searchNamespace: ALL
      folderAnnotation: grafana_folder
      provider: { foldersFromFilesStructure: true }
    datasources:
      enabled: true
      defaultDatasourceEnabled: true   # Prometheus as default (uid: prometheus)
  additionalDataSources:
    - name: Tempo
      type: tempo
      uid: tempo
      url: http://tempo.rm-obs.svc:3200
      access: proxy
      jsonData:
        tracesToMetrics: { datasourceUid: prometheus }
        serviceMap: { datasourceUid: prometheus }
        nodeGraph: { enabled: true }
  grafana.ini:
    auth.anonymous: { enabled: true, org_role: Viewer }
prometheus-node-exporter:
  hostRootFsMount: { enabled: false }   # required in kind on Docker Desktop
```

Ensure the Prometheus data source has `uid: prometheus` (key `grafana.sidecar.datasources.uid` or equivalent in the version), because Q03's dashboards reference that uid.

### 2. Tempo

- Repo `https://grafana.github.io/helm-charts` (name `grafana`), chart `grafana/tempo` (monolithic), release **`tempo`**, namespace `rm-obs` → Service `tempo` (3200 HTTP, 4317 OTLP gRPC).

`tempo-values.yaml`:

```yaml
fullnameOverride: tempo
tempo:
  retention: 24h
  receivers:
    otlp:
      protocols:
        grpc: { endpoint: 0.0.0.0:4317 }
        http: { endpoint: 0.0.0.0:4318 }
  metricsGenerator:
    enabled: true
    remoteWriteUrl: http://kps-prometheus.rm-obs.svc:9090/api/v1/write
persistence:
  enabled: false
```

If you enable `metricsGenerator`, enable `prometheus.prometheusSpec.enableRemoteWriteReceiver: true` in kps (and adjust the item above); otherwise disable the generator. Choose one option and record it.

### 3. OpenTelemetry Collector

- Repo `https://open-telemetry.github.io/opentelemetry-helm-charts` (name `open-telemetry`), chart `opentelemetry-collector`, release **`otel-collector`**, namespace `rm-obs` → Service `otel-collector` (`fullnameOverride`).

`otel-collector-values.yaml`:

```yaml
fullnameOverride: otel-collector
mode: deployment
replicaCount: 1
image:
  repository: otel/opentelemetry-collector-contrib   # required in new versions of the chart
command:
  name: otelcol-contrib
presets:
  kubernetesAttributes: { enabled: true }   # adds k8s.pod.name etc.
ports:
  otlp:      { enabled: true, containerPort: 4317, servicePort: 4317, protocol: TCP }
  otlp-http: { enabled: true, containerPort: 4318, servicePort: 4318, protocol: TCP }
  prom-exporter: { enabled: true, containerPort: 8889, servicePort: 8889, protocol: TCP }
  metrics:   { enabled: true, containerPort: 8888, servicePort: 8888, protocol: TCP }
  jaeger-compact: { enabled: false }
  jaeger-thrift:  { enabled: false }
  jaeger-grpc:    { enabled: false }
  zipkin:         { enabled: false }
config:
  receivers:
    otlp:
      protocols:
        grpc: { endpoint: ${env:MY_POD_IP}:4317 }
        http: { endpoint: ${env:MY_POD_IP}:4318 }
  processors:
    memory_limiter: { check_interval: 1s, limit_percentage: 80, spike_limit_percentage: 25 }
    batch: {}
  exporters:
    otlp/tempo:
      endpoint: tempo.rm-obs.svc:4317
      tls: { insecure: true }
    prometheus:
      endpoint: ${env:MY_POD_IP}:8889
      namespace: otel
      resource_to_telemetry_conversion: { enabled: true }
    debug: { verbosity: basic }
  service:
    pipelines:
      traces:  { receivers: [otlp], processors: [memory_limiter, batch], exporters: [otlp/tempo] }
      metrics: { receivers: [otlp], processors: [memory_limiter, batch], exporters: [prometheus] }
      logs:    { receivers: [otlp], processors: [memory_limiter, batch], exporters: [debug] }
resources:
  requests: { cpu: 50m, memory: 128Mi }
  limits:   { memory: 512Mi }
```

OTLP metrics from the services (e.g. from the Temporal SDK) get the `otel_` prefix in Prometheus via the `prometheus` exporter (port 8889), separate from the `rm_*` metrics that come from direct scraping.

### 4. Infrastructure monitors (`monitors/*.yaml`, resource `obs-extras`)

| File | Kind | Target namespace | Selector | Endpoint |
|---|---|---|---|---|
| `redpanda.yaml` | PodMonitor | rm-infra | `app.kubernetes.io/name: redpanda` | port `admin` (9644), path `/public_metrics` |
| `valkey.yaml` | PodMonitor | rm-infra | `app.kubernetes.io/name: valkey` | port `metrics` (9121), `/metrics` |
| `temporal.yaml` | PodMonitor | rm-infra | `app.kubernetes.io/name: temporal` | port `metrics` (9090), `/metrics` |
| `otel-collector.yaml` | ServiceMonitor | rm-obs | `app.kubernetes.io/name: opentelemetry-collector` | ports `prom-exporter` and `metrics` |

The `PodMonitor`s live in `rm-obs` with `namespaceSelector.matchNames: [rm-infra]`. If the port name in the pod is different (charts vary), use a numeric `targetPort`.

### 5. Q03 dashboards and rules (loaders)

In the `Tiltfile`, for each existing `dashboards/**/*.json`: generate a `ConfigMap` in `rm-obs` with the label `grafana_dashboard: "1"` and the annotation `grafana_folder: ride-matching` (use `local('kubectl create configmap ... --dry-run=client -o yaml')` or `blob()` with YAML assembled in Starlark). For each existing `rules/*.yaml` (which Q03 will write as `PrometheusRule`), `k8s_yaml(f)`. Both in the `obs-extras` resource. Nonexistent folders = nothing to do, no error.

### 6. `deploy/observability/Tiltfile`

```python
load('ext://helm_resource', 'helm_resource', 'helm_repo')
load('../kind/lib/Tiltfile', 'deps')

helm_repo('prometheus-community', 'https://prometheus-community.github.io/helm-charts', resource_name='repo-prometheus', labels=['obs'])
helm_repo('grafana', 'https://grafana.github.io/helm-charts', resource_name='repo-grafana', labels=['obs'])
helm_repo('open-telemetry', 'https://open-telemetry.github.io/opentelemetry-helm-charts', resource_name='repo-otel', labels=['obs'])

helm_resource('kps', 'prometheus-community/kube-prometheus-stack', namespace='rm-obs',
              flags=['--version', '<v>', '-f', 'kps-values.yaml', '--wait', '--timeout', '15m'],
              resource_deps=['repo-prometheus'] + deps('namespaces'), labels=['obs'])
helm_resource('tempo', 'grafana/tempo', namespace='rm-obs',
              flags=['--version', '<v>', '-f', 'tempo-values.yaml', '--wait'],
              resource_deps=['repo-grafana'] + deps('namespaces'), labels=['obs'])
helm_resource('otel-collector', 'open-telemetry/opentelemetry-collector', namespace='rm-obs',
              flags=['--version', '<v>', '-f', 'otel-collector-values.yaml', '--wait'],
              resource_deps=['repo-otel', 'tempo'], labels=['obs'])
# Grafana port-forward: 3001 -> svc/kps-grafana:80 (e.g. local_resource with serve_cmd or extra k8s_resource)
# obs-extras: monitors + dashboards + rules, resource_deps=['kps']
```

The requirement is: `http://localhost:3001` opens Grafana.

## Metrics and logs

- Prometheus must have `UP` targets for: each Go service present (via I06's PodMonitor), redpanda, valkey, temporal, otel-collector, kubelet/cAdvisor, node-exporter, kube-state-metrics.
- Names that Q03 will use depend on this stack: `rm_*` (services), `container_cpu_usage_seconds_total`, `kube_deployment_status_replicas`, `kube_statefulset_status_replicas` (gateway and simulator are StatefulSets, C20), `kube_horizontalpodautoscaler_status_current_replicas`, `redis_*`, `redpanda_*` metrics.

## Acceptance criteria

- [x] `tilt up` leaves `kps`, `tempo`, `otel-collector`, `obs-extras` green.
- [x] `http://localhost:3001` (admin/admin) opens Grafana; Prometheus (uid `prometheus`, default) and Tempo (uid `tempo`) datasources pass in "Save & test".
- [x] `kubectl -n rm-obs port-forward svc/kps-prometheus 9090` and the Targets page shows `UP` for redpanda, valkey, temporal, and otel-collector (when the components exist).
- [x] `kubectl get svc -n rm-obs otel-collector` exposes 4317; from a pod in `rm`, `nc -zv otel-collector.rm-obs.svc 4317` connects.
- [x] End-to-end trace: send a test span with `telemetrygen` (`kubectl run -n rm tg --rm -it --image=ghcr.io/open-telemetry/opentelemetry-collector-contrib/telemetrygen:latest -- traces --otlp-endpoint otel-collector.rm-obs.svc:4317 --otlp-insecure --traces 5`) and find it in Grafana → Explore → Tempo (service `telemetrygen`).
- [x] A `PodMonitor` in `rm` (e.g., created by I06) is discovered without extra labels (nil selectors).
- [x] Putting any dashboard JSON in `deploy/observability/dashboards/test.json` (locally) makes the dashboard appear in Grafana's `ride-matching` folder; remove it afterward.
- [x] A test `PrometheusRule` in `deploy/observability/rules/` appears in Prometheus → Rules.

## How to test

```bash
make up
kubectl -n rm-obs get pods,svc
kubectl -n rm-obs port-forward svc/kps-prometheus 9090 &   # http://localhost:9090/targets
open http://localhost:3001
kubectl run -n rm tg --rm -it --image=ghcr.io/open-telemetry/opentelemetry-collector-contrib/telemetrygen:latest -- \
  traces --otlp-endpoint otel-collector.rm-obs.svc:4317 --otlp-insecure --traces 5
```

## Pitfalls

- **Prometheus selectors**: without `*SelectorNilUsesHelmValues: false`, Prometheus only sees monitors with the `release: kps` label and ignores I06's.
- **node-exporter on Docker Desktop/WSL** fails with `hostRootFsMount`; disable it.
- **Collector image**: recent chart versions require an explicit `image.repository`; `contrib` is required for the `prometheus` exporter and `k8sattributes`.
- **`MY_POD_IP`** is injected by the chart; using `0.0.0.0` also works, but generates a warning.
- **Collector Service name**: without `fullnameOverride` it becomes `otel-collector-opentelemetry-collector`, and the default `OTEL_EXPORTER_OTLP_ENDPOINT` breaks.
- **Large CRDs** from kube-prometheus-stack can exceed the annotation limit of `kubectl apply`; `helm_resource` uses `helm install` and avoids this. Do not convert to `k8s_yaml(helm(...))`.
- **Memory**: Prometheus + Grafana ~1 GB; keep retention short.

## Implementer notes

Implemented on branch `task/I07-observability` (assignee `subagent-I07`). Only `deploy/observability/**` and this task file were changed; no shared files.

### Files
- `deploy/observability/Tiltfile` - repos `repo-prometheus`/`repo-grafana`/`repo-otel`, helm resources `kps`, `tempo`, `otel-collector`, the `grafana` port-forward (3001 -> `svc/kps-grafana:80`) and `obs-extras`.
- `deploy/observability/kps-values.yaml`, `tempo-values.yaml`, `otel-collector-values.yaml`.
- `deploy/observability/monitors/{redpanda,valkey,temporal,otel-collector}.yaml`.

### Versions (pinned in the Tiltfile)
- kube-prometheus-stack `96.2.1`, grafana/tempo `1.24.4`, opentelemetry-collector `0.184.3`.
- The Tempo chart prints a "chart is deprecated" warning; it is still the monolithic `grafana/tempo` chart the task specifies.

### Decisions
- **metricsGenerator**: kept enabled and set `prometheus.prometheusSpec.enableRemoteWriteReceiver: true` (one of the two options the task allows). I also added the generator processors (`service_graphs`, `span_metrics`) and the per-tenant override `metrics_generator.processors`: without them Tempo runs the generator but produces no series, and the `serviceMap` configured in the Tempo datasource would stay empty. Verified 12 `traces_*` series arriving in Prometheus after a test trace.
- `grafana.sidecar.dashboards.provider.foldersFromFilesStructure: true` is kept together with `folderAnnotation: grafana_folder`: the sidecar writes `ride-matching/<file>.json` from the annotation and the provider turns that directory into the Grafana folder (verified in the sidecar log and in Grafana's `/api/search`).
- The dashboards loader uses `git ls-files --cached --others --exclude-standard` + `read_file`/`encode_json`/`blob` instead of `glob`, which Tilt's Starlark does not provide. Missing `dashboards/`/`rules/` folders return no files, no error.
- The rules loader applies only top-level `rules/*.yaml` (Q03's `rules/tests/**` is excluded) and reads each doc to register its object under `obs-extras`.

### Deviations
- `otel-collector-values.yaml`: the OTLP endpoints are in block style - the inline `{ endpoint: ${env:MY_POD_IP}:4317 }` from the task spec is invalid YAML for Helm.
- `resource_to_telemetry_conversion` was removed: the pinned collector (0.166) rejects it ("disabled by the exporter.prometheus.DisableResourceToTelemetryConversion feature gate") and crash-loops. `otlp/tempo` was renamed to `otlp_grpc/tempo` (the old name is a deprecated alias in this version). No functional change.

### Verification (kind cluster `rm`, shared with other tasks)
- Installed the three charts with Helm in `rm-obs` and ran the whole Tiltfile with `tilt ci` (Tilt 0.38): "SUCCESS. All workloads are healthy." (`kps`, `tempo`, `otel-collector`, `obs-extras`, `grafana` green).
- Grafana 13.4 at `localhost:3001` (admin/admin): Prometheus datasource uid `prometheus` (default) and Tempo uid `tempo`; the health endpoint returns OK for both ("Save & test" equivalent).
- Prometheus targets UP: `redpanda` (port `admin` 9644), `otel-collector` (`prom-exporter` 8889 and `metrics` 8888). Valkey and Temporal were not installed in the shared cluster during this session, so their PodMonitors are applied but have no pods to scrape yet.
- Selectors are empty (`podMonitorSelector: {}`, etc.), so a `PodMonitor` in `rm` is discovered with the same mechanism (verified with the `rm-obs` monitors; there was no I06 chart in this worktree to create one in `rm`).
- `otel-collector` Service exposes 4317; `telemetrygen` from a pod in `rm` connected to `otel-collector.rm-obs.svc:4317` and its 5 traces appear in Tempo (`service.name=telemetrygen`).
- `dashboards/test.json` -> sidecar wrote it into `/tmp/dashboards/ride-matching` and Grafana listed it in the `ride-matching` folder (test file and ConfigMap removed afterwards).
- `rules/test-rule.yaml` -> `RmTestAlert` visible in Prometheus `/api/v1/rules` (test file and PrometheusRule removed afterwards).
- Helm 4 note: the first `helm install` of kube-prometheus-stack can fail with "no matches for kind Prometheus" because its CRDs are created in the same release; a retry (Tilt retry) succeeds. Helm 3 normally installs it in one go.

