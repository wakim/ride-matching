# Local environment (kind + Helm)

Everything runs on a local [kind](https://kind.sigs.k8s.io/) cluster with plain
Helm releases and manifests. There is no Tilt: `make up` is a single batch command that
installs the whole stack, waits for readiness and exits.

- Cluster: `rm` (context `kind-rm`), node `kindest/node:v1.37.0`, no local registry.
  The node publishes 8000 (Traefik ingress HTTP; 80 is privileged and rootless
  podman cannot bind it) and 15432 -> 30432 (Postgres NodePort) through
  `extraPortMappings`; images are loaded with `kind load`.
- Namespaces: `rm` (services, panel, OSRM), `rm-infra` (Redpanda, Valkey, Postgres,
  Temporal, KEDA), `rm-obs` (Prometheus, Grafana, Alertmanager, Tempo, OTel
  Collector, Loki, Pyroscope, Alloy), `local-path-storage` (Local Path Provisioner).
- Recommended: at least 6 CPUs and 12 GB of RAM for the container runtime. The OSRM
  graph build alone peaks at several GB.

## Prerequisites

`make`, `kind`, `kubectl`, `helm` and a container runtime (`podman` or `docker`;
on Windows, Podman runs inside its machine and kind uses the experimental podman
provider). On Windows, run `make` from Git Bash: the Makefile uses `SHELL := bash`.

## Commands

| Command | What it does |
|---|---|
| `make cluster` | Creates the kind cluster if it is missing and selects the `kind-rm` context. |
| `make up` | Full flow (see below): images, namespaces, secret, Helm repos, every release, manifests, readiness. |
| `make up OSRM=0` | Same without OSRM (the old `tilt up -- --no-osrm`). `NO_OSRM=1` and `RM_NO_OSRM=1` still work. |
| `make up-ci` | Alias of `make up`: batch mode is the only mode now. |
| `make deploy` | Rebuilds (only when something changed) and reloads the images and rolls out the service releases on the running cluster (infra/observability untouched). `SVC=<service>` limits it to one service, `IMAGES=0` reuses the loaded images. |
| `make images` | Builds the Go service and panel images and loads them into kind. |
| `make osrm-image` | Builds (and loads, if the cluster is up) the OSRM graph image; `OSRM_DATA=1` forces a rebuild. |
| `make hosts` | Prints the hosts-file line for the Ingress hostnames (`*.rm.local`). |
| `make forwards` | Starts the fallback port-forwards; each tunnel restarts automatically after a rollout replaces its pod (Ctrl+C stops them). Not needed for the Ingress/NodePort access. |
| `make osrm-smoke` | Runs `deploy/osrm/smoke.sh` (needs the 5000 port-forward). |
| `make down` | Uninstalls the releases, deletes the manifests and the kind cluster. |
| `make cluster-delete` | Deletes only the kind cluster. |

Useful variables: `KIND_CLUSTER` (default `rm`), `CONTAINER` (default `docker` if
present, else `podman`), `IMAGE_TAG` (default `dev`), `OSRM` (default `1`),
`HELM_TIMEOUT` (default `10m`), `SERVICE_WAIT_TIMEOUT` (default `5m`),
`TEMPORAL_TIMEOUT` (default `15m`), `OSRM_DATA` (default `auto`: rebuild the OSRM
graph image only when it is missing; `1` forces it), `PANEL` (default `1`; `PANEL=0` skips the panel
image and release), `IMAGES` (default `auto`: rebuild only when the git state,
cluster, tag, panel or SVC changed since the last build; `IMAGES=0` always
reuses the loaded images, `IMAGES=1` always rebuilds) and `SVC` (only that
service in `make deploy`/`make images`).

## What `make up` does

`deploy/kind/dev.sh` is the entry point. It applies the items in dependency order
(the old `deps()` semantics from `deploy/kind/lib/Tiltfile`):

```
namespaces + rm-dev secret
  local-path-provisioner (OCI 0.0.39) -> default StorageClass local-path
  traefik (Helm 43.2.0: ingress hostPort 80/443)
  redpanda (Helm 5.9.15) -> redpanda-topics Job
  cloudnative-pg (0.30.0) -> postgres (CNPG Cluster, PostgreSQL 19) -> migrate Job (Helm hook)
  valkey (plain manifest)
  temporal (Helm 1.9.0)
  metrics-server (3.13.1), keda (2.18.3) -> ScaledObjects
  kube-prometheus-stack (96.2.1) -> tempo (3.2.2) -> otel-collector (0.184.3)
    -> loki (22.0.1) -> pyroscope (2.5.1) -> alloy (1.16.1)
  obs extras: monitors/*.yaml, dashboards/*.json as ConfigMaps, rules/*.yaml
  osrm image -> osrm Deployment             (skipped with OSRM=0)
  services: ingest, gateway, relay, rideapi, worker, processor, simulator, panel
  ingress objects (*.rm.local, deploy/kind/ingress.yaml)
```

The `local-path` StorageClass is the cluster default and backs the Prometheus
(2Gi), Tempo (1Gi), Loki (2Gi) and Pyroscope (2Gi) PVCs; data survives pod restarts
but lives on the kind node, so it is lost with the cluster. Prometheus, Tempo and
Loki keep 7d retention; Pyroscope keeps 72h.

Only the services whose `cmd/<service>/main.go` exists are installed, plus the panel
when `web/panel/Dockerfile` exists. A service is installed with `helm --wait` only when
its dependencies are actually deployed; otherwise it is installed without waiting and
a warning is printed (like a yellow resource in Tilt).

Chart versions and values are the ones that were pinned in the Tiltfiles:

| Release | Chart | Version | Values |
|---|---|---|---|
| redpanda | redpanda/redpanda | 5.9.15 | deploy/infra/redpanda/values.yaml |
| cnpg | cnpg/cloudnative-pg | 0.30.0 | - |
| postgres | CloudNativePG Cluster | 19.0 | deploy/infra/postgres/postgres.yaml |
| migrate | deploy/infra/postgres/migrate | local | image ridematching/migrate:dev |
| temporal | temporal/temporal | 1.9.0 | deploy/infra/temporal/values.yaml |
| local-path-provisioner | oci://ghcr.io/rancher/local-path-provisioner/charts/local-path-provisioner | 0.0.39 | chart defaults + `storageClass.defaultClass=true` |
| traefik | traefik/traefik | 43.2.0 | deploy/infra/traefik/values.yaml |
| metrics-server | metrics-server/metrics-server | 3.13.1 | deploy/infra/keda/metrics-server-values.yaml |
| keda | kedacore/keda | 2.18.3 | deploy/infra/keda/values.yaml |
| kps | prometheus-community/kube-prometheus-stack | 96.2.1 | deploy/observability/kps-values.yaml |
| tempo | grafana-community/tempo | 3.2.2 | deploy/observability/tempo-values.yaml |
| otel-collector | open-telemetry/opentelemetry-collector | 0.184.3 | deploy/observability/otel-collector-values.yaml |
| loki | grafana-community/loki | 22.0.1 | deploy/observability/loki-values.yaml |
| pyroscope | grafana/pyroscope | 2.5.1 | deploy/observability/pyroscope-values.yaml |
| alloy | grafana/alloy | 1.16.1 | deploy/observability/alloy-values.yaml |
| <service>, panel | deploy/helm/service | local | deploy/helm/values/<service>.yaml |

## Local access

Host access uses fixed ports published by the kind node (`extraPortMappings`
in `deploy/kind/kind-config.yaml`). The mappings are fixed when the cluster is
created: after changing them, run `make down && make up`.

| Access | Host | In the cluster | Namespace |
|---|---|---|---|
| Ingress HTTP | `http://<host>.rm.local:8000` | Traefik on node port 80 (host 8000) | - |
| Ingress HTTPS | not published | Traefik listens on node 443; no TLS configured and no host mapping | - |
| Postgres | `localhost:15432` | NodePort 30432 -> `postgres:5432` | rm-infra |

The Ingress hostnames (`deploy/kind/ingress.yaml`) are:

| Host | Service |
|---|---|
| panel.rm.local | panel:3000 |
| ingest.rm.local | ingest:8080 |
| rideapi.rm.local | rideapi:8080 |
| gateway.rm.local | gateway:8080 (`/ws`) |
| simulator.rm.local | simulator:8080 |
| worker.rm.local | worker:9090 |
| osrm.rm.local | osrm:5000 |
| grafana.rm.local (admin/admin) | kps-grafana:80 |
| temporal.rm.local | temporal-web:8080 |
| redpanda.rm.local | redpanda-console:8080 |

Add them to the hosts file once with `make hosts` (administrator/sudo). The
panel is served at `http://panel.rm.local:8000`. Its `GATEWAY_WS_URL` is
`ws://localhost:18083/ws` by default (the gateway port-forward from
`make forwards`), so the panel also works at `http://localhost:3000` without
hosts entries; with the Ingress set it to `ws://gateway.rm.local:8000/ws`.

`make forwards` remains as a fallback (the E2E defaults still use the local
ports). A Service that does not exist or has no ready endpoints is skipped:

| Service | Local | Remote | Namespace |
|---|---|---|---|
| redpanda-console | 8080 | 8080 | rm-infra |
| temporal-web | 8233 | 8080 | rm-infra |
| kps-grafana (admin/admin) | 3001 | 80 | rm-obs |
| kps-alertmanager | 9093 | 9093 | rm-obs |
| pyroscope (UI) | 4040 | 4040 | rm-obs |
| osrm | 5000 | 5000 | rm |
| ingest | 18081 | 8080 | rm |
| rideapi | 18082 | 8080 | rm |
| gateway | 18083 | 8080 | rm |
| simulator | 18084 | 8080 | rm |
| worker | 18085 | 9090 | rm |
| panel | 3000 | 3000 | rm |

Alertmanager has no Ingress and no external notification path (all alerts route
to a null receiver). With `make forwards` its UI is at `http://localhost:9093`;
without it, run `kubectl -n rm-obs port-forward svc/kps-alertmanager 9093:9093`.

Grafana is at `http://grafana.rm.local:8000` (or `http://localhost:3001` with
`make forwards`; admin/admin) and has Prometheus, Tempo, Loki and Pyroscope
datasources. Pyroscope's own UI is at `http://localhost:4040` with `make forwards`
(`kubectl -n rm-obs port-forward svc/pyroscope 4040:4040` otherwise). Alloy
scrapes Go pprof profiles from the service pods' admin port 9090: profiles only
exist for services running with `DEV_MODE=true` (currently only `rideapi`);
enabling it for another service also enables its dev token/fault routes and
requires `DEV_JWT_SECRET` from the `rm-dev` secret. Alloy also derives the
Prometheus counters `rm_log_lines_total` and `rm_log_errors_total` from the
tailed logs and remote-writes them to Prometheus.

Postgres has no port-forward anymore: the NodePort already listens on 15432.

The Kafka broker has no host access: it advertises its internal address. To
browse topics and messages in the browser use Redpanda Console at
`http://redpanda.rm.local:8000` (or the 8080 port-forward); in the terminal use
`kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk ...`.

## Temporal

Temporal server and UI are installed by `infra()` in `deploy/kind/dev.sh`
(`temporal/temporal` 1.9.0, values in `deploy/infra/temporal/values.yaml`, timeout
`TEMPORAL_TIMEOUT`, default `15m`). It persists to the Postgres from I03
(`temporal` and `temporal_visibility` databases) and creates the `default`
namespace. The services that depend on it (`rideapi`, `worker`, `processor`) are
only installed with `--wait` once `temporal-frontend` exists. The UI is at
`http://temporal.rm.local:8000` (Ingress) or `http://localhost:8233` (`make forwards`).

## Adding a component

1. Put the Helm values and manifests under `deploy/<area>/<component>/`.
2. Add the release to the right function in `deploy/kind/dev.sh` (`infra()`,
   `observability()`, `osrm_deploy()` or `services()`), with its pinned version.
3. Add it to the dependency diagram and the versions table in this README, and to
   `service_deps()` if a service depends on it.
4. If it needs a hostname, add an Ingress to `deploy/kind/ingress.yaml` (`make hosts`
   derives the hosts line from it).
5. If it is skippable, add a variable and a guard like `OSRM`.

## Notes and troubleshooting

- The OSRM graph is baked into the `ridematching/osrm-data` image: the first build
  downloads the Rio extract (~37 MiB, kept in a build cache mount) and processes it.
  The image stays in the container runtime cache, so recreating the cluster only
  costs a `kind load`. To refresh it: `make osrm-image OSRM_DATA=1` (see
  `deploy/osrm/README.md`).
- The `redpanda-topics` Job is idempotent. To re-run it:
  `kubectl -n rm-infra delete job redpanda-topics --ignore-not-found` and
  `kubectl apply -f deploy/infra/redpanda/topics-job.yaml`.
- `make up` is safe to re-run: Helm upgrades the releases and the Jobs are re-applied.
  On an existing cluster it also rolls the services so they run the freshly built
  images. For day-to-day code changes, `make deploy` (optionally `SVC=<service>`) is
  faster: it skips the infra, observability and OSRM steps. In both cases the
  image build is skipped when nothing changed since the last build (the stamp
  lives in `.git/rm-dev-images.stamp`); use `IMAGES=1` to force it.
- If a release is stuck, inspect it with `helm -n <ns> status <release>` and
  `kubectl -n <ns> describe pod <pod>`.
- kind on Windows uses the Podman machine. Make sure it is running
  (`podman machine start`) and has enough memory.
- The Ingress hostnames need the hosts entries from `make hosts`; without them,
  only `curl -H 'Host: panel.rm.local' http://localhost:8000` works. Host port
  8000 must be free when the cluster is created.
- The node port mappings are fixed at cluster creation: after editing
  `deploy/kind/kind-config.yaml`, run `make down && make up`.
- The generic service chart sets `runAsNonRoot: true`, but the distroless Go
  image declares `USER nonroot:nonroot` (a name, not a UID). kubelet rejects it
  with `CreateContainerConfigError`, so the Go services do not become ready
  until either the image uses a numeric `USER` or the chart sets `runAsUser`.
