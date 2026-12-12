---
id: I08
title: KEDA and ScaledObjects
track: infra
status: review
assignee: subagent-I08
depends_on: [I01]
contracts: [kafka.md, temporal.md, config.md]
---

## Context

Two services scale by queue, not by CPU (`docs/architecture.md#components`):

- `processor`: by the **lag** of consumer group `processor` on topic `locations` (12 partitions → `maxReplicaCount` 12, rule from `kafka.md`).
- `worker`: by the **backlog** of Temporal's `ride` task queue (namespace `default`).

`ingest` and `rideapi` use CPU-based HPA (created by the I06 chart), which requires **metrics-server**, absent in kind. This task installs KEDA, metrics-server (owner: I08, `CHANGES.md` C26), and the `ScaledObject`s. The scaling numbers are in `config.md#scaling-keda-and-hpa` (C25). The I06 chart already omits `replicas` in `processor` and `worker` to avoid conflicting with KEDA.

## Objective

KEDA running in `rm-infra`, metrics-server in `kube-system`, and `ScaledObject`s `processor` (Kafka) and `worker` (Temporal) in `rm`, verifiable with synthetic load.

## Scope

**In scope**

- `kedacore/keda` chart (≥ 2.17, which ships the `temporal` scaler).
- `metrics-server` chart with `--kubelet-insecure-tls`.
- `deploy/helm/scaling/processor.yaml` and `deploy/helm/scaling/worker.yaml`.
- `deploy/infra/keda/Tiltfile` with resources `metrics-server`, `keda`, `scaling`.

**Out of scope**

- CPU HPA for `ingest`/`rideapi` (template in I06).
- processor/worker code.

## Files

You may create/change:

- `deploy/infra/keda/**` (`values.yaml`, `metrics-server-values.yaml`, `Tiltfile`, `README.md` optional)
- `deploy/helm/scaling/**` (`processor.yaml`, `worker.yaml`)

## Specification

### 1. metrics-server

- Repo `https://kubernetes-sigs.github.io/metrics-server/` (name `metrics-server`), chart `metrics-server/metrics-server`, release `metrics-server`, namespace `kube-system`.
- `metrics-server-values.yaml`:

```yaml
args:
  - --kubelet-insecure-tls
  - --kubelet-preferred-address-types=InternalIP
```

### 2. KEDA

- Repo `https://kedacore.github.io/charts` (name `kedacore`), chart `kedacore/keda`, version pinned ≥ 2.17. Release `keda`, namespace `rm-infra`.
- `values.yaml`:

```yaml
watchNamespace: ""            # all
resources:
  operator:       { requests: { cpu: 50m, memory: 64Mi }, limits: { memory: 256Mi } }
  metricServer:   { requests: { cpu: 50m, memory: 64Mi }, limits: { memory: 256Mi } }
  webhooks:       { requests: { cpu: 20m, memory: 32Mi }, limits: { memory: 128Mi } }
prometheus:
  operator:     { enabled: true }   # keda_* metrics on port 8080
  metricServer: { enabled: true }
```

### 3. `deploy/helm/scaling/processor.yaml`

```yaml
apiVersion: keda.sh/v1alpha1
kind: ScaledObject
metadata:
  name: processor
  namespace: rm
  labels: { app.kubernetes.io/part-of: ride-matching, service: processor }
spec:
  scaleTargetRef:
    name: processor                   # I06 Deployment
  minReplicaCount: 1
  maxReplicaCount: 12                 # = locations partitions (kafka.md)
  pollingInterval: 10
  cooldownPeriod: 60
  advanced:
    horizontalPodAutoscalerConfig:
      behavior:
        scaleDown:
          stabilizationWindowSeconds: 60
          policies: [{ type: Pods, value: 2, periodSeconds: 30 }]
        scaleUp:
          stabilizationWindowSeconds: 0
          policies: [{ type: Pods, value: 4, periodSeconds: 15 }]
  triggers:
    - type: kafka
      metadata:
        bootstrapServers: redpanda.rm-infra.svc:9092
        consumerGroup: processor
        topic: locations
        lagThreshold: "1000"          # target lag per replica
        activationLagThreshold: "0"
        offsetResetPolicy: latest     # same as the consumer (kafka.md: latest the first time)
        allowIdleConsumers: "false"   # never more replicas than partitions
        scaleToZeroOnInvalidOffset: "false"
        limitToPartitionsWithLag: "false"
```

`lagThreshold 1000`, min 1, max 12 come from `config.md` (C25); do not change them without recording it in `CHANGES.md`. Context: 700 entities every 2 s ≈ 350 msg/s at steady state; a lag of 1 000 per replica means ~3 s of delay, which is noticeable in the geofence.

### 4. `deploy/helm/scaling/worker.yaml`

```yaml
apiVersion: keda.sh/v1alpha1
kind: ScaledObject
metadata:
  name: worker
  namespace: rm
  labels: { app.kubernetes.io/part-of: ride-matching, service: worker }
spec:
  scaleTargetRef:
    name: worker
  minReplicaCount: 1
  maxReplicaCount: 6
  pollingInterval: 10
  cooldownPeriod: 120
  triggers:
    - type: temporal
      metadata:
        endpoint: temporal-frontend.rm-infra.svc:7233
        namespace: default
        taskQueue: ride
        queueTypes: workflow,activity
        targetQueueSize: "20"
        activationTargetQueueSize: "0"
```

`targetQueueSize: 20` (backlog target), min 1 and `maxReplicaCount: 6` come from `config.md` (C25).

**Plan B** (if the Temporal/KEDA version does not support the `temporal` scaler): a `prometheus` trigger on a Temporal server backlog metric (e.g.: `sum(approximate_backlog_count{namespace="default",taskqueue="ride"})`, name depending on the version), with `serverAddress: http://kps-prometheus.rm-obs.svc:9090`, `threshold: "20"`. Document which one was used.

### 5. `deploy/infra/keda/Tiltfile`

```python
load('ext://helm_resource', 'helm_resource', 'helm_repo')
load('../../kind/lib/Tiltfile', 'deps')

helm_repo('metrics-server', 'https://kubernetes-sigs.github.io/metrics-server/', resource_name='repo-metrics-server', labels=['scaling'])
helm_repo('kedacore', 'https://kedacore.github.io/charts', resource_name='repo-keda', labels=['scaling'])

helm_resource('metrics-server', 'metrics-server/metrics-server', namespace='kube-system',
              flags=['--version', '<v>', '-f', 'metrics-server-values.yaml', '--wait'],
              resource_deps=['repo-metrics-server'], labels=['scaling'])
helm_resource('keda', 'kedacore/keda', namespace='rm-infra',
              flags=['--version', '<v>', '-f', 'values.yaml', '--wait', '--timeout', '10m'],
              resource_deps=['repo-keda'] + deps('namespaces'), labels=['scaling'])

k8s_yaml(['../../helm/scaling/processor.yaml', '../../helm/scaling/worker.yaml'])
k8s_resource(new_name='scaling', objects=['processor:scaledobject', 'worker:scaledobject'],
             resource_deps=['keda'] + deps('redpanda-topics', 'temporal'), labels=['scaling'])
```

The `ScaledObject`s can exist before the Deployments: KEDA shows `READY False` until the target appears, with no error in Tilt.

## Metrics and logs

- KEDA exposes `keda_scaler_metrics_value`, `keda_scaler_errors_total`, `keda_scaled_object_errors_total` (operator, port 8080). If you want to scrape, add a `PodMonitor` **inside `deploy/infra/keda/`** (applied only if `deps('kps')` is not empty).
- Generated HPAs: `keda-hpa-processor`, `keda-hpa-worker` (`kubectl get hpa -n rm`).

## Acceptance criteria

- [x] `tilt up` leaves `metrics-server`, `keda`, `scaling` green. (Verified with `tilt ci` twice: `SUCCESS. All workloads are healthy.`; no interactive UI in this session.)
- [x] `kubectl top nodes` and `kubectl top pods -A` work (metrics-server).
- [ ] `kubectl get scaledobject -n rm` lists `processor` and `worker`; with the Deployments present, `READY True` and `ACTIVE` consistent. (`processor` READY True; `worker` has the `temporal` trigger recognized but READY False because Temporal/I05 is absent from this worktree.)
- [ ] HPAs `keda-hpa-processor` (max 12) and `keda-hpa-worker` (max 6) exist. (`keda-hpa-processor` exists with min 1/max 12; KEDA only creates `keda-hpa-worker` once the Temporal scaler can connect.)
- [x] **Lag test** (without needing the real processor): with a test `processor` Deployment (`registry.k8s.io/pause:3.10`) or the real one **stopped** (not `kubectl scale`, since KEDA rescales; use pause), create the group and generate lag:
  ```bash
  R="kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk"
  $R topic consume locations -g processor -n 1 --offset end   # creates the group at the end
  # produce 20000 messages
  kubectl -n rm-infra exec redpanda-0 -c redpanda -- bash -c 'for i in $(seq 1 20000); do echo "{\"i\":$i}"; done | rpk topic produce locations -k driver:1'
  kubectl -n rm get hpa keda-hpa-processor -w      # desired goes up (lag 20000 / 1000 → up to 12)
  ```
  Document the observed output in the notes. Delete the test Deployment afterwards.
- [ ] **Worker test**: with a test `worker` Deployment (pause) and 50 workflows started without a real worker (`temporal workflow start --task-queue ride --type RideWorkflow --workflow-id kedatest-$i` in a loop), `keda-hpa-worker` goes above 1; then `temporal workflow terminate --query 'WorkflowId STARTS_WITH "kedatest-"'`.
- [x] Reapplying Tilt does not reset the scaled replicas (confirms that the I06 chart omits `replicas`). (A second `tilt ci` kept `processor` at 12/12; the I06 chart itself is not part of this worktree, but the ScaledObjects do not set `replicas`.)

## How to test

```bash
make up
kubectl top pods -A | head
kubectl get scaledobject,hpa -n rm
kubectl -n rm describe scaledobject processor
kubectl -n rm-infra logs deploy/keda-operator | grep -i -E 'error|processor|worker' | tail
```

## Pitfalls

- **`allowIdleConsumers`**: with `true`, KEDA can go above 12 idle replicas; the contract requires a maximum of 12.
- **Nonexistent group**: before the first commit of the `processor` group, the Kafka scaler reports lag 0 or an error depending on `offsetResetPolicy`; do not confuse it with a failure.
- **`temporal` scaler** requires KEDA ≥ 2.17 and a Temporal server with backlog statistics support (≥ 1.25); otherwise use Plan B.
- **`kubelet-insecure-tls`** is mandatory in kind (self-signed certificates); without it, `kubectl top` fails and the CPU HPA stays `<unknown>`.
- **Two scaling controllers**: never enable `hpa.enabled` in the processor/worker values (I06) together with `ScaledObject`; KEDA creates its own HPA.
- **Paths in the Tiltfile**: `deploy/helm/scaling` is referenced from `deploy/infra/keda/`; use paths relative to the sub-Tiltfile or `config.main_dir`.

## Implementer notes

### Decisions

- Pinned `kedacore/keda` **2.18.3** and `metrics-server/metrics-server` **3.13.1**. KEDA 2.18 is the newest line that officially supports Kubernetes 1.31 (kind node `kindest/node:v1.31.4`); KEDA 2.21 warns `unsupported Kubernetes version "1.31"`. Metrics-server 3.13.1 ships app 0.8.1, which supports 1.31 (0.9.x requires 1.34+). Both versions satisfy the task minimum (KEDA >= 2.17).
- **Plan A** used: the `temporal` trigger. KEDA 2.18 includes it (the operator accepted the trigger and only failed to connect to `temporal-frontend.rm-infra.svc:7233`, which does not exist in this worktree). No Prometheus fallback was needed.
- No `PodMonitor` was added: it is optional in the task and the kube-prometheus-stack CRD (I07) is not part of this worktree. `prometheus.operator.enabled` and `prometheus.metricServer.enabled` are set, so one can be added later.
- Added `deploy/infra/keda/README.md` documenting the three Tilt resources, pinned versions and scaling numbers.

### Verification performed

- `tilt alpha tiltfile-result` parses the Tiltfile: resources `metrics-server`, `keda`, `scaling` (plus the two helm repos), with `keda` depending on `namespaces` and `scaling` on `keda`.
- Created the kind cluster from `deploy/kind/kind-config.yaml` (podman provider), applied the namespaces, installed both charts with the pinned versions and the committed values, then ran `tilt ci` twice: `SUCCESS. All workloads are healthy.`
- `kubectl top nodes` and `kubectl top pods -A` return metrics (metrics-server with `--kubelet-insecure-tls`).
- `kubectl get scaledobject -n rm`: `processor` READY True, `worker` READY False (Temporal absent). The worker event log shows `failed to create Temporal client connection`, i.e. the scaler type is recognized.
- **Lag test**: with a pause `processor` Deployment, created the group at the end with `rpk group seek processor --to end --topics locations --allow-new-topics` (equivalent to the `rpk topic consume ... --offset end` command) and produced 20000 messages with `rpk topic produce locations -k driver:1`. Observed `keda-hpa-processor`: `12k/1k (avg)` with 1 replica, then `2400/1k` with 5, 9 and finally `1k/1k` with **12/12** replicas (the maximum). Afterwards the group offsets were reset to the end and the pause Deployment deleted; the 20000 messages remain in the topic (1 h retention) but are skipped.
- `keda-hpa-processor` exists with min 1 / max 12.

### Not run

- Worker backlog test and `keda-hpa-worker` (max 6): require Temporal (I05), which is not in this worktree.
- Interactive `tilt up` UI: `tilt ci` was used instead.
- This Windows machine has no `py` launcher, needed by Tilt's `helm_resource` helper. A temporary `py.cmd` shim forwarding to `python`, plus local downloads of `helm` and `tilt`, were used only for verification; nothing was added to the repository.

### Open items

- Once I05 (Temporal) and I06 (services) exist, re-check `worker` READY/ACTIVE, the `keda-hpa-worker` HPA (max 6) and the worker backlog test in the task.
