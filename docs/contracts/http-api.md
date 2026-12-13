# Contract: HTTP and WebSocket

JSON UTF-8. Errors always as `{"error": "<codigo>", "message": "<texto>"}`. Optional fields omitted when absent. Go types in `internal/contracts/api`.

Generic errors valid on any route: `401 unauthorized` (no token or invalid), `403 forbidden` (wrong role), `400 invalid_query`, `404 not_found`, `503 dependency_unavailable` (Temporal, Postgres or Valkey down), plus `429 rate_limited` and `503 overloaded` from the rate limiter (see below).

## Authentication (dev)

- `Authorization: Bearer <jwt>` (HS256, `DEV_JWT_SECRET`), claims: `role` (`ops` | `driver` | `passenger`), `driver_id` (if `driver`), `passenger_id` (if `passenger`), `exp`.
- `POST /v1/dev/token` (only with `DEV_MODE=true`, without auth): `{"role":"driver","id":42}` → `200 {"token":"…"}` valid for 12 h.
- The dashboard (TanStack Start server) stores an `ops` token and requests driver tokens on demand; the browser never sees `DEV_JWT_SECRET`.

## Ride API (`rideapi`, base `/v1`)

| Method and route | Role | Body | Success | Errors |
|---|---|---|---|---|
| `POST /rides` | ops, passenger | `{passenger_id, pickup:LatLng, dest:LatLng}` + header `Idempotency-Key` (required) | `201 {ride_id}` (same key → same `ride_id`, `200`) | 400 `invalid_body`, 400 `missing_idempotency_key`, 422 `outside_area` |
| `GET /rides?status=active` | ops | — | `200 Snapshot` | — |
| `GET /rides/{id}` | ops | — | `200 RideView` | 404 `not_found` |
| `POST /offers/{offer_id}/accept` | driver (the one in the offer) | — | `200 {status:"ASSIGNED", ride_id}` | 403 `not_your_offer`, 404 `not_found`, 409 `offer_not_current`, 409 `offer_lost` |
| `POST /offers/{offer_id}/reject` | driver (the one in the offer) | — | `200 {status:"REJECTED"}` | 403, 404, 409 `offer_not_current` |
| `POST /rides/{id}/arrived` | driver of the ride, ops | — (the API attaches `GEOPOS drivers:all`) | `200 {status:"ARRIVED"}` | 409 `invalid_state`, 409 `too_far`, 409 `no_position` |
| `POST /rides/{id}/start` | driver of the ride, ops | — | `200 {status:"IN_PROGRESS"}` | 409 `invalid_state` |
| `POST /rides/{id}/complete` | driver of the ride, ops | — (the API attaches position and `dist_m`/duration from `trip:{ride_id}`; without the hash, it uses `haversine(pickup, dest)` and the time since `updated_at` × `TIME_WARP`) | `200 {status:"COMPLETED", fare_cents}` | 409 `invalid_state`, 409 `too_far`, 409 `no_position` |
| `POST /rides/{id}/cancel` | ops, passenger of the ride | `{reason}` | `200 {status:"CANCELLED"}` | 409 `invalid_state` |
| `PUT /rides/{id}/mode` | ops | `{mode:"auto"\|"manual"}` | `204` (Update `set-mode`) | 404, 400, 409 `invalid_state` |

`ride_id = UUIDv5(RIDE_ID_NAMESPACE, Idempotency-Key)`. The start route treats `WorkflowExecutionAlreadyStarted` as success (`200`). Updates use the UpdateIDs from `temporal.md`; the validator's rejection becomes `409` with the rejection code.

### Types

```json
// LatLng
{ "lat": -22.97, "lng": -43.18 }

// RideView
{ "id": "…", "passenger_id": 7, "status": "ASSIGNED", "mode": "auto", "driver_id": 42,
  "pickup": {…}, "dest": {…},          // dist_m and fare_cents omitted until COMPLETED
  "version": 4, "created_at": "…", "updated_at": "…" }

// OfferView
{ "id": "<ride_id>:3", "ride_id": "…", "driver_id": 42, "seq": 3, "round": 2, "expires_at": "…" }

// Snapshot
{ "as_of_ms": 1765400000000,
  "rides": [RideView], "offers": [OfferView],
  "drivers": [{ "id": 42, "status": "ON_TRIP" }] }   // only drivers not AVAILABLE
```

### Dev faults (`rideapi`, `DEV_MODE` only)

Runtime fault injection for the panel tests tab. The routes are admin routes: they require the `ops` role like the rest of the Ride API (except `/v1/dev/token`). The faults affect only the Ride API pod that serves the request; they never reach the workflow, the worker or another service. Each entry has a TTL and expires on its own.

| Method and route | Body | Success | Errors |
|---|---|---|---|
| `GET /v1/dev/faults` | — | `200 {"faults":[FaultEntry]}` | 401 |
| `POST /v1/dev/faults` | `{kind, value_ms, probability?, ttl_s?}` | `200 {"faults":[FaultEntry]}` | 400 `invalid_body` |
| `DELETE /v1/dev/faults?kind=<kind>` | — (without `kind` clears all) | `200 {"faults":[FaultEntry]}` | 400 `invalid_body` |

```json
// FaultEntry
{ "kind": "pg_latency", "value_ms": 500, "probability": 1, "expires_at": "…" }
```

- Kinds: `pg_latency` (sleep before each Postgres call), `valkey_latency` (sleep before each Valkey call), `kafka_pause` (sleep before a Kafka produce) and `http_error` (rejects the request with `500 injected_fault`). `kafka_pause` has no effect in the Ride API while it has no Kafka produce path.
- `probability` defaults to `1` (always) and `ttl_s` to `60` (range 1–3600). `POST` replaces the entry of the same kind.
- `http_error` is not applied to `/v1/dev/faults` or `/v1/dev/token`, so the fault can always be cleared.
- Metrics: `rm_faults_active{kind}` (gauge, 1 while the entry is active) and `rm_faults_injected_total{kind}`.

## Location Ingest (`ingest`)

`POST /v1/locations` (without auth, internal network) with `{"items": [LocationItem]}` (up to `INGEST_MAX_BATCH`).

- Validates each item (`events.md`). Valid items are produced to `locations`; the response is sent only after the ack of all of them.
- `200 {"accepted": n, "rejected": [{"index": 3, "reason": "outside_area"}]}` (`reason` codes in `events.md`); `400 invalid_body` if the JSON does not decode; `413 batch_too_large` above `INGEST_MAX_BATCH`; `413 body_too_large` above 8 MiB; `503 kafka_unavailable` if produce fails (the client retries the entire batch; `seq` makes this safe).

## Realtime Gateway (`gateway`)

`GET /ws` (WebSocket, no auth in dev; allowed origins in `GATEWAY_ALLOWED_ORIGINS`). JSON messages with field `t`. The Gateway is a StatefulSet (`gateway-0`, `gateway-1`), and each pod consumes with the group `gateway-<POD_NAME>`.

Client → server:

| `t` | Fields | Effect |
|---|---|---|
| `viewport` | `bbox: [minLng, minLat, maxLng, maxLat]` | starts receiving positions only from that area; the next send is complete |
| `ping` | — | responds `pong` |

Server → client:

| `t` | Fields | When |
|---|---|---|
| `hello` | `pod`, `server_time_ms` | on connect |
| `positions` | `ts_ms`, `items: [{id, lat, lng, heading, speed_kmh, ride_id?, phase?}]`, `removed: [id]`, `full: bool` | every `GATEWAY_PUSH_MS`, only entities in the viewport that changed (or all if `full`); `id` is the full `entity_id`; `removed` lists entities without a position for more than 30 s |
| `ride_event` | `event: Envelope` | every event from `ride-events`, without filter |
| `pong` | — | response to `ping` |

(Re)connection order in the dashboard: open WebSocket → send `viewport` → `GET /v1/rides?status=active` → apply snapshot → apply stored events whose `version` is greater than the ride's version in the snapshot.

## Simulator (`simulator`, control)

| Method and route | Body | Response |
|---|---|---|
| `GET /v1/sim/config` | — | `200 SimConfig` |
| `PUT /v1/sim/config` | partial `SimConfig` (merge) | `200 SimConfig` (stored in `sim:config`; all pods apply within ≤ 1 s) |
| `GET /v1/sim/stats` | — | `200 {pod, drivers, passengers, on_trip, ticks, last_tick_ms}` from the pod that responded (`last_tick_ms` = Unix instant in ms). The dashboard calls it a few times and aggregates by `pod`. |

```json
// SimConfig
{ "paused": false, "speed_kmh": 40, "speed_mode": "fixed", "speed_jitter": 0.15,
  "stops": false, "gps_noise_m": 4, "active_drivers": 500, "active_passengers": 200,
  "time_warp": 1 }
```

`time_warp` (integer 1–60, default `TIME_WARP`) multiplies the simulated clock at runtime; every pod applies it within ≤ 1 s. `sim_ts_ms` never goes backwards: a change re-anchors the clock at its current value and it advances at the new warp (C34). New rides compute their workflow timers with the warp in effect at creation; rides already in flight keep theirs.

## Worker (`worker`, admin)

`POST /debug/pause` `{"seconds": 35}` (1–60) → `204` (only `DEV_MODE=true`). Stores `debug:pause_until_ms` in Valkey, so it applies to all pods. See `temporal.md#debug-pause`.

## Rate limiting and backpressure (`rideapi`, `gateway`, `ingest`)

The public HTTP servers apply a token bucket per identity and a bounded number of concurrent requests per pod (knobs and defaults in `config.md`). The identity is the dev token subject (`ops`, `driver:N`, `passenger:N`) when a valid `Authorization: Bearer` is present, otherwise the client IP of `RemoteAddr`. Limits are per pod, not distributed.

- Over the bucket rate: `429` `rate_limited` with `Retry-After: <seconds>`, `X-RateLimit-Limit` and `X-RateLimit-Remaining`.
- Over the in-flight limit: `503` `overloaded` with `Retry-After: 1`.
- `/healthz` and `/metrics` are exempt.

Metrics: `rm_http_rate_limited_total{service,route,reason}` (`reason` is `rate` or `inflight`; `route` is the ServeMux pattern, or `unmatched` when the request was rejected before routing) and `rm_http_inflight{service}`.

## Chaos (outside the APIs)

`make chaos-valkey` (restarts Valkey), `make chaos-worker` (kills a worker pod), `make chaos-relay` (kills the leader). The dashboard shows these commands in the tests tab.
