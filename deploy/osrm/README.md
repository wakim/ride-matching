# OSRM (Rio map)

Real routing for the simulator at `http://osrm.rm.svc:5000`, from an
OpenStreetMap extract clipped to the Rio bounding box and processed with MLD.

The graph is prepared **once at image build time**, not per cluster:

| Resource | What it does |
|---|---|
| `ridematching/osrm-data` (image) | `osrm-backend` plus the prepared graph: `rio.osm.pbf`, `rio.osrm*` and the `READY` marker in `/data`. Built by `Dockerfile` running `prep.sh`. |
| `osrm` (Deployment + Service) | serves `osrm-routed --algorithm mld` on port 5000 straight from the image |

The default source is the BBBike Rio extract (~37 MiB,
`https://download.bbbike.org/osm/bbbike/RiodeJaneiro/RiodeJaneiro.osm.pbf`):
the simulator only draws points around the hotspots (Centro, Copacabana,
Barra, Galeão, Maracanã), all inside it. Its rectangle goes from -43.58 to
-42.92, so the far-west strip of the documented Rio bbox (-43.80..-43.58) has
no roads. For full bbox coverage rebuild with the Geofabrik South-East extract:

```bash
make osrm-image OSRM_DATA=1 OSRM_PBF_URL=https://download.geofabrik.de/south-america/brazil/sudeste-latest.osm.pbf
```

The downloaded extract is kept in a build cache mount
(`/root/.cache/osrm`), so an interrupted or repeated build resumes it instead
of downloading it again. The preparation peaks at several GB of RAM, but it is
deterministic: the image layers stay in the container runtime cache, so
recreating the kind cluster only costs a `kind load`.

`make up` builds the image when it is missing and loads it into kind only when
the node does not have it yet (node id + image id stamp, `.git/rm-osrm-image.stamp`).
To refresh the graph (new extract or bbox):

```bash
make osrm-image OSRM_DATA=1   # rebuilds, loads and restarts osrm if the cluster is up
```

Without OSRM (fast development): `make up OSRM=0`.

Smoke test (with the 5000 port-forward active, `make forwards`; needs `curl` and `jq`):

```bash
bash deploy/osrm/smoke.sh
# or
make osrm-smoke
```
