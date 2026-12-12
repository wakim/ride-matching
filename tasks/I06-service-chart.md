---
id: I06
title: Generic Helm chart, values for all services, builds in Tilt
track: infra
status: review
assignee: subagent-I06
depends_on: [I01]
contracts: [config.md, kafka.md, http-api.md]
---

## Context

The services (B01–B12, W01) **do not touch `deploy/`** (`TODO.md#how-to-parallelize`). This task creates, in one go, the generic chart that installs any Go service, the values for **all** services in `docs/contracts/config.md`, and the services section of the Tiltfile (image build + deploy + port-forward). Once a service has `cmd/<svc>/main.go`, it shows up in Tilt automatically, with nobody editing deploy.

## Objective
`deploy/helm/service` (chart), `deploy/helm/values/<svc>.yaml` for `ingest`, `processor`, `rideapi`, `worker`, `relay`, `gateway`, `simulator`, `panel`, and `deploy/helm/Tiltfile` that builds and brings up each existing service in `rm` with the correct env, ports, probes, resources, replicas, HPA, and `PodMonitor`.

## Scope

**In scope**

- Chart `deploy/helm/service` (Deployment or StatefulSet, Services, HPA, PodMonitor, Secret ref, Downward API).
- Common and per-service values.
- Dev Secret `rm-dev` with `DEV_JWT_SECRET`.
- `deploy/helm/Tiltfile` with `docker_build` and deploy of each service, port-forwards, and dependencies.

**Out of scope**

- `ScaledObject`s (I08, in `deploy/helm/scaling/**`). Here we only leave the replicas of `processor` and `worker` under external control.
- OSRM (I09) and the `migrate` Job (I03).
- Panel Dockerfile (W01, in `web/panel/`).
- Service code.

## Files

May create/modify:

- `deploy/helm/**` **except** `deploy/helm/scaling/**` (which belongs to I08): `deploy/helm/service/**`, `deploy/helm/values/**`, `deploy/helm/secrets/**`, `deploy/helm/Tiltfile`
- Tilt services section = `deploy/helm/Tiltfile` (already included by the root `Tiltfile`, I01)

## Specification

### 1. Chart `deploy/helm/service`

`Chart.yaml`: `name: service`, `version: 0.1.0`, `appVersion: dev`.

`values.yaml` (defaults; each key documented in a comment):

```yaml
name: ""                    # required; = service name = service label
kind: Deployment            # Deployment | StatefulSet
image:
  repository: ""            # default: ridematching/<name>
  tag: dev
  pullPolicy: IfNotPresent
replicas: 1
manageReplicas: true        # false → the replicas field is omitted (KEDA/HPA controls it)
ports:
  http: 8080                # null for services without a public API
  admin: 9090               # null for the panel
service:
  enabled: true
  port: 8080                # Service port
  targetPort: http          # http | admin
headless:
  enabled: false            # StatefulSet: Service "<name>-headless"
simReplicasEnv: false       # true only in simulator: generates SIM_REPLICAS from replicas
env: {}                     # map VAR: value (strings)
secretEnv: []               # [{name: DEV_JWT_SECRET, secret: rm-dev, key: DEV_JWT_SECRET}]
podNameEnv: true            # injects POD_NAME via Downward API
probes:
  type: admin               # admin (/healthz,/readyz on the admin port) | http (path on the http port) | tcp
  httpPath: /
  readiness: { initialDelaySeconds: 3, periodSeconds: 5, failureThreshold: 3 }
  liveness:  { initialDelaySeconds: 10, periodSeconds: 10, failureThreshold: 6 }
resources:
  requests: { cpu: 50m, memory: 64Mi }
  limits:   { cpu: 500m, memory: 256Mi }
hpa:
  enabled: false
  minReplicas: 1
  maxReplicas: 4
  cpuUtilization: 70
podMonitor:
  enabled: true             # requires the kube-prometheus-stack CRD (I07)
terminationGracePeriodSeconds: 25   # > 20 s graceful shutdown (conventions.md)
```

Required templates:

- `_helpers.tpl`: labels `app.kubernetes.io/name: <name>`, `app.kubernetes.io/part-of: ride-matching`, `service: <name>`; selector by `app.kubernetes.io/name`.
- `workload.yaml`: `Deployment` or `StatefulSet` depending on `kind`.
  - `replicas` only if `manageReplicas`.
  - StatefulSet: `serviceName: <name>-headless` (requires `headless.enabled: true`; fail with `fail` if not), `podManagementPolicy: Parallel`. If `simReplicasEnv`, **`SIM_REPLICAS` env generated automatically** from `.Values.replicas` (guarantees the `config.md` rule: `SIM_REPLICAS` equal to `replicas`). Two services use StatefulSet: `simulator` and `gateway` (C20); only `simulator` enables `simReplicasEnv`.
  - Always-present env: `SERVICE_NAME=<name>`, `HTTP_ADDR=:<ports.http>` (if present), `ADMIN_ADDR=:<ports.admin>` (if present); then `env` (sorted by key to avoid false diffs); then `secretEnv` via `secretKeyRef`; `POD_NAME` via `fieldRef: metadata.name` if `podNameEnv`.
  - Container ports named `http` and `admin`.
  - Probes: `admin` → readiness `GET /readyz` and liveness `GET /healthz` on the `admin` port; `http` → `GET httpPath` on the `http` port; `tcp` → `tcpSocket`.
  - `securityContext`: `runAsNonRoot: true`, `readOnlyRootFilesystem: true`, `allowPrivilegeEscalation: false` (distroless nonroot). For the panel, `readOnlyRootFilesystem` is configurable (`securityContext.readOnlyRootFilesystem`).
  - Annotation `checksum/env` with a hash of `env` to restart pods when env changes.
- `service.yaml`: `ClusterIP` `<name>` (if `service.enabled`) with port `service.port` → `targetPort`. Port name: `http` or `admin`.
- `headless.yaml`: `<name>-headless`, `clusterIP: None`, `publishNotReadyAddresses: true`, same port.
- `hpa.yaml`: `autoscaling/v2` with CPU `averageUtilization` (if `hpa.enabled`; requires `manageReplicas: false`, fail with `fail` if both are true).
- `podmonitor.yaml`: `monitoring.coreos.com/v1 PodMonitor` `<name>` with `podMetricsEndpoints: [{port: admin, path: /metrics, interval: 15s}]` (only if `ports.admin` and `podMonitor.enabled`).

### 2. Values

`deploy/helm/values/_common.yaml` (applied to all Go services, before the specific one):

```yaml
env:
  LOG_LEVEL: info
  KAFKA_BROKERS: redpanda.rm-infra.svc:9092
  VALKEY_ADDR: valkey.rm-infra.svc:6379
  PG_DSN: postgres://rm:rm@postgres.rm-infra.svc:5432/rm?sslmode=disable
  TEMPORAL_ADDR: temporal-frontend.rm-infra.svc:7233
  TEMPORAL_NAMESPACE: default
  OTEL_EXPORTER_OTLP_ENDPOINT: http://otel-collector.rm-obs.svc:4317
  DEV_MODE: "true"
  TIME_WARP: "1"
  SIM_EPOCH_MS: "1767225600000"   # C23; common to all Go services
```

Note: in Helm, the specific file's `env` **merges** with the common one (maps do a deep merge). That's why `env` is a map, not a list.

`deploy/helm/secrets/rm-dev.yaml`: `Secret rm-dev` in `rm`, `stringData.DEV_JWT_SECRET: dev-only-change-me-0123456789abcdef` (32+ bytes; dev only, comment this).

Per-service values table (mandatory values; specific env with the defaults from `config.md`, made explicit so they are visible):

| Service | kind | replicas | ports (http/admin) | Service | probes | resources (req → lim) | HPA / scaling | specific env | secretEnv |
|---|---|---|---|---|---|---|---|---|---|
| `ingest` | Deployment | — (HPA) | 8080/9090 | `ingest:8080`→http | admin | 100m/128Mi → 1/256Mi | HPA min 1, max 4, CPU 70% (`config.md#scaling-keda-and-hpa`) | `INGEST_MAX_BATCH: "5000"` | — |
| `processor` | Deployment | 1, `manageReplicas: false` | —/9090 | none (`service.enabled: false`) | admin | 100m/128Mi → 1/256Mi | KEDA (I08), min 1, max 12 | `GEOFENCE_RADIUS_M: "50"`, `GEOFENCE_MAX_SPEED_KMH: "5"`, `GEOFENCE_READINGS: "2"`, `MAX_PLAUSIBLE_SPEED_KMH: "150"` | — |
| `rideapi` | Deployment | — (HPA) | 8080/9090 | `rideapi:8080`→http | admin | 100m/128Mi → 1/256Mi | HPA min 1, max 4, CPU 70% | `OFFER_TIMEOUT_S: "10"`, `MAX_ROUNDS: "5"`, `SEARCH_RADII_M: "1000,2000,3000,5000,8000"`, `ARRIVAL_WAIT_S: "300"`, `RIDE_ID_NAMESPACE: "6f1c1f7e-3f1e-4f3a-9f5e-2b7f0c1d2e3a"` | `DEV_JWT_SECRET` from `rm-dev` |
| `worker` | Deployment | 1, `manageReplicas: false` | —/9090 | `worker:9090`→admin | admin | 100m/128Mi → 1/256Mi | KEDA (I08), min 1, max 6 | `LOCK_TTL_MS: "30000"`, `DRIVER_STALE_S: "30"` | — |
| `relay` | Deployment | 2 | —/9090 | none | admin | 50m/64Mi → 500m/128Mi | fixed | `RELAY_BATCH: "200"`, `RELAY_POLL_MS: "100"` | — |
| `gateway` | **StatefulSet** (C20) | 2 (`gateway-0`, `gateway-1`) | 8080/9090 | `gateway:8080`→http **and** `gateway-headless` | admin | 100m/128Mi → 1/256Mi | fixed | `GATEWAY_PUSH_MS: "1000"`, `GATEWAY_ALLOWED_ORIGINS: "*"` (dev, with `DEV_MODE`), `GATEWAY_STALE_S: "30"` | — |
| `simulator` | StatefulSet (`simReplicasEnv: true`) | 1 | 8080/9090 | `simulator:8080`→http **and** `simulator-headless` | admin | 200m/128Mi → 1/512Mi | fixed (change with simulation paused) | `SIM_DRIVERS: "500"`, `SIM_PASSENGERS: "200"`, `SIM_TICK_MS: "2000"`, `SIM_SPEED_KMH: "40"`, `SIM_SPEED_MODE: fixed`, `OSRM_URL: http://osrm.rm.svc:5000`, `INGEST_URL: http://ingest.rm.svc:8080`, `RIDEAPI_URL: http://rideapi.rm.svc:8080` (`SIM_REPLICAS` comes from the template) | — |
| `panel` | Deployment | 1 | 3000/— | `panel:3000`→http | http `GET /` (or `tcp`) | 100m/256Mi → 1/512Mi | fixed | `RIDEAPI_URL: http://rideapi.rm.svc:8080`, `GATEWAY_WS_URL: ws://localhost:18083/ws`, `SIMULATOR_URL: http://simulator.rm.svc:8080`, `WORKER_ADMIN_URL: http://worker.rm.svc:9090`, `PORT: "3000"`, `NODE_ENV: production` | — |

Notes:

- `POD_NAME` goes to **all** pods, including the panel (default `podNameEnv: true`, no values setting disables it; C20): the simulator uses it for the ordinal, the gateway for the group `gateway-<POD_NAME>` (`kafka.md`), and all of them for logs.
- The gateway is a StatefulSet so that `gateway-0`/`gateway-1` reuse the consumer group on restart (C20); a Deployment would generate a new group for each pod.
- The HPA for `ingest`/`rideapi` requires `metrics-server`, installed by I08 (C26).
- The panel **does not** receive `_common.yaml` (it is not Go); `podMonitor.enabled: false`, `ports.admin: null`, `securityContext.readOnlyRootFilesystem: false`.
- `processor` and `worker` with `manageReplicas: false` and `hpa.enabled: false`: the `ScaledObject` is what controls them (I08). Without the `replicas` field in the manifest, Tilt does not "fight" with KEDA.
- `ingest` and `rideapi` with `manageReplicas: false` and `hpa.enabled: true`.

### 3. `deploy/helm/Tiltfile`

```python
load('../kind/lib/Tiltfile', 'deps')

k8s_yaml('secrets/rm-dev.yaml')
k8s_resource(new_name='rm-secrets', objects=['rm-dev:secret'], resource_deps=deps('namespaces'), labels=['services'])

INFRA = {
    'ingest':    deps('redpanda-topics'),
    'processor': deps('redpanda-topics', 'valkey', 'migrate', 'temporal'),
    'rideapi':   deps('temporal', 'valkey', 'migrate'),
    'worker':    deps('temporal', 'valkey', 'migrate'),
    'relay':     deps('migrate', 'redpanda-topics'),
    'gateway':   deps('redpanda-topics'),
    'simulator': deps('valkey', 'redpanda-topics', 'osrm'),
}
EXTRA_DEPS = {'simulator': ['ingest'], 'panel': ['rideapi', 'gateway']}   # only if these resources exist
PORT_FORWARDS = {
    'ingest':    ['18081:8080'],
    'rideapi':   ['18082:8080'],
    'gateway':   ['18083:8080'],
    'simulator': ['18084:8080'],
    'worker':    ['18085:9090'],
    'panel':     ['3000:3000'],
}
present = []

for svc in ['ingest', 'processor', 'rideapi', 'worker', 'relay', 'gateway', 'simulator']:
    if not os.path.exists(os.path.join(config.main_dir, 'cmd', svc, 'main.go')):
        continue
    present.append(svc)
    docker_build('ridematching/' + svc, config.main_dir,
                 dockerfile=os.path.join(config.main_dir, 'Dockerfile'),
                 build_args={'SERVICE': svc},
                 only=['go.mod', 'go.sum', 'cmd/' + svc, 'internal'])
    k8s_yaml(helm('service', name=svc, namespace='rm',
                  values=['values/_common.yaml', 'values/%s.yaml' % svc]))
    k8s_resource(svc, port_forwards=PORT_FORWARDS.get(svc, []),
                 resource_deps=['rm-secrets'] + INFRA[svc] + [d for d in EXTRA_DEPS.get(svc, []) if d in present],
                 labels=['services'])

if os.path.exists(os.path.join(config.main_dir, 'web', 'panel', 'Dockerfile')):
    docker_build('ridematching/panel', os.path.join(config.main_dir, 'web', 'panel'))
    k8s_yaml(helm('service', name='panel', namespace='rm', values=['values/panel.yaml']))
    k8s_resource('panel', port_forwards=PORT_FORWARDS['panel'],
                 resource_deps=[d for d in EXTRA_DEPS['panel'] if d in present], labels=['services'])
```

Notes:

- The loop order matters for `EXTRA_DEPS` (`ingest` before `simulator`).
- Tilt's `helm()` is `helm template`: no hooks, which is what is desired here.
- If the `PodMonitor` CRD does not exist (I07 not ready yet), the apply fails. Pass `--set podMonitor.enabled=false` when `deps('kps')` is empty (use `set=` in `helm()`), and add `deps('kps')` to `resource_deps` when it exists.
- For quick iteration, can `live_update` be used? **No**: distroless image without a shell; a full rebuild is acceptable (Docker cache covers `go mod download`).

## Metrics and logs

The chart does not emit metrics; it ensures scraping: `PodMonitor` per Go service on the `admin` port `/metrics` every 15 s. Pod labels `service: <name>` allow `sum by (service)` in dashboards (Q03).

## Acceptance criteria

- [x] `helm lint deploy/helm/service -f deploy/helm/values/_common.yaml -f deploy/helm/values/<svc>.yaml` passes for the 7 Go services; `helm lint ... -f values/panel.yaml` passes.
- [x] `helm template` of each service (the 7 Go **and** the panel) generates `POD_NAME` via `fieldRef: metadata.name`; the Go ones also get `SIM_EPOCH_MS`, env with all the variables from the table, `SERVICE_NAME`, `HTTP_ADDR`/`ADMIN_ADDR` consistent with the ports; correct probes; `processor`/`worker`/`ingest`/`rideapi` **without** a `replicas` field.
- [x] `helm template simulator` generates `StatefulSet` with `serviceName: simulator-headless`, Services `simulator` (ClusterIP) and `simulator-headless` (`clusterIP: None`), and `SIM_REPLICAS` = `replicas`; with `--set replicas=3`, `SIM_REPLICAS: "3"`.
- [x] `helm template gateway` generates `StatefulSet` `gateway` with 2 replicas, `serviceName: gateway-headless`, Services `gateway` (ClusterIP 8080) and `gateway-headless`, env `GATEWAY_ALLOWED_ORIGINS` and `GATEWAY_STALE_S`, and **without** `SIM_REPLICAS`.
- [x] `helm template rideapi` contains `secretKeyRef` for `rm-dev/DEV_JWT_SECRET` and `HorizontalPodAutoscaler` min 1 max 4; `helm template ingest` likewise (HPA min 1 max 4).
- [x] `hpa.enabled=true` with `manageReplicas=true` fails in the template with a clear message.
- [x] Script `deploy/helm/test.sh` (or documented target) that runs `helm lint` + `helm template` for all and validates with `kubeconform -strict -ignore-missing-schemas` (PodMonitor/HPA). Exits ≠ 0 on error.
- [ ] With a minimal `cmd/<svc>/main.go` that uses `httpx.NewAdmin` (e.g., created locally, without committing), `tilt up` builds `ridematching/<svc>:dev`, the pod becomes `Ready`, and the port-forward from the table responds at `/healthz` (via `kubectl port-forward` on 9090) — document the test in the notes.
- [x] Without any `cmd/*/main.go` or `web/panel/Dockerfile`, the `Tiltfile` loads without error (it only creates `rm-secrets`).

## How to test

```bash
for s in ingest processor rideapi worker relay gateway simulator; do
  helm lint deploy/helm/service -f deploy/helm/values/_common.yaml -f deploy/helm/values/$s.yaml || exit 1
  helm template $s deploy/helm/service -n rm -f deploy/helm/values/_common.yaml -f deploy/helm/values/$s.yaml \
    | kubeconform -strict -ignore-missing-schemas -summary
done
helm template panel deploy/helm/service -n rm -f deploy/helm/values/panel.yaml | kubeconform -strict -ignore-missing-schemas
helm template simulator deploy/helm/service -f deploy/helm/values/_common.yaml -f deploy/helm/values/simulator.yaml --set replicas=3 | grep -A1 SIM_REPLICAS
make up   # and check the "services" label in Tilt
```

## Pitfalls

- **List merging in Helm**: lists are replaced, not merged. That is why `env` is a map; do not convert it to a list of `{name,value}` in the values.
- **Numbers in env**: values must be strings in the manifest (`"5000"`); use `quote` in the template.
- **`replicas` + KEDA/HPA**: if the manifest has `replicas`, each `tilt up` resets the scaling. Omitting the field is mandatory for `processor`, `worker`, `ingest`, and `rideapi`.
- **`SIM_REPLICAS` in the gateway**: the template only generates the variable with `simReplicasEnv`; do not couple the generation to `kind: StatefulSet`.
- **`SIM_REPLICAS` diverging** from `replicas` silently breaks `driver_id % N` sharding; never put it in `values/simulator.yaml` by hand.
- **Panel and `GATEWAY_WS_URL`**: the value is the **public** URL (`ws://localhost:18083/ws`), used by the browser via port-forward; do not replace it with the internal one.
- **`docker_build` with `only`**: forgetting `internal` breaks the build; including `web/` makes the context huge.
- **`readOnlyRootFilesystem`** can break libraries that write to `/tmp`; if any service needs it, add `emptyDir` at `/tmp` in the template (for all).

## Implementer notes

Delivered: chart `deploy/helm/service` (`Chart.yaml`, `values.yaml`, `_helpers.tpl`, `workload.yaml`, `service.yaml`, `headless.yaml`, `hpa.yaml`, `podmonitor.yaml`), values for every service in `deploy/helm/values/` (plus `_common.yaml`), the dev Secret `deploy/helm/secrets/rm-dev.yaml`, the services section in `deploy/helm/Tiltfile` and `deploy/helm/test.sh`.

Decisions:

- `env` stays a map so Helm deep-merges `_common.yaml` with each service file; the template ranges over it (sorted keys) and quotes every value.
- `SIM_REPLICAS` is generated from `.Values.replicas` whenever `simReplicasEnv: true`, independent of `kind`: the gateway is a StatefulSet and does not get it. It is never written by hand in values.
- `replicas` is omitted when `manageReplicas: false`. `processor`/`worker` are left to KEDA (I08) and `ingest`/`rideapi` to their HPA; `hpa.enabled` together with `manageReplicas: true` fails with an explicit message.
- A StatefulSet requires `headless.enabled` (fails otherwise) and gets `serviceName: <name>-headless` plus `podManagementPolicy: Parallel`.
- Container `securityContext`: `runAsNonRoot`, `readOnlyRootFilesystem` (configurable; false for the panel) and `allowPrivilegeEscalation: false`. Because the root filesystem is read-only (distroless has no writable `/tmp`), every pod mounts an `emptyDir` at `/tmp`.
- The chart injects `SERVICE_NAME`, `HTTP_ADDR`/`ADMIN_ADDR` from the ports, `POD_NAME` (Downward API) and the `checksum/env` annotation; `secretEnv` becomes `secretKeyRef`.
- The Tiltfile uses Tilt's built-in `helm()`. When the kube-prometheus-stack resource (`deps('kps')`) is absent it passes `podMonitor.enabled=false` and does not depend on it; every inter-resource dependency goes through `deps()`.
- No contract changes and no shared-file edits were needed: the root `Tiltfile` (I01) already includes `deploy/helm/Tiltfile`.

Verification (local, Windows; Helm 4.3.3, kubeconform 0.8.0, Tilt 0.38.0):

- `deploy/helm/test.sh` passes: `helm lint` + `helm template` + `kubeconform -strict -ignore-missing-schemas` for the 7 Go services and the panel. The PodMonitor is the only skipped CRD (no schema available).
- `helm template simulator ... --set replicas=3` renders `SIM_REPLICAS: "3"`; the gateway is a 2-replica StatefulSet with `gateway` and `gateway-headless` Services and no `SIM_REPLICAS`; `rideapi` has the `rm-dev/DEV_JWT_SECRET` `secretKeyRef` and an HPA 1..4; `ingest` has an HPA 1..4; `processor`, `worker`, `ingest` and `rideapi` have no `replicas` field.
- `hpa.enabled=true` with `manageReplicas=true` fails with `hpa.enabled requires manageReplicas: false ...`.
- `tilt alpha tiltfile-result -f Tiltfile` loads the Tiltfile without a cluster, with and without a temporary `cmd/ingest/main.go` (built with `go build`, using `httpx.NewAdmin`, then removed). Without `cmd/*/main.go` it creates `namespaces`, `rm-secrets` and `panel` (its Dockerfile exists); with the panel Dockerfile removed too, only `namespaces` and `rm-secrets`.

Open items:

- The cluster check (`tilt up`, pod `Ready`, `kubectl port-forward` to `/healthz`) was **not** run here: this environment has no kind cluster or Docker daemon. It should be run by the reviewer with `make up` on a machine with kind + Tilt. That is why the corresponding acceptance box is left unchecked.
