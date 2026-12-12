---
id: I05
title: Temporal (server + UI) on Postgres
track: infra
status: review
assignee: "subagent-I05"
depends_on: [I03]
contracts: [temporal.md, database.md, config.md]
---

## Context

Each ride is a `RideWorkflow` in Temporal (ADR-03). The worker (B07) polls the `ride` task queue in the `default` namespace; the Ride API (B08) starts workflows and sends Updates; the Processor (B02/B03) sends `arrived`/`complete` Updates. KEDA (I08) scales the worker based on the backlog of that task queue. Temporal uses the same Postgres server as the application, with its own `temporal` and `temporal_visibility` databases, created by I03 (`database.md`).

## Objective

Temporal server and UI in `rm-infra`, frontend at `temporal-frontend.rm-infra.svc:7233`, persistence and visibility in the I03 Postgres, existing `default` namespace, UI accessible at `localhost:8233` via Tilt.

## Scope

**In scope**

- Values from the official `temporalio/temporal` chart pointing to `postgres.rm-infra.svc`.
- Schema setup/upgrade by the chart itself.
- Guarantee that the `default` namespace exists.
- `deploy/infra/temporal/Tiltfile` (`temporal` resource, UI port-forward).

**Out of scope**

- Elasticsearch, Cassandra, MySQL, Prometheus/Grafana bundled with the chart (disabled).
- Workflow and worker (B04–B07). Metrics scraping (I07 uses the labels from here).

## Files

Can create/modify:

- `deploy/infra/temporal/**` (`values.yaml`, `Tiltfile`, `namespace-job.yaml` if necessary, optional `README.md`)

## Specification

### 1. Chart

- Repository `https://go.temporal.io/helm-charts` (local name `temporal`), chart `temporal/temporal`. Pin the latest stable version and record it in a comment; the server must be ≥ 1.25 (the KEDA scaler for Temporal uses task queue backlog statistics).
- Release `temporal`, namespace `rm-infra` → Services `temporal-frontend` (7233), `temporal-web` (8080), `temporal-history`, `temporal-matching`, `temporal-worker`, `temporal-admintools`.

### 2. `deploy/infra/temporal/values.yaml` (skeleton; adjust the keys to the pinned version's `values.yaml`)

```yaml
server:
  replicaCount: 1
  resources:
    requests: { cpu: 100m, memory: 256Mi }
    limits:   { cpu: "1",  memory: 1Gi }
  metrics:
    annotations: { enabled: false }
    serviceMonitor: { enabled: false }   # I07 creates PodMonitor
  config:
    numHistoryShards: 64                 # immutable after creation; do not change
    persistence:
      defaultStore: default
      visibilityStore: visibility
      default:
        driver: sql
        sql:
          driver: postgres12
          host: postgres.rm-infra.svc
          port: 5432
          database: temporal
          user: rm
          password: rm
          maxConns: 20
          maxIdleConns: 20
          maxConnLifetime: "1h"
      visibility:
        driver: sql
        sql:
          driver: postgres12
          host: postgres.rm-infra.svc
          port: 5432
          database: temporal_visibility
          user: rm
          password: rm
          maxConns: 10
          maxIdleConns: 10
          maxConnLifetime: "1h"
    namespaces:
      create: true
      namespace:
        - name: default
          retention: 3d
  frontend: { replicaCount: 1 }
  history:  { replicaCount: 1 }
  matching: { replicaCount: 1 }
  worker:   { replicaCount: 1 }

schema:
  createDatabase: { enabled: false }   # databases created by I03
  setup:  { enabled: true }
  update: { enabled: true }

admintools: { enabled: true }
web:
  enabled: true
  replicaCount: 1
  service: { port: 8080 }

cassandra:     { enabled: false }
mysql:         { enabled: false }
postgresql:    { enabled: false }
elasticsearch: { enabled: false }
prometheus:    { enabled: false }
grafana:       { enabled: false }
```

Recent chart versions may use a different structure (e.g. `server.config.persistence.datastores.<nome>.sql`). Follow the pinned version's `values.yaml`; the required **result** is: default and visibility stores in Postgres (`postgres12`), `temporal` and `temporal_visibility` databases, `rm` user, schema applied by the chart, `default` namespace.

### 3. Namespace `default`

If the chart version does not create namespaces (`server.config.namespaces.create` absent), create `namespace-job.yaml`: `Job temporal-namespace` in `rm-infra`, image `temporalio/admin-tools` (same tag as the server), idempotent script:

```bash
until temporal operator cluster health --address temporal-frontend.rm-infra.svc:7233 | grep -q SERVING; do sleep 2; done
temporal operator namespace describe --namespace default --address temporal-frontend.rm-infra.svc:7233 \
  || temporal operator namespace create --namespace default --retention 72h --address temporal-frontend.rm-infra.svc:7233
```

### 4. `deploy/infra/temporal/Tiltfile`

```python
load('ext://helm_resource', 'helm_resource', 'helm_repo')
load('../../kind/lib/Tiltfile', 'deps')

helm_repo('temporal', 'https://go.temporal.io/helm-charts', resource_name='repo-temporal', labels=['infra'])
helm_resource('temporal', 'temporal/temporal', namespace='rm-infra',
              flags=['--version', '<version>', '-f', 'values.yaml', '--wait', '--timeout', '15m'],
              resource_deps=['repo-temporal'] + deps('postgres', 'migrate'),
              port_forwards=['8233:8080'],   # UI; see note below
              labels=['infra'])
# If using the namespace Job:
# k8s_yaml('namespace-job.yaml'); k8s_resource('temporal-namespace', resource_deps=['temporal'], labels=['infra'])
```

`helm_resource` port-forwards to the **first pod** it watches; if that is not `temporal-web`, use extra `pod_readiness`/`k8s_resource` or a `local_resource` with `kubectl -n rm-infra port-forward svc/temporal-web 8233:8080` (`serve_cmd`). The requirement is: `http://localhost:8233` opens the UI.

If you create an extra resource (`temporal-namespace`), add it to the table in `deploy/kind/lib/Tiltfile`? **No**: that file belongs to I01. Instead, ensure that `temporal` only turns green when the namespace exists (e.g. Job as a `post-install,post-upgrade` hook in an `extraObjects` values file, or making the `helm_resource` depend on the Job). The services depend only on `temporal`.

## Metrics and logs

- Server metrics at `:9090/metrics` on pods with label `app.kubernetes.io/name: temporal` (chart default); I07 creates the `PodMonitor`. Useful metrics: `persistence_latency`, `schedule_to_start_latency`, `task_queue_backlog` (names vary by version).
- The UI and frontend log in JSON to stdout (server default).

## Acceptance criteria

- [ ] `tilt up` leaves `temporal` green after `postgres`/`migrate`.
- [x] `kubectl -n rm-infra get svc temporal-frontend temporal-web` exist with ports 7233 and 8080. (Verified in the `helm template` output: `temporal-frontend` 7233/7243 and `temporal-web` 8080; the on-cluster check is pending, see Implementer notes.)
- [ ] `kubectl -n rm-infra exec deploy/temporal-admintools -- temporal operator namespace describe --namespace default --address temporal-frontend.rm-infra.svc:7233` shows the namespace.
- [ ] `kubectl -n rm-infra exec deploy/temporal-admintools -- temporal operator cluster health --address temporal-frontend.rm-infra.svc:7233` → `SERVING`.
- [ ] `psql -d temporal -c '\dt'` shows Temporal tables (e.g. `executions`, `namespaces`) and `temporal_visibility` has `executions_visibility`.
- [ ] `http://localhost:8233` opens the UI listing the `default` namespace.
- [ ] Workflow smoke test: `temporal workflow start --task-queue ride --type Smoke --workflow-id smoke-1 --address ...` creates the execution (stays pending without a worker) and it appears in the UI; then `temporal workflow terminate --workflow-id smoke-1`.
- [ ] Restarting the frontend pod (`kubectl -n rm-infra rollout restart deploy/temporal-frontend`) loses neither the namespace nor executions.

## How to test

```bash
make up
kubectl -n rm-infra get pods -l app.kubernetes.io/instance=temporal
A="--address temporal-frontend.rm-infra.svc:7233"
kubectl -n rm-infra exec deploy/temporal-admintools -- temporal operator cluster health $A
kubectl -n rm-infra exec deploy/temporal-admintools -- temporal operator namespace list $A
kubectl -n rm-infra exec deploy/temporal-admintools -- temporal workflow start --task-queue ride --type Smoke --workflow-id smoke-1 $A
open http://localhost:8233
```

## Pitfalls

- **Order**: without the `temporal`/`temporal_visibility` databases (I03) the schema job fails in a loop. Depend on `postgres` and `migrate` via `deps()`.
- **`numHistoryShards`** cannot change after the first setup; changing it requires recreating the databases.
- **`createDatabase`** if enabled would try `CREATE DATABASE` with the `rm` user; leave it disabled, the databases already exist.
- **`postgres12` driver** (not `postgres`) is the one that supports advanced visibility in SQL.
- **The chart's structure changed** between versions; do not copy values from old tutorials without checking the pinned version's `values.yaml` (`helm show values temporal/temporal --version X`).
- **Workflow Updates**: Ride API and Processor use Updates with `WaitForStage: Completed` (`temporal.md`, C16). In server versions where Update still depends on dynamic config, enable `frontend.enableUpdateWorkflowExecution: true` in `server.dynamicConfig`; with ≥ 1.25 it is already enabled.
- **Memory**: four Temporal services + UI + admintools consume ~1,5 GB; keep 1 replica of each.

## Implementer notes

- Chart pinned: `temporal/temporal` **1.9.0** (server 1.32.3, admintools 1.32.3, UI 2.59.0) from https://go.temporal.io/helm-charts, in the Tiltfile flag and in the comments of `values.yaml`/`README.md`. Server >= 1.25 as required by the KEDA Temporal scaler (I08).
- Adapted the values to the pinned chart instead of the task skeleton, as the task itself asks: in 1.x persistence lives under `server.config.persistence.datastores.<store>.sql`, and `schema.setup`/`schema.update`/`schema.createDatabase` plus the `cassandra`/`mysql`/`postgresql`/`elasticsearch`/`prometheus`/`grafana` toggles no longer exist (setting them fails the render). Per store: `createDatabase: false` (databases created by I03) and `manageSchema: true` (the chart's pre-install/pre-upgrade Job runs `temporal-sql-tool setup-schema` + `update-schema` for `temporal` and `temporal_visibility`).
- `connectAddr: postgres.rm-infra.svc:5432` instead of separate `host`/`port`: the server accepts both, but the chart's schema Job derives `SQL_HOST`/`SQL_PORT` from `connectAddr`, so it is the only form that works with the chart Job.
- `numHistoryShards: 64` (immutable after the first setup).
- `default` namespace: created by the chart's own post-install/post-upgrade hook Job (`server.config.namespaces.create: true`, `useHelmHooks: true`, retention `3d`), so no `namespace-job.yaml` was needed. With `--wait`, `temporal` only turns green after the Job completes.
- Workflow Updates (`temporal.md`, C16): server 1.32 already has them enabled, so no `server.dynamicConfig` entry is needed.
- UI: `helm_resource` port forwards attach to a single arbitrary pod of the release (Tilt supports one pod per PortForward and the release has six workloads), so the `temporal` helm resource has no `port_forwards`. A `local_resource` named `temporal-ui` (resource dependency `temporal`) runs `kubectl -n rm-infra port-forward svc/temporal-web 8233:8080`. This is the fallback the task allows; it adds one Tilt resource that is not in the `deploy/kind/lib/Tiltfile` table (not needed by `deps()`).
- Metrics: the chart defines `metrics.annotations.enabled: true` per server service, which wins over the global `server.metrics.annotations.enabled: false`; disabled per service (frontend, history, matching, worker) so I07 can scrape via its PodMonitor. `serviceMonitor.enabled: false`.
- Validation done in this environment (no kind-rm cluster and no Docker):
  - `helm lint <chart 1.9.0> -f values.yaml`: 1 chart linted, 0 failed.
  - `helm template temporal temporal/temporal --version 1.9.0 -n rm-infra -f values.yaml`: renders the 6 Services (frontend 7233, web 8080, history, matching, worker, admintools), 6 Deployments, the schema Job (temporal + temporal_visibility, postgres12) and the namespace Job (default, 3d).
  - `kubeconform -strict`: 19 resources, all valid.
  - `tilt alpha tiltfile-result` on the sub-Tiltfile and on the root Tiltfile: exit 0; `temporal` depends on `repo-temporal,postgres,migrate` and `temporal-ui` depends on `temporal`.
  - NOT run (requires a cluster/Docker): `tilt up`, `kubectl get svc`, admintools cluster health/namespace describe, `psql \dt`, the UI at localhost:8233, the workflow smoke test and the frontend restart. The acceptance criteria that need a live cluster are left unchecked for the reviewer.

