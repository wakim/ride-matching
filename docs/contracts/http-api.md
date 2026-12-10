# Contrato: HTTP e WebSocket

JSON UTF-8. Erros sempre como `{"error": "<codigo>", "message": "<texto>"}`. Campos opcionais omitidos quando ausentes. Tipos Go em `internal/contracts/api`.

Erros genéricos válidos em qualquer rota: `401 unauthorized` (sem token ou inválido), `403 forbidden` (papel errado), `400 invalid_query`, `404 not_found`, `503 dependency_unavailable` (Temporal, Postgres ou Valkey fora).

## Autenticação (dev)

- `Authorization: Bearer <jwt>` (HS256, `DEV_JWT_SECRET`), claims: `role` (`ops` | `driver` | `passenger`), `driver_id` (se `driver`), `passenger_id` (se `passenger`), `exp`.
- `POST /v1/dev/token` (só com `DEV_MODE=true`, sem auth): `{"role":"driver","id":42}` → `200 {"token":"…"}` com validade de 12 h.
- O painel (servidor TanStack Start) guarda um token `ops` e pede tokens de motorista sob demanda; o navegador nunca vê `DEV_JWT_SECRET`.

## Ride API (`rideapi`, base `/v1`)

| Método e rota | Papel | Corpo | Sucesso | Erros |
|---|---|---|---|---|
| `POST /rides` | ops, passenger | `{passenger_id, pickup:LatLng, dest:LatLng}` + header `Idempotency-Key` (obrigatório) | `201 {ride_id}` (mesma chave → mesmo `ride_id`, `200`) | 400 `invalid_body`, 400 `missing_idempotency_key`, 422 `outside_area` |
| `GET /rides?status=active` | ops | — | `200 Snapshot` | — |
| `GET /rides/{id}` | ops | — | `200 RideView` | 404 `not_found` |
| `POST /offers/{offer_id}/accept` | driver (o da oferta) | — | `200 {status:"ASSIGNED", ride_id}` | 403 `not_your_offer`, 404 `not_found`, 409 `offer_not_current`, 409 `offer_lost` |
| `POST /offers/{offer_id}/reject` | driver (o da oferta) | — | `200 {status:"REJECTED"}` | 403, 404, 409 `offer_not_current` |
| `POST /rides/{id}/arrived` | driver da corrida, ops | — (a API anexa `GEOPOS drivers:all`) | `200 {status:"ARRIVED"}` | 409 `invalid_state`, 409 `too_far`, 409 `no_position` |
| `POST /rides/{id}/start` | driver da corrida, ops | — | `200 {status:"IN_PROGRESS"}` | 409 `invalid_state` |
| `POST /rides/{id}/complete` | driver da corrida, ops | — (a API anexa posição e `dist_m`/duração de `trip:{ride_id}`; sem o hash, usa `haversine(pickup, dest)` e o tempo desde `updated_at` × `TIME_WARP`) | `200 {status:"COMPLETED", fare_cents}` | 409 `invalid_state`, 409 `too_far`, 409 `no_position` |
| `POST /rides/{id}/cancel` | ops, passenger da corrida | `{reason}` | `200 {status:"CANCELLED"}` | 409 `invalid_state` |
| `PUT /rides/{id}/mode` | ops | `{mode:"auto"\|"manual"}` | `204` (Update `set-mode`) | 404, 400, 409 `invalid_state` |

`ride_id = UUIDv5(RIDE_ID_NAMESPACE, Idempotency-Key)`. A rota de start trata `WorkflowExecutionAlreadyStarted` como sucesso (`200`). Updates usam os UpdateIDs de `temporal.md`; a recusa do validator vira `409` com o código da recusa.

### Tipos

```json
// LatLng
{ "lat": -22.97, "lng": -43.18 }

// RideView
{ "id": "…", "passenger_id": 7, "status": "ASSIGNED", "mode": "auto", "driver_id": 42,
  "pickup": {…}, "dest": {…},          // dist_m e fare_cents omitidos até COMPLETED
  "version": 4, "created_at": "…", "updated_at": "…" }

// OfferView
{ "id": "<ride_id>:3", "ride_id": "…", "driver_id": 42, "seq": 3, "round": 2, "expires_at": "…" }

// Snapshot
{ "as_of_ms": 1765400000000,
  "rides": [RideView], "offers": [OfferView],
  "drivers": [{ "id": 42, "status": "ON_TRIP" }] }   // só motoristas não AVAILABLE
```

## Location Ingest (`ingest`)

`POST /v1/locations` (sem auth, rede interna) com `{"items": [LocationItem]}` (até `INGEST_MAX_BATCH`).

- Valida cada item (`events.md`). Itens válidos são produzidos em `locations`; a resposta só sai depois do ack de todos.
- `200 {"accepted": n, "rejected": [{"index": 3, "reason": "outside_area"}]}` (códigos de `reason` em `events.md`); `400 invalid_body` se o JSON não decodifica; `413 batch_too_large` acima de `INGEST_MAX_BATCH`; `413 body_too_large` acima de 8 MiB; `503 kafka_unavailable` se o produce falhar (o cliente repete o lote inteiro; `seq` torna isso seguro).

## Realtime Gateway (`gateway`)

`GET /ws` (WebSocket, sem auth em dev; origens permitidas em `GATEWAY_ALLOWED_ORIGINS`). Mensagens JSON com campo `t`. O Gateway é um StatefulSet (`gateway-0`, `gateway-1`), e cada pod consome com o group `gateway-<POD_NAME>`.

Cliente → servidor:

| `t` | Campos | Efeito |
|---|---|---|
| `viewport` | `bbox: [minLng, minLat, maxLng, maxLat]` | passa a receber posições só dessa área; o próximo envio é completo |
| `ping` | — | responde `pong` |

Servidor → cliente:

| `t` | Campos | Quando |
|---|---|---|
| `hello` | `pod`, `server_time_ms` | ao conectar |
| `positions` | `ts_ms`, `items: [{id, lat, lng, heading, speed_kmh, ride_id?, phase?}]`, `removed: [id]`, `full: bool` | a cada `GATEWAY_PUSH_MS`, só entidades no viewport que mudaram (ou todas se `full`); `id` é o `entity_id` completo; `removed` lista entidades sem posição há mais de 30 s |
| `ride_event` | `event: Envelope` | todo evento de `ride-events`, sem filtro |
| `pong` | — | resposta a `ping` |

Ordem de (re)conexão no painel: abrir WebSocket → enviar `viewport` → `GET /v1/rides?status=active` → aplicar snapshot → aplicar eventos guardados com `version` maior que a da corrida no snapshot.

## Simulador (`simulator`, controle)

| Método e rota | Corpo | Resposta |
|---|---|---|
| `GET /v1/sim/config` | — | `200 SimConfig` |
| `PUT /v1/sim/config` | `SimConfig` parcial (merge) | `200 SimConfig` (gravado em `sim:config`; todos os pods aplicam em ≤ 1 s) |
| `GET /v1/sim/stats` | — | `200 {pod, drivers, passengers, on_trip, ticks, last_tick_ms}` do pod que respondeu (`last_tick_ms` = instante Unix em ms). O painel chama algumas vezes e agrega por `pod`. |

```json
// SimConfig
{ "paused": false, "speed_kmh": 40, "speed_mode": "fixed", "speed_jitter": 0.15,
  "stops": false, "gps_noise_m": 4, "active_drivers": 500, "active_passengers": 200 }
```

## Worker (`worker`, admin)

`POST /debug/pause` `{"seconds": 35}` (1–60) → `204` (só `DEV_MODE=true`). Grava `debug:pause_until_ms` no Valkey, então vale para todos os pods. Ver `temporal.md#pausa-de-debug`.

## Caos (fora das APIs)

`make chaos-valkey` (reinicia o Valkey), `make chaos-worker` (mata um pod do worker), `make chaos-relay` (mata o líder). O painel mostra esses comandos na aba de testes.
