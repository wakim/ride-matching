---
id: I04
title: Valkey
track: infra
status: review
assignee: subagent-I04
depends_on: [I01]
contracts: [valkey.md, config.md]
---

## Context

Valkey 9.2 stores the GEO index of drivers and passengers, `last_seen`, the driver locks, the state of in-progress trips (`trip:*`), the per-trip mode, the simulator config, and the worker's global debug pause (`debug:pause_until_ms`, C05) (`docs/contracts/valkey.md`). **Nothing in it is a source of truth**: losing everything makes the system slower for a few seconds, never incorrect. Therefore: a single instance, no persistence. The chaos test `make chaos-valkey` restarts this pod.

## Objective

Valkey 9.2 at `valkey.rm-infra.svc:6379`, without a password, without persistence, with a Prometheus exporter alongside and Tilt resource `valkey`.

## Scope

**In scope**

- Own manifests (Deployment + Service + ConfigMap) with the official image `valkey/valkey:9.2.2`.
- `redis_exporter` sidecar for metrics.
- `deploy/infra/valkey/Tiltfile`.

**Out of scope**

- Lua scripts (F02/B03) and keys (services).
- `PodMonitor` (I07).
- `make chaos-valkey` target (owner: Q01, `CHANGES.md` C26).

## Files

You may create/modify:

- `deploy/infra/valkey/**` (`valkey.yaml`, `Tiltfile`, optional `README.md`)

## Specification

We use simple manifests, not the Bitnami chart, because: (a) the Bitnami chart names the Service `valkey-primary`, and the contract requires `valkey`; (b) the official image is the same as in the integration tests (`valkey/valkey:9.2.2`).

### 1. `deploy/infra/valkey/valkey.yaml`

```yaml
apiVersion: v1
kind: ConfigMap
metadata: { name: valkey-config, namespace: rm-infra }
data:
  valkey.conf: |
    bind 0.0.0.0
    port 6379
    protected-mode no
    save ""
    appendonly no
    maxmemory 512mb
    maxmemory-policy noeviction
    lua-time-limit 5000
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: valkey
  namespace: rm-infra
  labels: { app.kubernetes.io/name: valkey, app.kubernetes.io/part-of: ride-matching }
spec:
  replicas: 1
  strategy: { type: Recreate }
  selector: { matchLabels: { app.kubernetes.io/name: valkey } }
  template:
    metadata:
      labels: { app.kubernetes.io/name: valkey, app.kubernetes.io/part-of: ride-matching }
    spec:
      containers:
        - name: valkey
          image: valkey/valkey:9.2.2
          args: ["valkey-server", "/etc/valkey/valkey.conf"]
          ports: [{ name: valkey, containerPort: 6379 }]
          readinessProbe:
            exec: { command: ["valkey-cli", "ping"] }
            periodSeconds: 5
          livenessProbe:
            tcpSocket: { port: valkey }
            periodSeconds: 10
          resources:
            requests: { cpu: 100m, memory: 128Mi }
            limits:   { cpu: "1",  memory: 640Mi }
          volumeMounts: [{ name: config, mountPath: /etc/valkey }]
        - name: exporter
          image: oliver006/redis_exporter:v1.99.0
          env: [{ name: REDIS_ADDR, value: "redis://localhost:6379" }]
          ports: [{ name: metrics, containerPort: 9121 }]
          resources:
            requests: { cpu: 10m, memory: 32Mi }
            limits:   { cpu: 100m, memory: 64Mi }
      volumes:
        - name: config
          configMap: { name: valkey-config }
---
apiVersion: v1
kind: Service
metadata:
  name: valkey
  namespace: rm-infra
  labels: { app.kubernetes.io/name: valkey }
spec:
  selector: { app.kubernetes.io/name: valkey }
  ports:
    - { name: valkey, port: 6379, targetPort: valkey }
    - { name: metrics, port: 9121, targetPort: metrics }
```

Decisions:

- `maxmemory-policy noeviction`: silent eviction of `lock:*` or `drivers:all` is worse than an explicit error; with 500 cars actual usage stays at a few MB.
- `strategy: Recreate`: never two Valkeys at the same time (duplicate locks across instances).
- `lua-time-limit`: the project's scripts are O(1); the limit only protects against bugs.

### 2. `deploy/infra/valkey/Tiltfile`

```python
load('../../kind/lib/Tiltfile', 'deps')
k8s_yaml('valkey.yaml')
k8s_resource('valkey', objects=['valkey-config:configmap'],
             resource_deps=deps('namespaces'), labels=['infra'])
```

### 3. Contract for I07 (monitoring)

Pod with label `app.kubernetes.io/name: valkey` and port `metrics` (9121), path `/metrics`. I07 creates the `PodMonitor` from this.

### 4. Restart (chaos)

The reference command for the chaos test is `kubectl -n rm-infra rollout restart deploy/valkey`. Document it in the folder's `README.md`; the `make chaos-valkey` target belongs to Q01 (C26).

## Metrics and logs

The exporter exposes, among others: `redis_up`, `redis_connected_clients`, `redis_memory_used_bytes`, `redis_commands_processed_total`, `redis_keyspace_hits_total`. There are no `rm_*` metrics in this task.

## Acceptance criteria

- [ ] `tilt up` leaves `valkey` green.
- [ ] `kubectl -n rm-infra exec deploy/valkey -c valkey -- valkey-cli ping` → `PONG`.
- [ ] `valkey-cli CONFIG GET save` → empty; `CONFIG GET appendonly` → `no`; `CONFIG GET maxmemory-policy` → `noeviction`.
- [ ] From a pod in `rm`: `kubectl run -n rm vk --rm -it --image=valkey/valkey:9.2.2 -- valkey-cli -h valkey.rm-infra.svc -p 6379 GEOADD drivers:all -43.17 -22.90 1` works.
- [ ] `kubectl -n rm-infra port-forward svc/valkey 9121` and `curl localhost:9121/metrics | grep redis_up` → `redis_up 1`.
- [ ] `kubectl -n rm-infra rollout restart deploy/valkey` → new pod ready in < 30 s and `DBSIZE` = 0 (no persistence).

## How to test

```bash
make up
kubectl -n rm-infra get deploy,svc,pods -l app.kubernetes.io/name=valkey
kubectl -n rm-infra exec deploy/valkey -c valkey -- valkey-cli ping
kubectl -n rm-infra exec deploy/valkey -c valkey -- valkey-cli CONFIG GET maxmemory-policy
kubectl -n rm-infra rollout restart deploy/valkey && kubectl -n rm-infra rollout status deploy/valkey
```

## Pitfalls

- **`protected-mode`** enabled (the default when there is no password and `bind` is broad) refuses external connections; `protected-mode no` is required.
- **Image and arguments**: the official image uses `valkey-server` as the binary; passing only the conf path without the binary fails on some tags.
- **Accidental persistence**: without `save ""`, Valkey performs RDB by default; without a volume, this only wastes CPU, but it confuses the "restart loses everything" test.
- **Readiness with `valkey-cli`**: it exists in the official image; do not switch to the `-alpine` image without checking.

## Implementer notes

Created `deploy/infra/valkey/valkey.yaml` (ConfigMap + Deployment + Service),
`deploy/infra/valkey/Tiltfile` and `deploy/infra/valkey/README.md`, exactly as
specified. No shared files were changed: the root `Tiltfile` already lists
`deploy/infra/valkey/Tiltfile` in `SUBTILTFILES` (I01).

Decisions:

- Manifests with the official `valkey/valkey:9.2.2` image, no Bitnami chart, so the
  Service is named `valkey` as required by the contract.
- No persistence (`save ""`, `appendonly no`), `maxmemory-policy noeviction` and
  `strategy: Recreate` for the reasons in the specification.
- `redis_exporter` sidecar exposed as port `metrics` (9121) on the `valkey`
  Service; the `PodMonitor` stays with I07.
- The chaos restart command is documented in the folder's `README.md`; the
  `make chaos-valkey` target stays with Q01 (C26).

Deviations / open items:

- **The runtime acceptance criteria were not executed by the agent.** This
  environment has no Docker, Tilt or kind cluster (only `kubectl`, `kind` and
  `gh` CLIs are present), so `tilt up` and the `kubectl` checks cannot run here.
  What was verified: `valkey.yaml` parses as three well-formed documents
  (ConfigMap `valkey-config`, Deployment `valkey`, Service `valkey`) with the
  expected `valkey.conf` directives, and the Tiltfile is syntactically valid.
  The reviewer must run `make up` and the "How to test" commands to check the
  remaining boxes.

