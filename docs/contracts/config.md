# Contract: configuration, ports and names

## Services (k8s name = binary name = label `service`)

| Service | HTTP port (`HTTP_ADDR`) | Admin (`ADMIN_ADDR`) | k8s Service | Local port-forward (fallback) |
|---|---|---|---|---|
| ingest | :8080 | :9090 | `ingest.rm.svc:8080` | 18081 |
| rideapi | :8080 | :9090 | `rideapi.rm.svc:8080` | 18082 |
| gateway | :8080 (`/ws`) | :9090 | `gateway.rm.svc:8080` (StatefulSet `gateway-0..1`) | 18083 |
| simulator | :8080 (control) | :9090 | `simulator.rm.svc:8080` (ClusterIP) + `simulator-headless` | 18084 |
| worker | — | :9090 (includes `/debug/pause`) | `worker.rm.svc:9090` | 18085 |
| processor | — | :9090 | — | — |
| relay | — | :9090 | — | — |
| panel | :3000 | — | `panel.rm.svc:3000` | 3000 |
| osrm | :5000 | — | `osrm.rm.svc:5000` (namespace `rm`) | 5000 |
| migrate | — (Job) | — | — | — |

Local access without port-forwards: the HTTP services are exposed by the Traefik
Ingress at `<service>.rm.local:8000` (e.g. `http://rideapi.rm.local:8000`,
`ws://gateway.rm.local:8000/ws`; `deploy/kind/ingress.yaml`, hosts entries from
`make hosts`), and Postgres at `localhost:15432` (NodePort 30432). The
port-forward column above is the fallback used by the E2E defaults and
`make forwards`.

Postgres on the host: `localhost:15432` (NodePort; no port-forward needed). Kafka from the host: `kubectl -n rm-infra exec <redpanda-0> -- rpk topic consume …` (the broker advertises the internal address).

Infrastructure: Redpanda `redpanda.rm-infra.svc:9092`, Valkey `valkey.rm-infra.svc:6379`, Postgres `postgres.rm-infra.svc:5432`, Temporal frontend `temporal-frontend.rm-infra.svc:7233`, Temporal UI `http://temporal.rm.local:8000` (or port-forward 8233), Grafana `http://grafana.rm.local:8000` (or port-forward 3001), OTel Collector `otel-collector.rm-obs.svc:4317`.

Admin on every Go service: `GET /healthz` (live), `GET /readyz` (dependencies OK), `GET /metrics` (Prometheus).

## Environment variables

Common to all Go services (read by `internal/platform/config`):

| Variable | Default | Use |
|---|---|---|
| `SERVICE_NAME` | binary name | `service` label, OTel resource |
| `HTTP_ADDR` | `:8080` | public API of the service |
| `ADMIN_ADDR` | `:9090` | health and metrics |
| `LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |
| `KAFKA_BROKERS` | `redpanda.rm-infra.svc:9092` | comma-separated list |
| `VALKEY_ADDR` | `valkey.rm-infra.svc:6379` | |
| `PG_DSN` | `postgres://rm:rm@postgres.rm-infra.svc:5432/rm?sslmode=disable` | application database (`rm`) |
| `TEMPORAL_ADDR` | `temporal-frontend.rm-infra.svc:7233` | |
| `TEMPORAL_NAMESPACE` | `default` | |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `http://otel-collector.rm-obs.svc:4317` | empty disables traces |
| `DEV_MODE` | `false` | enables the dev token, the `/v1/dev/*` routes (faults) and the `/debug` endpoints |
| `DEV_JWT_SECRET` | — (required if `DEV_MODE=true`) | HMAC of dev tokens |
| `TIME_WARP` | `1` | simulated clock factor (integer in [1, 60]); boot default, overridable at runtime through `sim:config.time_warp` |
| `SIM_EPOCH_MS` | `1767225600000` | simulated clock epoch: `sim_ts_ms = SIM_EPOCH_MS + (now_ms − SIM_EPOCH_MS) × TIME_WARP` |
| `POD_NAME` | (Downward API, all pods) | simulator ordinal, gateway group, logs |

Service-specific:

| Service | Variable | Default | Use |
|---|---|---|---|
| ingest | `INGEST_MAX_BATCH` | `5000` | items per batch |
| processor | `GEOFENCE_RADIUS_M` | `50` | geofence radius |
| processor | `GEOFENCE_MAX_SPEED_KMH` | `5` | maximum speed to count a reading |
| processor | `GEOFENCE_READINGS` | `2` | consecutive readings required |
| processor | `MAX_PLAUSIBLE_SPEED_KMH` | `150` | discards jumps above this (with `sim_ts_ms`) |
| rideapi | `OFFER_TIMEOUT_S` | `10` | goes into the workflow `Timing`, divided by `TIME_WARP` |
| rideapi | `MAX_ROUNDS` | `5` | matching rounds |
| rideapi | `SEARCH_RADII_M` | `1000,2000,3000,5000,8000` | radius per round |
| rideapi | `ARRIVAL_WAIT_S` | `300` | wait at boarding before no-show, divided by `TIME_WARP` |
| worker | `LOCK_TTL_MS` | `30000` | lock TTL in Valkey |
| worker | `DRIVER_STALE_S` | `30` | maximum `last_seen` to be a candidate |
| rideapi | `RIDE_ID_NAMESPACE` | `6f1c1f7e-3f1e-4f3a-9f5e-2b7f0c1d2e3a` | UUIDv5 namespace |
| relay | `RELAY_BATCH` | `200` | rows per cycle |
| relay | `RELAY_POLL_MS` | `100` | interval when there are no rows |
| gateway | `GATEWAY_PUSH_MS` | `1000` | position sending interval |
| gateway | `GATEWAY_ALLOWED_ORIGINS` | `*` with `DEV_MODE`, otherwise empty | origins accepted on the WebSocket, comma-separated |
| gateway | `GATEWAY_STALE_S` | `30` | entity without a position becomes `removed` |
| simulator | `SIM_DRIVERS` | `500` | total cars (ids 1..N) |
| simulator | `SIM_PASSENGERS` | `200` | total passengers (ids 1..M) |
| simulator | `SIM_TICK_MS` | `2000` | real tick |
| simulator | `SIM_SPEED_KMH` | `40` | base speed |
| simulator | `SIM_SPEED_MODE` | `fixed` | `fixed` or `osrm` |
| simulator | `SIM_REPLICAS` | `1` | must equal the StatefulSet `replicas` |
| simulator | ordinal | from `POD_NAME` | suffix after the last `-`; pod's car if `driver_id % SIM_REPLICAS == ordinal`, passenger if `passenger_id % SIM_REPLICAS == ordinal` |
| simulator | `OSRM_URL` | `http://osrm.rm.svc:5000` | |
| simulator | `INGEST_URL` | `http://ingest.rm.svc:8080` | |
| simulator | `RIDEAPI_URL` | `http://rideapi.rm.svc:8080` | read-only on restart |
| panel | `RIDEAPI_URL`, `GATEWAY_WS_URL`, `SIMULATOR_URL`, `WORKER_ADMIN_URL`, `OSRM_URL` | internal URLs above; public `GATEWAY_WS_URL` `ws://localhost:18083/ws` (gateway port-forward; `ws://gateway.rm.local:8000/ws` with the ingress); `OSRM_URL` `http://osrm.rm.svc:5000` | |

### Rate limiting and backpressure (`rideapi`, `gateway`, `ingest`)

| Variable | Default | Use |
|---|---|---|
| `RATE_LIMIT_RPS` | `50` | token refill per second and per identity |
| `RATE_LIMIT_BURST` | `100` | token bucket size |
| `MAX_INFLIGHT` | `64` | concurrent requests per pod |

## Scaling (KEDA and HPA)

| Service | Mechanism | Parameters |
|---|---|---|
| processor | KEDA, Kafka trigger (group `processor`, topic `locations`) | `lagThreshold 1000`, min 1, max 12 |
| worker | KEDA, Temporal trigger (task queue `ride`) | backlog target 20, min 1, max 6 |
| ingest, rideapi | HPA CPU 70% | min 1, max 4 (requires `metrics-server`, installed by I08) |
| gateway, relay, panel, osrm | fixed | gateway 2, relay 2, panel 1, osrm 1 |
| simulator | StatefulSet replicas = `SIM_REPLICAS` | 1 by default |

## Map region

- Rio bounding box (OSRM and random draws): `minLng -43.80, minLat -23.08, maxLng -43.09, maxLat -22.74`.
- Map center: `-22.9068, -43.1729`, zoom 12.
- Hotspots (relative weight): Centro `-22.9035,-43.1780` (5), Copacabana `-22.9711,-43.1822` (4), Barra `-23.0004,-43.3659` (3), Galeão `-22.8100,-43.2506` (2), Maracanã `-22.9122,-43.2302` (2). Dispersion radius 1,5 km.
