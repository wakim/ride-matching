# Contrato: eventos

Tipos Go em `internal/contracts/events`. Campos opcionais são **omitidos** quando ausentes (`omitempty`), nunca `null`. Tempos em milissegundos Unix (`*_ms`) ou RFC 3339 UTC (`*_at`). Coordenadas em graus decimais WGS84.

## `LatLng`

```json
{ "lat": -22.9068, "lng": -43.1729 }
```

## Tópico `locations`: `LocationItem`

Um registro Kafka por item. O Ingest recebe lotes (ver `http-api.md`) e produz item a item.

```json
{
  "entity_id": "driver:42",
  "kind": "driver",
  "seq": 1832,
  "lat": -22.97112,
  "lng": -43.18221,
  "speed_kmh": 38.5,
  "heading": 174.0,
  "sim_ts_ms": 1765400000000,
  "sent_at_ms": 1765399990000,
  "ride_id": "0b7c…",
  "phase": "trip"
}
```

| Campo | Tipo | Regras |
|---|---|---|
| `entity_id` | string | `driver:<int>` ou `passenger:<int>`; também é a chave Kafka |
| `kind` | string | `driver` ou `passenger`; deve bater com o prefixo |
| `seq` | int64 | estritamente crescente por entidade, nunca reinicia (o simulador persiste o último em memória e, no restart, começa de `now_ms`) |
| `lat`, `lng` | float64 | dentro da bounding box do Rio (`config.md`), senão o Ingest rejeita o item |
| `speed_kmh` | float64 | ≥ 0, velocidade simulada reportada |
| `heading` | float64 | 0–360 |
| `sim_ts_ms` | int64 | relógio simulado: `SIM_EPOCH_MS + (agora_ms − SIM_EPOCH_MS) × TIME_WARP` (`config.md`) |
| `sent_at_ms` | int64 | relógio real no envio |
| `ride_id` | string? | presente só para motorista em corrida (fases `pickup` e `trip`) e passageiro em `trip` |
| `phase` | string? | `pickup` ou `trip`; presente se e somente se `ride_id` estiver presente |

O Processor só roda a lógica de corrida para `kind = driver`; posições de passageiro com `ride_id` alimentam só o GEO. Códigos de rejeição do Ingest por item: `invalid_entity_id`, `kind_mismatch`, `outside_area`, `invalid_seq`, `invalid_speed`, `invalid_heading`, `invalid_phase`, `ride_id_without_phase`.

## Tópico `ride-events`: `Envelope`

```json
{
  "event_id": "5d0e…",
  "type": "DriverOffered",
  "ride_id": "0b7c…",
  "version": 3,
  "occurred_at": "2026-12-10T21:00:00.123Z",
  "payload": { }
}
```

| Campo | Regras |
|---|---|
| `event_id` | UUIDv4 gerado na activity; PK da outbox; header `event_id` |
| `type` | um dos tipos abaixo |
| `ride_id` | chave Kafka |
| `version` | `rides.version` após a mudança; crescente por corrida, começa em 1 (`RideCreated`) |
| `occurred_at` | `outbox.created_at` (relógio do Postgres) |

### Tipos e payloads

| `type` | Payload | Gerado por (activity) |
|---|---|---|
| `RideCreated` | `{ passenger_id:int, pickup:LatLng, dest:LatLng }` | CreateRide |
| `DriverOffered` | `{ offer_id:string, driver_id:int, seq:int, round:int, expires_at:string, distance_m:float }` | ReserveDriver |
| `OfferExpired` | `{ offer_id, driver_id }` | ExpireOffer |
| `OfferRejected` | `{ offer_id, driver_id }` | RejectOffer |
| `DriverAssigned` | `{ offer_id, driver_id, pickup:LatLng, dest:LatLng }` | ConfirmRide |
| `DriverArrived` | `{ driver_id, at:LatLng }` | MarkArrived |
| `TripStarted` | `{ driver_id, passenger_id, dest:LatLng }` | MarkStarted |
| `TripCompleted` | `{ driver_id, dist_m:float, dur_s:float, fare_cents:int }` | CompleteRide |
| `RideCancelled` | `{ driver_id:int?, reason:string }` (`driver_id` omitido se não havia motorista) | CancelRide |
| `RideModeChanged` | `{ mode:"auto"\|"manual" }` | SetMode |
| `PassengerNoShow` | `{ driver_id }` | MarkNoShow |
| `NoDriverFound` | `{ rounds:int }` | MarkNoDriver |
| `PaymentCaptured` | `{ amount_cents:int }` | ChargePayment |

`offer_id` tem o formato `<ride_id>:<seq>`, com `seq` sequencial por corrida (ex.: `0b7c…:3` é a terceira oferta, qualquer que seja a rodada).

### Quem consome o quê

| Consumidor | Tipos usados |
|---|---|
| gateway | todos (repassa ao painel) |
| simulator | `DriverAssigned` (vai ao embarque, `phase=pickup`), `TripStarted` (vai ao destino com o passageiro, `phase=trip`), `TripCompleted` / `RideCancelled` / `PassengerNoShow` (volta a circular, limpa `ride_id`) |
