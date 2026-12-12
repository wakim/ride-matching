# OSRM (mapa do Rio)

Roteamento real para o simulador em `http://osrm.rm.svc:5000`, a partir do extrato
Sudeste do Geofabrik recortado pela bounding box do Rio e processado com MLD.

| Recurso | O que faz |
|---|---|
| `osrm-data` (PVC 5Gi) | guarda `rio.osm.pbf`, `rio.osrm*` e o marcador `READY` |
| `osrm-prep` (Job) | baixa/recorta o PBF e roda `osrm-extract/partition/customize` nos `initContainers` |
| `osrm` (Deployment + Service) | serve `osrm-routed --algorithm mld` na porta 5000 |

O preparo e **idempotente**: se `READY` existe no PVC, o Job termina em segundos
(`already prepared`). Para forcar um novo preparo (ex.: novo extrato), apague o PVC:

```bash
kubectl -n rm delete job osrm-prep --ignore-not-found
kubectl -n rm delete pvc osrm-data --ignore-not-found
tilt trigger osrm-prep
```

Smoke test (com o port-forward 5000 ativo):

```bash
bash smoke.sh
# ou pelo Tilt:
tilt trigger osrm-smoke
```

Sem OSRM (desenvolvimento rapido): `tilt up -- --no-osrm`.
