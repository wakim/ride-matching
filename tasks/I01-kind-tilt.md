---
id: I01
title: kind cluster, namespaces, base Tiltfile, make up/down targets
track: infra
status: review
assignee: I01-worker
depends_on: [F01]
contracts: [config.md]
---

## Context

The entire local environment runs in a kind cluster managed by Tilt (`README.md`, `docs/conventions.md#images-and-deploy`). This task creates the **base** on which tasks I02–I09 will work **in parallel**. The central point is the structure of the `Tiltfile`: each component has its own `Tiltfile` in `deploy/...`, and the root `Tiltfile` only includes them. Thus, no infra task edits the root file, and there are no merge conflicts.

## Objective

`make up` creates (if necessary) the kind cluster `rm`, applies the `rm`, `rm-infra`, `rm-obs` namespaces, and starts Tilt, which automatically includes the `Tiltfile`s of components that exist; `make down` tears everything down.

## Scope

**In scope**

- `deploy/kind/kind-config.yaml` (cluster `rm`).
- `deploy/kind/namespaces.yaml`.
- `deploy/kind/lib/Tiltfile`: Starlark library with the resource table and the `deps()` helper.
- Root `Tiltfile` with the fixed list of sub-Tiltfiles.
- `up`, `down` targets (and auxiliary `up-ci`, `cluster`, `cluster-delete`) in the `Makefile`, replacing the F01 stubs.

**Out of scope**

- Content of any component (Redpanda, Postgres…): each I0x creates its own `Tiltfile`.
- Builds and deployment of the Go services (I06, in `deploy/helm/Tiltfile`).
- `make e2e` and `make chaos-*` (both from Q01, `CHANGES.md` C26).

## Files

You may create/modify:

- `deploy/kind/**` (`kind-config.yaml`, `namespaces.yaml`, `lib/Tiltfile`, optional `README.md` inside the folder)
- `Tiltfile`
- `Makefile`: only the `up`, `down` targets and new auxiliary cluster targets

## Specification

### 1. `deploy/kind/kind-config.yaml`

```yaml
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
name: rm
nodes:
  - role: control-plane
    image: kindest/node:v1.31.4   # pin a 1.30–1.32 image supported by the installed kind version
    kubeadmConfigPatches:
      - |
        kind: KubeletConfiguration
        maxPods: 200
```

- A single node is enough. Resulting context: `kind-rm`.
- **No `extraPortMappings`**: all host access is via Tilt port-forward (table below). If in the future someone needs Ingress, add 80/443; it is out of scope.
- Recommended Docker resources: ≥ 6 CPUs and ≥ 12 GB of RAM (Redpanda, Temporal, kube-prometheus-stack and OSRM preparation combined). Document in a comment at the top of the file.
- No local registry: Tilt detects kind and loads the images with `kind load`. (Optional: `ctlptl` with a registry; if you do it, document it and keep `make up` working without it.)

### 2. `deploy/kind/namespaces.yaml`

Three `Namespace`s: `rm` (project services, OSRM, panel), `rm-infra` (Redpanda, Valkey, Postgres, Temporal, KEDA), `rm-obs` (Prometheus, Grafana, Tempo, OTel Collector). Label `app.kubernetes.io/part-of: ride-matching` on all of them.

### 3. Tilt Structure

#### 3.1 `Tiltfile` (root)

```python
# -*- mode: Python -*-
# Base of the local environment. DO NOT add components here: create deploy/<...>/Tiltfile
# and add the path to SUBTILTFILES (the only edit allowed for other tasks).
allow_k8s_contexts('kind-rm')
update_settings(max_parallel_updates=4, k8s_upsert_timeout_secs=900, suppress_unused_image_warnings=None)

config.define_bool('no-osrm')       # tilt up -- --no-osrm  (skips the heavy OSRM preparation)
cfg = config.parse()

k8s_yaml('deploy/kind/namespaces.yaml')
k8s_resource(new_name='namespaces',
             objects=['rm:namespace', 'rm-infra:namespace', 'rm-obs:namespace'],
             labels=['base'])

SUBTILTFILES = [
    'deploy/infra/redpanda/Tiltfile',   # I02
    'deploy/infra/postgres/Tiltfile',   # I03
    'deploy/infra/valkey/Tiltfile',     # I04
    'deploy/infra/temporal/Tiltfile',   # I05
    'deploy/observability/Tiltfile',    # I07
    'deploy/infra/keda/Tiltfile',       # I08 (KEDA, metrics-server, ScaledObjects)
    'deploy/osrm/Tiltfile',             # I09
    'deploy/helm/Tiltfile',             # I06 (Go services and panel)
]
for f in SUBTILTFILES:
    if f == 'deploy/osrm/Tiltfile' and cfg.get('no-osrm', False):
        continue
    if os.path.exists(f):
        include(f)
```

Rules for the sub-Tiltfiles (document at the top of the root `Tiltfile` and in `deploy/kind/lib/Tiltfile`):

1. Each sub-Tiltfile loads the extensions it needs on its own (`load('ext://helm_resource', 'helm_resource', 'helm_repo')`); `include()` does not share symbols.
2. File paths inside a sub-Tiltfile are relative to **its directory**. To reference the root, use `config.main_dir`.
3. Resource and `helm_repo` names are **global**: use exactly the names from table 3.3; for `helm_repo`, use `resource_name='repo-<componente>'`.
4. Dependencies between components **always** via `deps(...)` (below), never literal names in `resource_deps`, because the component may not exist yet.

#### 3.2 `deploy/kind/lib/Tiltfile`

```python
# Shared library. Use in a sub-Tiltfile:
#   load('../../kind/lib/Tiltfile', 'deps', 'RESOURCE_OWNERS')   # path relative to the sub-Tiltfile
RESOURCE_OWNERS = {
    'namespaces':      'Tiltfile',
    'redpanda':        'deploy/infra/redpanda/Tiltfile',
    'redpanda-topics': 'deploy/infra/redpanda/Tiltfile',
    'postgres':        'deploy/infra/postgres/Tiltfile',
    'migrate':         'deploy/infra/postgres/Tiltfile',
    'valkey':          'deploy/infra/valkey/Tiltfile',
    'temporal':        'deploy/infra/temporal/Tiltfile',
    'kps':             'deploy/observability/Tiltfile',
    'tempo':           'deploy/observability/Tiltfile',
    'otel-collector':  'deploy/observability/Tiltfile',
    'obs-extras':      'deploy/observability/Tiltfile',
    'metrics-server':  'deploy/infra/keda/Tiltfile',
    'keda':            'deploy/infra/keda/Tiltfile',
    'scaling':         'deploy/infra/keda/Tiltfile',
    'osrm-prep':       'deploy/osrm/Tiltfile',
    'osrm':            'deploy/osrm/Tiltfile',
}

def _enabled(owner):
    if owner == 'deploy/osrm/Tiltfile' and config.parse().get('no-osrm', False):
        return False
    return os.path.exists(os.path.join(config.main_dir, owner))

def deps(*names):
    """Filtra para os recursos cujo Tiltfile dono existe. Nome desconhecido = erro."""
    out = []
    for n in names:
        if n not in RESOURCE_OWNERS:
            fail('deps(): recurso desconhecido %s; adicione em deploy/kind/lib/Tiltfile' % n)
        if _enabled(RESOURCE_OWNERS[n]):
            out.append(n)
    return out
```

If `config.parse()` cannot be called from inside a file loaded with `load()` (depends on the Tilt version), replace it with a `deps(*names, skip_osrm=False)` parameter and document it; the criterion is: `deps('osrm')` returns `[]` when `--no-osrm`.

#### 3.3 Tilt resource name table (contract between I01–I09)

| Resource | Owner | Namespace | Port-forward | Tilt Label |
|---|---|---|---|---|
| `namespaces` | I01 | — | — | `base` |
| `redpanda`, `redpanda-topics` | I02 | rm-infra | — | `infra` |
| `postgres`, `migrate` | I03 | rm-infra / rm | `15432:5432` (Postgres, `config.md`, C25) | `infra` |
| `valkey` | I04 | rm-infra | — | `infra` |
| `temporal` | I05 | rm-infra | `8233:8080` (UI) | `infra` |
| `kps`, `tempo`, `otel-collector`, `obs-extras` | I07 | rm-obs | `3001:3000` (Grafana, on `kps`) | `obs` |
| `metrics-server`, `keda`, `scaling` | I08 (including `metrics-server`, C26) | kube-system / rm-infra / rm | — | `scaling` |
| `osrm-prep`, `osrm` | I09 | rm | `5000:5000` | `osrm` |
| `ingest`, `processor`, `rideapi`, `worker`, `relay`, `gateway`, `simulator`, `panel` | I06 | rm | see `config.md` (18081–18085, 3000) | `services` |

Kafka has no port-forward: the broker advertises the internal address, so reading from the host is via `kubectl -n rm-infra exec <redpanda-0> -- rpk …` (`config.md`, C25).

### 4. `Makefile`

Replace the `up`/`down` stubs from F01:

```make
KIND_CLUSTER ?= rm

cluster:
	@kind get clusters | grep -qx '$(KIND_CLUSTER)' || kind create cluster --config deploy/kind/kind-config.yaml
	@kubectl config use-context kind-$(KIND_CLUSTER)

up: cluster
	tilt up

up-ci: cluster            # starts everything and exits with 0 when all resources are ready
	tilt ci --timeout 45m

down:
	-tilt down
	kind delete cluster --name $(KIND_CLUSTER)

cluster-delete:
	kind delete cluster --name $(KIND_CLUSTER)
```

`e2e` remains a stub (Q01). Add `.PHONY` for the new targets.

## Metrics and logs

No metrics. Tilt should show the `namespaces` resource green and, with no component created yet, nothing else (no errors).

## Acceptance criteria

- [x] `make up` in a clean Docker creates the `kind-rm` cluster and opens Tilt without Tiltfile errors; `make up` run again reuses the cluster. (Verified with the podman provider — see notes.)
- [x] `kubectl get ns rm rm-infra rm-obs` lists the three namespaces.
- [x] `make up-ci` exits with code 0 when only this task's files exist.
- [x] Test of the inclusion mechanism: locally create (without committing) `deploy/infra/valkey/Tiltfile` with `load('../../kind/lib/Tiltfile', 'deps'); print(deps('postgres', 'valkey'))` and any `k8s_yaml`; Tilt includes the file and prints `['valkey']` (postgres does not exist yet). Remove afterwards. (Tilt prints `["valkey"]`; same list.)
- [x] `deps('nao-existe')` fails with a clear message.
- [x] `tilt up -- --no-osrm` does not include `deploy/osrm/Tiltfile` and `deps('osrm')` returns `[]`. (Verified with `tilt ci -- --no-osrm` plus a bounded `tilt up` startup check.)
- [x] `make down` removes the cluster (`kind get clusters` does not list `rm`).
- [x] A comment at the top of `Tiltfile` explains the 4 rules for sub-Tiltfiles.

## How to test

```bash
make up            # Ctrl+C to exit the UI; the cluster keeps running
kubectl --context kind-rm get ns
make up-ci
make down
kind get clusters
```

## Pitfalls

- **`include()` does not share variables** and each included file runs in its own directory; therefore the library is loaded with `load()` by relative path and uses `config.main_dir` to check existence.
- **`config.parse()` can only be called once in some versions**; if Tilt complains, pass the value as a parameter (see 3.2).
- **A resource in `resource_deps` that does not exist** takes down the entire Tiltfile; hence the `deps()`.
- **`allow_k8s_contexts`**: without it, Tilt refuses non-local contexts; with the wrong name, it refuses kind. The context is `kind-rm`.
- **Windows**: `make` must run in Git Bash/WSL; `grep -qx` exists in Git Bash. Do not use cmd syntax.
- **Node image**: the `kindest/node` image must be compatible with the version of the `kind` binary; check kind's releases table and pin it.

## Implementer notes

- **Decisions**: single control-plane node with `kindest/node:v1.31.4` (accepted by the installed kind v0.33.0), `maxPods: 200`, no registry and no extraPortMappings. Added `deploy/kind/README.md` (allowed by the Files list) documenting the cluster, port-forwards and the rules for sub-Tiltfiles. Added the eight service resource names from table 3.3 to `RESOURCE_OWNERS` (owner `deploy/helm/Tiltfile`, I06) so `deps()` works for services too; this is backward-compatible and does not change any existing entry.
- **Deviation — `--no-osrm` propagation**: with Tilt 0.38, `config.parse()` fails with "can only be called from one Tiltfile working directory per run" when the root and an `include()`d sub-Tiltfile both parse config. A plain `deps(*names, skip_osrm=False)` parameter would not satisfy "`deps('osrm')` returns `[]`" from a sub-Tiltfile. Instead the root parses the flag once and publishes `RM_NO_OSRM=1` via `os.putenv()`; `deploy/kind/lib/Tiltfile` reads that env var (no `config.parse()`). Documented in both files. `tilt ci -f <sub>/Tiltfile` without the root behaves as `--no-osrm=false`.
- **Verification performed (kind v0.33.0, kubectl v1.37.4, tilt v0.38.0, Windows)**: `kind create cluster --config deploy/kind/kind-config.yaml --wait 300s` succeeded with `KIND_EXPERIMENTAL_PROVIDER=podman` (no Docker daemon on this machine; podman machine running, 8 CPUs / ~5.4 GB RAM). `make up-ci` exited 0 with "SUCCESS. All workloads are healthy."; `kubectl --context kind-rm get ns rm rm-infra rm-obs --show-labels` showed all three Active with `app.kubernetes.io/part-of=ride-matching`; `make cluster` run twice reused the cluster; `make up` opened the UI at localhost:10350 and loaded the Tiltfile without errors (stopped after 25 s); temporary sub-Tiltfiles confirmed inclusion (`["valkey"]`), unknown-dep failure and `--no-osrm` skip with `deps('osrm') == []` (all temp files removed); `make down` deleted the cluster and `kind get clusters` reported none.
- **Not run**: the exact "clean Docker" path (Docker is not installed here) and the interactive Tilt UI was stopped with a bounded timeout rather than Ctrl+C. Tilt warns "running Kind without a local image registry"; optional `ctlptl` was intentionally not added (out of scope, `make up` works without it). No Go tests are applicable — this task adds no Go code.
- **Open items**: none.

