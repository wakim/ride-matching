# OSRM (Rio map)

Real routing for the simulator at `http://osrm.rm.svc:5000`, from the Geofabrik
South-East extract clipped to the Rio bounding box and processed with MLD.

| Resource | What it does |
|---|---|
| `osrm-data` (PVC 5Gi) | keeps `rio.osm.pbf`, `rio.osrm*` and the `READY` marker |
| `osrm-prep` (Job) | downloads/clips the PBF and runs `osrm-extract/partition/customize` in the initContainers |
| `osrm` (Deployment + Service) | serves `osrm-routed --algorithm mld` on port 5000 |

The preparation is **idempotent**: if `READY` exists on the PVC the Job finishes in
seconds (`already prepared`). To force a new preparation (e.g. a new extract),
delete the PVC:

```bash
kubectl -n rm delete job osrm-prep --ignore-not-found
kubectl -n rm delete pvc osrm-data --ignore-not-found
kubectl apply -f deploy/osrm/prep-job.yaml
```

Smoke test (with the 5000 port-forward active, `make forwards`; needs `curl` and `jq`):

```bash
bash deploy/osrm/smoke.sh
# or
make osrm-smoke
```

Without OSRM (fast development): `make up OSRM=0`.
