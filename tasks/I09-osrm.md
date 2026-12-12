---
id: I09
title: OSRM with the Rio map
track: infra
status: review
assignee: subagent-I09
depends_on: [I01]
contracts: [config.md]
---

## Context

The simulator (B11/B12) moves the cars along real streets of Rio: it asks OSRM for routes (`/route`) and snaps randomly drawn points to the road network (`/nearest`), at `http://osrm.rm.svc:5000` (`OSRM_URL`, `config.md`). The graph comes from OpenStreetMap: we download the Southeast region extract from Geofabrik, clip it by Rio's bounding box, and preprocess it with the MLD algorithm. Preparation is heavy (~1 GB download, a few minutes of CPU) and must run **once** per cluster, stored in a PVC.

## Objective

Job `osrm-prep` that idempotently generates `rio.osrm*` in a PVC, Deployment `osrm` serving `osrm-routed` on port 5000 in `rm`, Service `osrm`, port-forward `localhost:5000`, and smoke tests for `/route` and `/nearest` between points in Rio.

## Scope

**In scope**

- PVC `osrm-data`, Job `osrm-prep`, Deployment and Service `osrm`.
- Preparation script (download, clipping with `osmium`, `osrm-extract`, `osrm-partition`, `osrm-customize`).
- Readiness and smoke test.
- `deploy/osrm/Tiltfile` with the `osrm-prep` and `osrm` resources (skippable with `tilt up -- --no-osrm`, I01).

**Out of scope**

- OSRM client in Go (B11).
- Periodic map update.

## Files

You may create/change:

- `deploy/osrm/**` (`pvc.yaml`, `prep-job.yaml`, `prep.sh` in ConfigMap, `osrm.yaml`, `smoke.sh`, `Tiltfile`, optional `README.md`)

## Specification

### 1. Constants

| Item | Value |
|---|---|
| Extract | `https://download.geofabrik.de/south-america/brazil/sudeste-latest.osm.pbf` (env `OSRM_PBF_URL`, overridable) |
| Bounding box (osmium: `minLng,minLat,maxLng,maxLat`) | `-43.80,-23.08,-43.09,-22.74` (`config.md#map-region`) |
| Profile | `/opt/car.lua` (included in the image) |
| OSRM image | `ghcr.io/project-osrm/osrm-backend:v5.27.1` |
| osmium image | `debian:bookworm-slim` + `apt-get install -y osmium-tool curl ca-certificates` |
| Files on the PVC | `/data/rio.osm.pbf`, `/data/rio.osrm*`, marker `/data/READY` (contains the bbox and the date) |
| Namespace | `rm` (`osrm.rm.svc:5000`) |

### 2. `pvc.yaml`

`PersistentVolumeClaim osrm-data`, `ReadWriteOnce`, `5Gi`, kind's default storageClass (`standard`, local-path).

### 3. `prep-job.yaml` (Job `osrm-prep`)

Chained with `initContainers` (each step in a suitable image), all mounting `osrm-data` at `/data`; the final container only confirms.

```yaml
apiVersion: batch/v1
kind: Job
metadata: { name: osrm-prep, namespace: rm, labels: { app.kubernetes.io/name: osrm-prep } }
spec:
  backoffLimit: 3
  template:
    spec:
      restartPolicy: OnFailure
      volumes:
        - { name: data, persistentVolumeClaim: { claimName: osrm-data } }
        - { name: scripts, configMap: { name: osrm-scripts, defaultMode: 0755 } }
      initContainers:
        - name: download-and-clip
          image: debian:bookworm-slim
          command: ["/scripts/prep.sh", "clip"]
          env:
            - { name: OSRM_PBF_URL, value: "https://download.geofabrik.de/south-america/brazil/sudeste-latest.osm.pbf" }
            - { name: OSRM_BBOX, value: "-43.80,-23.08,-43.09,-22.74" }
          resources: { requests: { cpu: 500m, memory: 512Mi }, limits: { memory: 2Gi } }
          volumeMounts: [{ name: data, mountPath: /data }, { name: scripts, mountPath: /scripts }]
        - name: osrm-process
          image: ghcr.io/project-osrm/osrm-backend:v5.27.1
          command: ["/scripts/prep.sh", "osrm"]
          resources: { requests: { cpu: "1", memory: 1Gi }, limits: { memory: 4Gi } }
          volumeMounts: [{ name: data, mountPath: /data }, { name: scripts, mountPath: /scripts }]
      containers:
        - name: done
          image: debian:bookworm-slim
          command: ["sh", "-c", "cat /data/READY && ls -lh /data"]
          volumeMounts: [{ name: data, mountPath: /data }]
```

`prep.sh` (in ConfigMap `osrm-scripts`, generated from `deploy/osrm/prep.sh`):

```bash
#!/bin/sh
set -eu
cd /data
if [ -f READY ] && grep -q "bbox=" READY; then
  echo "already prepared:"; cat READY; exit 0          # idempotent: does not redo
fi
case "$1" in
  clip)
    apt-get update -qq && apt-get install -y -qq osmium-tool curl ca-certificates >/dev/null
    [ -s sudeste.osm.pbf ] || curl -fL --retry 5 -o sudeste.osm.pbf.part "$OSRM_PBF_URL" && mv sudeste.osm.pbf.part sudeste.osm.pbf
    osmium extract --strategy=complete_ways -b "$OSRM_BBOX" sudeste.osm.pbf -o rio.osm.pbf --overwrite
    rm -f sudeste.osm.pbf                           # frees ~1 GB
    echo "bbox=$OSRM_BBOX" > CLIPPED ;;
  osrm)
    [ -s rio.osm.pbf ] || { echo "rio.osm.pbf ausente"; exit 1; }
    osrm-extract -p /opt/car.lua rio.osm.pbf
    osrm-partition rio.osrm
    osrm-customize rio.osrm
    { cat CLIPPED; echo "profile=car algo=mld"; date -u +%FT%TZ; } > READY ;;
esac
```

(Fix the precedence of `||`/`&&` in the download with braces `{ ...; }`; the skeleton is illustrative.) Rules: download to `.part` and `mv` (an interrupted download does not leave a "valid" file); clipping and processing only if `READY` does not exist; to force a redo, delete the PVC.

### 4. `osrm.yaml` (Deployment + Service)

```yaml
apiVersion: apps/v1
kind: Deployment
metadata: { name: osrm, namespace: rm, labels: { app.kubernetes.io/name: osrm, service: osrm } }
spec:
  replicas: 1
  strategy: { type: Recreate }            # PVC RWO
  selector: { matchLabels: { app.kubernetes.io/name: osrm } }
  template:
    metadata: { labels: { app.kubernetes.io/name: osrm, service: osrm } }
    spec:
      volumes: [{ name: data, persistentVolumeClaim: { claimName: osrm-data, readOnly: true } }]
      initContainers:
        - name: wait-ready
          image: busybox:1.36
          command: ["sh", "-c", "until [ -f /data/READY ]; do echo aguardando osrm-prep; sleep 5; done"]
          volumeMounts: [{ name: data, mountPath: /data }]
      containers:
        - name: osrm
          image: ghcr.io/project-osrm/osrm-backend:v5.27.1
          args: ["osrm-routed", "--algorithm", "mld", "--max-table-size", "1000", "--port", "5000", "/data/rio.osrm"]
          ports: [{ name: http, containerPort: 5000 }]
          readinessProbe:
            httpGet: { path: "/nearest/v1/driving/-43.1729,-22.9068?number=1", port: http }
            initialDelaySeconds: 5
            periodSeconds: 10
          livenessProbe:
            tcpSocket: { port: http }
            periodSeconds: 20
          resources:
            requests: { cpu: 100m, memory: 256Mi }
            limits:   { cpu: "2",  memory: 1Gi }
          volumeMounts: [{ name: data, mountPath: /data, readOnly: true }]
---
apiVersion: v1
kind: Service
metadata: { name: osrm, namespace: rm, labels: { app.kubernetes.io/name: osrm } }
spec:
  selector: { app.kubernetes.io/name: osrm }
  ports: [{ name: http, port: 5000, targetPort: http }]
```

### 5. `smoke.sh`

Uses `BASE=${BASE:-http://localhost:5000}` and `curl` + `jq`; exits ≠ 0 on failure:

```bash
# Centro → Copacabana (lng,lat)
curl -fsS "$BASE/route/v1/driving/-43.1780,-22.9035;-43.1822,-22.9711?overview=false" \
  | jq -e '.code == "Ok" and .routes[0].distance > 5000 and .routes[0].distance < 15000'
# Barra → Galeão (long route, crosses the city)
curl -fsS "$BASE/route/v1/driving/-43.3659,-23.0004;-43.2506,-22.8100?overview=false" \
  | jq -e '.code == "Ok" and .routes[0].distance > 20000'
# nearest in Copacabana snaps within 200 m
curl -fsS "$BASE/nearest/v1/driving/-43.1822,-22.9711?number=1" \
  | jq -e '.code == "Ok" and .waypoints[0].distance < 200'
# point outside the bbox (São Paulo) should not have a route
curl -sS "$BASE/route/v1/driving/-46.63,-23.55;-46.60,-23.56" | jq -e '.code != "Ok"'
echo "osrm smoke OK"
```

### 6. `deploy/osrm/Tiltfile`

```python
load('../kind/lib/Tiltfile', 'deps')

configmap_yaml = local('kubectl create configmap osrm-scripts -n rm --from-file=prep.sh=prep.sh --dry-run=client -o yaml', quiet=True)
k8s_yaml(configmap_yaml)
k8s_yaml(['pvc.yaml', 'prep-job.yaml', 'osrm.yaml'])
k8s_resource('osrm-prep', objects=['osrm-data:persistentvolumeclaim', 'osrm-scripts:configmap'],
             resource_deps=deps('namespaces'), labels=['osrm'])
k8s_resource('osrm', port_forwards=['5000:5000'], resource_deps=['osrm-prep'], labels=['osrm'])
local_resource('osrm-smoke', cmd='bash smoke.sh', resource_deps=['osrm'],
               trigger_mode=TRIGGER_MODE_MANUAL, auto_init=False, labels=['osrm'])
```

## Metrics and logs

OSRM does not expose Prometheus. The Job logs must show, in order: download size, size of `rio.osm.pbf`, output of `osrm-extract/partition/customize`, contents of `READY`. The simulator (B11) measures latency on the client side.

## Acceptance criteria

- [x] First `tilt up`: `osrm-prep` completes (record the time in the notes) and `osrm` becomes `Ready`.
- [x] `kubectl -n rm logs job/osrm-prep -c done` shows `READY` with the bbox `-43.80,-23.08,-43.09,-22.74` and `rio.osrm.*` files (including `.mldgr`, `.cell_metrics`).
- [x] `bash deploy/osrm/smoke.sh` (with the port-forward 5000 active) prints `osrm smoke OK`.
- [x] From inside the cluster: `kubectl run -n rm c --rm -it --image=curlimages/curl -- curl -s "http://osrm.rm.svc:5000/nearest/v1/driving/-43.1729,-22.9068"` → `"code":"Ok"`.
- [x] Re-triggering the Job (`tilt trigger osrm-prep`) finishes in seconds with "already prepared" (idempotency), without a new download.
- [x] Restarting the Deployment (`kubectl -n rm rollout restart deploy/osrm`) returns to `Ready` in < 30 s.
- [x] `tilt up -- --no-osrm` creates no OSRM resources.

## How to test

```bash
make up
kubectl -n rm get job osrm-prep pvc osrm-data deploy/osrm svc/osrm
kubectl -n rm logs job/osrm-prep --all-containers --prefix | tail -50
bash deploy/osrm/smoke.sh
tilt trigger osrm-smoke
```

## Pitfalls

- **lng,lat order**: OSRM and `osmium -b` use `longitude,latitude`; the project contract writes hotspots as `lat,lng`. Reversing them gives "NoSegment" or routes in the ocean.
- **Disk and memory**: the Southeast has ~1 GB; the 5 Gi PVC is only enough because the large `.pbf` is deleted after clipping. `osrm-extract` on the Rio clipping uses ~1–2 GB of RAM; with smaller `limits`, OOMKilled.
- **`--strategy=complete_ways`** avoids ways cut at the bbox edge (routes that leave and come back).
- **Algorithm**: `osrm-partition` + `osrm-customize` require `--algorithm mld` in `osrm-routed`; with the default (`CH`), it rejects the files.
- **Download in the Job**: Geofabrik rate-limits abusive downloads; never download in a loop (`backoffLimit: 3` and `READY` marker).
- **PVC RWO + Job + Deployment**: in single-node kind it works because they are on the same node; the Deployment mounts read-only and only starts after `READY`.
- **Tilt and Jobs**: a completed Job turns green; changing `prep-job.yaml` recreates the Job, which is idempotent thanks to `READY`.

## Implementer notes

### Decisions

- **Clipping with `osmconvert` instead of `osmium extract`** (deviation from the task spec's illustrative skeleton): `osmium extract` allocates an `IdSetDense` over the whole OSM id space (~1.6 GB) regardless of the input size. In the 2Gi memory limit of the Job it is OOMKilled for both `--strategy=complete_ways` and `--strategy=simple` (measured on the kind cluster); with a 3Gi limit `complete_ways` was also OOMKilled. `osmconvert --complete-ways` (package `osmctools`) produces the same bbox clip with complete ways in ~25 s at a ~1.4 GB peak, inside the 2Gi limit. The download rules (curl to `.part` + `mv`) and the `READY` idempotency marker are unchanged.
- `prep.sh`: fixed the `||`/`&&` precedence of the skeleton with `if [ ! -s sudeste.osm.pbf ]`; `READY` is only written at the end of the `osrm` step, so an interrupted Job reuses the already clipped `rio.osm.pbf`.
- `pvc.yaml` does not pin `storageClassName`: it uses the cluster default (`standard`, local-path) as specified.
- `Tiltfile`: dependencies go through `deps()` (rule of `deploy/kind/lib/Tiltfile`) instead of literal resource names; the result is identical (`osrm-prep`, `osrm`). `--no-osrm` is handled by the root Tiltfile (I01); `deps()` returns nothing when `RM_NO_OSRM=1` (checked by executing the library's logic locally).
- No automated tests (project policy): verified by `kubectl apply --dry-run=server`, shell syntax checks, and the manual checks below.
- `smoke.sh`: the 4th check (São Paulo) adds `radiuses=1000;1000`. Without it OSRM snaps the point to the nearest road of the Rio graph (~300 km away) and returns an `Ok` route with distance 0 (verified against the deployed service).

### Verification on the kind cluster (kind-rm)

The cluster was shared with the other infra tasks and `tilt`/`docker` were not available in this environment, so the resources were applied with `kubectl` (the same YAML Tilt deploys). Times measured on 2026-12-12 UTC.

- Clean first run (empty PVC): `osrm-prep` completed in **16m33s** (825 MiB Sudeste download at ~2 MB/s ≈ 7 min, plus apt, ~25 s clip and ~1 min OSRM processing); the `osrm` Deployment became `Ready`.
- `kubectl -n rm logs job/osrm-prep -c done` shows `READY` with `bbox=-43.80,-23.08,-43.09,-22.74`, `profile=car algo=mld` and the `rio.osrm.*` files, including `.mldgr` (18M) and `.cell_metrics` (32M).
- `smoke.sh` executed in-cluster with `BASE=http://osrm.rm.svc:5000` prints `osrm smoke OK` (all four checks).
- Port-forward `5000:5000`: `/route` Centro→Copacabana → 9863.8 m.
- In-cluster `curl http://osrm.rm.svc:5000/nearest/v1/driving/-43.1729,-22.9068` → `"code":"Ok"`.
- Re-triggering the Job completes in **~5.5 s** with `already prepared` (no download).
- `kubectl -n rm rollout restart deploy/osrm` → `Ready` in **10.7 s**.
- `tilt up -- --no-osrm` was not executed (no tilt in this environment); `deps()` executed with `RM_NO_OSRM=1` returns no `osrm`/`osrm-prep` resources and the root Tiltfile skips the include.

### Open items

- The 2Gi clip limit is what forced the osmconvert switch; measured peak ~1.4 GB leaves little headroom if the extract grows.
- The apt mirror connection in this environment is flaky; the retry with an outer timeout handles it, but a first run can take a few extra minutes.
