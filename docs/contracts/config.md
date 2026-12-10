# Contrato: configuração, portas e nomes

## Serviços (nome k8s = nome do binário = label `service`)

| Serviço | Porta HTTP (`HTTP_ADDR`) | Admin (`ADMIN_ADDR`) | Service k8s | Port-forward local (Tilt) |
|---|---|---|---|---|
| ingest | :8080 | :9090 | `ingest.rm.svc:8080` | 18081 |
| rideapi | :8080 | :9090 | `rideapi.rm.svc:8080` | 18082 |
| gateway | :8080 (`/ws`) | :9090 | `gateway.rm.svc:8080` (StatefulSet `gateway-0..1`) | 18083 |
| simulator | :8080 (controle) | :9090 | `simulator.rm.svc:8080` (ClusterIP) + `simulator-headless` | 18084 |
| worker | — | :9090 (inclui `/debug/pause`) | `worker.rm.svc:9090` | 18085 |
| processor | — | :9090 | — | — |
| relay | — | :9090 | — | — |
| panel | :3000 | — | `panel.rm.svc:3000` | 3000 |
| osrm | :5000 | — | `osrm.rm.svc:5000` (namespace `rm`) | 5000 |
| migrate | — (Job) | — | — | — |

Postgres no host: port-forward 15432. Kafka a partir do host: `kubectl -n rm-infra exec <redpanda-0> -- rpk topic consume …` (o broker anuncia o endereço interno).

Infra: Redpanda `redpanda.rm-infra.svc:9092`, Valkey `valkey.rm-infra.svc:6379`, Postgres `postgres.rm-infra.svc:5432`, Temporal frontend `temporal-frontend.rm-infra.svc:7233`, Temporal UI port-forward 8233, Grafana port-forward 3001, OTel Collector `otel-collector.rm-obs.svc:4317`.

Admin em todo serviço Go: `GET /healthz` (vivo), `GET /readyz` (dependências OK), `GET /metrics` (Prometheus).

## Variáveis de ambiente

Comuns a todos os serviços Go (lidas por `internal/platform/config`):

| Variável | Default | Uso |
|---|---|---|
| `SERVICE_NAME` | nome do binário | label `service`, resource OTel |
| `HTTP_ADDR` | `:8080` | API pública do serviço |
| `ADMIN_ADDR` | `:9090` | health e métricas |
| `LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |
| `KAFKA_BROKERS` | `redpanda.rm-infra.svc:9092` | lista separada por vírgula |
| `VALKEY_ADDR` | `valkey.rm-infra.svc:6379` | |
| `PG_DSN` | `postgres://rm:rm@postgres.rm-infra.svc:5432/rm?sslmode=disable` | banco da aplicação (`rm`) |
| `TEMPORAL_ADDR` | `temporal-frontend.rm-infra.svc:7233` | |
| `TEMPORAL_NAMESPACE` | `default` | |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `http://otel-collector.rm-obs.svc:4317` | vazio desliga traces |
| `DEV_MODE` | `false` | habilita token de dev e endpoints `/debug` |
| `DEV_JWT_SECRET` | — (obrigatório se `DEV_MODE=true`) | HMAC dos tokens de dev |
| `TIME_WARP` | `1` | fator do relógio simulado (inteiro ≥ 1) |
| `SIM_EPOCH_MS` | `1767225600000` | época do relógio simulado: `sim_ts_ms = SIM_EPOCH_MS + (agora_ms − SIM_EPOCH_MS) × TIME_WARP` |
| `POD_NAME` | (Downward API, todos os pods) | ordinal do simulator, group do gateway, logs |

Específicas:

| Serviço | Variável | Default | Uso |
|---|---|---|---|
| ingest | `INGEST_MAX_BATCH` | `5000` | itens por lote |
| processor | `GEOFENCE_RADIUS_M` | `50` | raio da geofence |
| processor | `GEOFENCE_MAX_SPEED_KMH` | `5` | velocidade máxima para contar leitura |
| processor | `GEOFENCE_READINGS` | `2` | leituras seguidas necessárias |
| processor | `MAX_PLAUSIBLE_SPEED_KMH` | `150` | descarta saltos acima disso (com `sim_ts_ms`) |
| rideapi | `OFFER_TIMEOUT_S` | `10` | vai para `Timing` do workflow, dividido por `TIME_WARP` |
| rideapi | `MAX_ROUNDS` | `5` | rodadas de matching |
| rideapi | `SEARCH_RADII_M` | `1000,2000,3000,5000,8000` | raio por rodada |
| rideapi | `ARRIVAL_WAIT_S` | `300` | espera no embarque antes do no-show, dividida por `TIME_WARP` |
| worker | `LOCK_TTL_MS` | `30000` | TTL do lock no Valkey |
| worker | `DRIVER_STALE_S` | `30` | `last_seen` máximo para ser candidato |
| rideapi | `RIDE_ID_NAMESPACE` | `6f1c1f7e-3f1e-4f3a-9f5e-2b7f0c1d2e3a` | namespace do UUIDv5 |
| relay | `RELAY_BATCH` | `200` | linhas por ciclo |
| relay | `RELAY_POLL_MS` | `100` | intervalo quando não há linhas |
| gateway | `GATEWAY_PUSH_MS` | `1000` | intervalo de envio de posições |
| gateway | `GATEWAY_ALLOWED_ORIGINS` | `*` com `DEV_MODE`, senão vazio | origens aceitas no WebSocket, separadas por vírgula |
| gateway | `GATEWAY_STALE_S` | `30` | entidade sem posição vira `removed` |
| simulator | `SIM_DRIVERS` | `500` | total de carros (ids 1..N) |
| simulator | `SIM_PASSENGERS` | `200` | total de passageiros (ids 1..M) |
| simulator | `SIM_TICK_MS` | `2000` | tick real |
| simulator | `SIM_SPEED_KMH` | `40` | velocidade base |
| simulator | `SIM_SPEED_MODE` | `fixed` | `fixed` ou `osrm` |
| simulator | `SIM_REPLICAS` | `1` | deve igualar `replicas` do StatefulSet |
| simulator | ordinal | de `POD_NAME` | sufixo após o último `-`; carro do pod se `driver_id % SIM_REPLICAS == ordinal`, passageiro se `passenger_id % SIM_REPLICAS == ordinal` |
| simulator | `OSRM_URL` | `http://osrm.rm.svc:5000` | |
| simulator | `INGEST_URL` | `http://ingest.rm.svc:8080` | |
| simulator | `RIDEAPI_URL` | `http://rideapi.rm.svc:8080` | só leitura no restart |
| panel | `RIDEAPI_URL`, `GATEWAY_WS_URL`, `SIMULATOR_URL`, `WORKER_ADMIN_URL` | URLs internas acima; `GATEWAY_WS_URL` público `ws://localhost:18083/ws` | |

## Escala (KEDA e HPA)

| Serviço | Mecanismo | Parâmetros |
|---|---|---|
| processor | KEDA, trigger kafka (group `processor`, tópico `locations`) | `lagThreshold 1000`, min 1, max 12 |
| worker | KEDA, trigger temporal (task queue `ride`) | alvo de backlog 20, min 1, max 6 |
| ingest, rideapi | HPA CPU 70% | min 1, max 4 (exige `metrics-server`, instalado pela I08) |
| gateway, relay, panel, osrm | fixos | gateway 2, relay 2, panel 1, osrm 1 |
| simulator | réplicas do StatefulSet = `SIM_REPLICAS` | 1 por padrão |

## Região do mapa

- Bounding box do Rio (OSRM e sorteios): `minLng -43.80, minLat -23.08, maxLng -43.09, maxLat -22.74`.
- Centro do mapa: `-22.9068, -43.1729`, zoom 12.
- Hotspots (peso relativo): Centro `-22.9035,-43.1780` (5), Copacabana `-22.9711,-43.1822` (4), Barra `-23.0004,-43.3659` (3), Galeão `-22.8100,-43.2506` (2), Maracanã `-22.9122,-43.2302` (2). Raio de dispersão 1,5 km.
