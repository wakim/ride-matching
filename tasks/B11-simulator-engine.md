---
id: B11
title: "Simulator: engine, OSRM, sharding, batches, control API"
track: backend
status: done
assignee: "subagent-B11"
depends_on: [F02]
contracts: [config.md, events.md, http-api.md, valkey.md, kafka.md]
---

## Context

The simulator is the source of all movement in the system: cars and passengers moving through the real streets of Rio, with OSRM routes, sending positions to Location Ingest every 2 s (flow 1 of `docs/architecture.md`). It runs as a **StatefulSet** with sharding by `driver_id % N` (ADR-09) so that each entity belongs to a single pod and per-entity order is preserved all the way to Kafka (Ingest only responds after the ack, and each pod sends one batch at a time).

This task delivers the **engine**: simulated clock, world (cars and passengers), routes, movement, batch per tick, Ingest client, OSRM client, dynamic configuration via Valkey (`sim:config`), and the control API. It does **not** follow rides: that is B12, which implements the `RideTracker` interface defined here. Until B12 exists, the engine uses a `NoopTracker` and the cars only drive around.

Milestone: M2 (GPS on the map), together with B01, B02, B10 and W01.

## Objective

A `simulator` binary that, with `SIM_REPLICAS` pods, moves `active_drivers` cars and keeps `active_passengers` passengers stationary near the hotspots, sends **one batch per tick per pod** to `POST /v1/locations` with strictly increasing `seq` per entity, applies `SimConfig` in ≤ 1 s on all pods, and exposes `GET/PUT /v1/sim/config` and `GET /v1/sim/stats`.

## Scope

**In scope**

- Parsing the ordinal from `POD_NAME` and the entity ownership rule.
- OSRM client (`/nearest`, `/route`) with concurrency limit, timeout, and metric.
- `Route` type with accumulated distance and `At(d)` interpolation.
- In-memory world: cars (state, route, position, speed, `seq`, ride stamp) and passengers (position, `seq`, ride stamp).
- Asynchronous route planner (off the tick's critical path).
- Tick loop: simulated clock, movement (`fixed`/`osrm` modes, jitter, stops), GPS noise, batch assembly, send with retry, wait for the response.
- `SimConfig`: env var defaults, read/write in `sim:config`, 1 s poll, partial merge, validation; paused mode; scaling of `active_drivers` / `active_passengers`.
- HTTP control API and metrics.
- `RideTracker` + `WorldControl` interface (internal contract with B12) and `NoopTracker`.
- `cmd/simulator/main.go` with config, admin server, graceful shutdown.

**Out of scope**

- Consuming `ride-events`, following rides, recovering rides on restart, recovery `GEOPOS` (B12).
- Helm values, StatefulSet, headless Service, Tilt (I06). The root Dockerfile (F01) already builds `ridematching/simulator:dev`.
- OSRM itself (I09).

## Files

May create/modify:

- `cmd/simulator/main.go` (leaves the **marked line** `// B12:tracker` that B12 may change; see §10 and `TODO.md`)
- `internal/simulator/` — all files **except** `rides*` (which belong to B12). Suggested split:
  - `clock.go` — simulated clock and `Clock` interface (injectable in tests)
  - `shard.go` — ordinal, `Owns`, pod id lists
  - `osrm.go` — OSRM client
  - `route.go` — `Route`, `NewRoute`, `At`
  - `world.go` — `Driver`, `Passenger`, `World`
  - `movement.go` — advance per tick, speed, jitter, stops, noise
  - `planner.go` — asynchronous queue of route requests
  - `spawn.go` — random selection of points near hotspots and cruise destinations
  - `batch.go` — batch assembly (`[]events.LocationItem`) and `Sequencer`
  - `ingest.go` — `POST /v1/locations` client with retry
  - `simconfig.go` — `SimConfig`, defaults, merge, validation, `ConfigStore` (Valkey)
  - `engine.go` — tick loop and orchestration
  - `tracker.go` — `RideTracker`, `WorldControl`, `NoopTracker`
  - `api.go` — HTTP control handlers
  - `metrics.go` — Prometheus metrics
  - corresponding `*_test.go`
- Minimal additions to `go.mod` / `go.sum`.
- If `internal/contracts/api` (F02) does not have `SimConfig`/`SimStats`, add them there in a backward-compatible way and mention it in the PR.

## Specification

### 1. Configuration (env)

Read with `internal/platform/config` (names from `config.md`):

| Variable | Default | Use here |
|---|---|---|
| `HTTP_ADDR` | `:8080` | Control API |
| `ADMIN_ADDR` | `:9090` | `/healthz`, `/readyz`, `/metrics` (via `internal/platform/httpx`) |
| `VALKEY_ADDR` | `valkey.rm-infra.svc:6379` | `sim:config` |
| `TIME_WARP` | `1` | integer ≥ 1; reject boot if < 1 (env only; the panel displays it, does not change it, C24) |
| `SIM_EPOCH_MS` | `1767225600000` | simulated clock epoch (C23) |
| `SIM_DRIVERS` | `500` | car ids 1..N (≤ 2000, see seed) |
| `SIM_PASSENGERS` | `200` | passenger ids 1..M (≤ 1000) |
| `SIM_TICK_MS` | `2000` | real tick |
| `SIM_SPEED_KMH` | `40` | default for `speed_kmh` |
| `SIM_SPEED_MODE` | `fixed` | default for `speed_mode` |
| `SIM_REPLICAS` | `1` | sharding N |
| `POD_NAME` | — (Downward API) | ordinal |
| `KAFKA_BROKERS` | `redpanda.rm-infra.svc:9092` | not used in B11 (B12) |
| `OSRM_URL` | `http://osrm.rm.svc:5000` | |
| `INGEST_URL` | `http://ingest.rm.svc:8080` | |
| `RIDEAPI_URL` | `http://rideapi.rm.svc:8080` | not used in B11 (B12) |

Fail boot (exit ≠ 0 with a clear log) if `SIM_DRIVERS > 2000`, `SIM_PASSENGERS > 1000`, `TIME_WARP < 1`, `SIM_REPLICAS < 1`, or if the ordinal is invalid.

### 2. Sharding

- Ordinal = integer after the **last** `-` of `POD_NAME` (`simulator-0` → 0, `simulator-12` → 12). If `POD_NAME` is empty and `SIM_REPLICAS == 1`, ordinal = 0 (local run). If it is not parseable, or `ordinal >= SIM_REPLICAS`, fail at boot.
- **Single rule (`config.md`, CHANGES.md C22):** the pod owns car `id` if `driver_id % SIM_REPLICAS == ordinal`. Ids start at 1, so with N=3 pod 0 gets 3, 6, 9…; pod 1 gets 1, 4, 7…; pod 2 gets 2, 5, 8…. **Do not** use `(id-1) % N`; the same formula must be used by B12 and by any tool that needs to know which pod has a car.
- **Passengers:** `passenger_id % SIM_REPLICAS == ordinal` (`config.md`, C22).
- Expose `func Owns(id, replicas, ordinal int) bool` and `func OwnedIDs(max, replicas, ordinal int) []int` (pure, testable).
- **Active** entity = owned by the pod **and** `id <= active_drivers` (or `active_passengers`). `active_*` is a **global** total (ids 1..K), not per pod.
- Changing `SIM_REPLICAS` requires restarting all pods (the StatefulSet restarts on env change). ADR-09 requires this to be done with the simulation paused; there is no hot rebalancing.

### 3. Simulated clock and `seq`

- Contract simulated clock (`config.md`, `events.md`, CHANGES.md C23): `sim_ts_ms = SIM_EPOCH_MS + (now_ms − SIM_EPOCH_MS) × TIME_WARP`, with `SIM_EPOCH_MS` read from the environment (default `1767225600000`, 2026-01-01 UTC). It never goes back on restart (with the same `TIME_WARP`) and is the same across pods.

  ```go
  func SimNow(realMs, epochMs, warp int64) int64 { return epochMs + (realMs-epochMs)*warp }
  ```

  With `TIME_WARP=1`, `sim_ts_ms == now_ms`. The nominal advance per tick is `SIM_TICK_MS × TIME_WARP`. The simulated `dt` used in movement is `simNow - lastSimNow`, capped at `3 × SIM_TICK_MS × TIME_WARP` (avoids teleporting after a long Ingest outage).
- `Sequencer`: on startup, `base = time.Now().UnixMilli()`; each entity starts with `lastSeq = base`; for each assembled item, `seq = lastSeq + 1`. It never resets while the process is alive. Since the pod generates at most 1 item per entity every `SIM_TICK_MS` (≥ 1 ms), a restart always starts above the previous last `seq` (`events.md`: "on restart, starts from `now_ms`").
- `seq` is assigned **during batch assembly**; a resend of the same batch (503) uses exactly the same bytes and therefore the same `seq`.

### 4. OSRM client

Interface (for fakes in tests):

```go
type Router interface {
    Nearest(ctx context.Context, p geo.LatLng) (geo.LatLng, error)
    Route(ctx context.Context, from, to geo.LatLng) (*Route, error)
}
```

- `Nearest`: `GET {OSRM_URL}/nearest/v1/driving/{lng},{lat}?number=1` → `waypoints[0].location` (`[lng, lat]`). **Mind the lng,lat order** in the URL and in the response.
- `Route`: `GET {OSRM_URL}/route/v1/driving/{lng1},{lat1};{lng2},{lat2}?overview=full&geometries=geojson&annotations=speed&steps=false` → `routes[0].geometry.coordinates` (`[][2]float64`, lng/lat), `routes[0].distance` (m), `routes[0].legs[0].annotation.speed` (`[]float64`, m/s, one value per pair of consecutive coordinates).
- `code != "Ok"` (`NoRoute`, `NoSegment`, …) → typed error `ErrNoRoute`. HTTP ≠ 200 → error.
- Timeout per call: 3 s. Concurrency semaphore: 8 simultaneous calls per pod (constant, adjustable by internal flag). No internal retry; the caller decides.
- If `len(speed) != len(coords) - 1`, ignore the speeds (route without annotations, `osrm` mode falls back to the fixed `speed_kmh` for that route) and record it in the `debug` log.
- Format coordinates with `strconv.FormatFloat(x, 'f', 6, 64)`.
- Metric `rm_sim_osrm_seconds{endpoint="route"|"nearest", result="ok"|"error"}` on every call.
- On boot, wait for OSRM to respond (`Nearest` at the center of the map) with backoff up to 120 s (OSRM may be loading the graph); `/readyz` only becomes OK after that.

### 5. `Route` and interpolation

```go
type Route struct {
    Points   []geo.LatLng // >= 2 points
    Cum      []float64    // Cum[0]=0; Cum[i]=Cum[i-1]+haversine(Points[i-1],Points[i])
    SpeedsMS []float64    // optional; len = len(Points)-1
    Total    float64      // = Cum[len-1]
}
func NewRoute(points []geo.LatLng, speeds []float64) (*Route, error)
// At returns position, heading (degrees 0–360, segment bearing) and the segment index for distance d along the route.
func (r *Route) At(d float64) (p geo.LatLng, heading float64, seg int)
```

- Use `geo.Haversine`, `geo.Bearing` and the interpolation from `internal/geo` (same formula as the Processor's Lua).
- `At` performs a binary search on `Cum` (`sort.SearchFloat64s`), interpolating linearly between `Points[seg]` and `Points[seg+1]` by the fraction `(d - Cum[seg]) / (Cum[seg+1]-Cum[seg])`. `d < 0` → start; `d >= Total` → last point.
- Zero-length segments (duplicated OSRM points) cannot divide by zero: remove consecutive duplicates in `NewRoute` (summing the speeds correctly: discard the speed of the removed segment).
- **Exact endpoint:** when the route is to a ride target (B12) or to the roaming destination, if `haversine(lastPoint, target) > 1 m`, append the exact target as the last point (OSRM returns the point snapped to the road; the destination clicked in the panel may be tens of meters from the street, and the geofence is 50 m). The speed of this extra stretch is 10 km/h.
- Fallback without OSRM: `StraightRoute(from, to)` with 2 points (used when OSRM fails repeatedly for a ride target, see §7).

### 6. World

```go
type DriverState int // Roaming, WaitingRoute, Stopped, ToTarget, Parked
type Driver struct {
    ID        int
    Active    bool
    HasPos    bool
    Pos       geo.LatLng   // true position (no noise)
    Heading   float64
    SpeedKmh  float64      // effective speed of the last tick
    State     DriverState
    Route     *Route
    RouteD    float64      // distance already traveled on the route
    Goal      Goal         // GoalRoam{Dest} or GoalTarget{Target, RideID, Phase}
    Gen       uint64       // increments on each new goal; discards stale route responses
    SpeedFac  float64      // current jitter factor
    StopUntil int64        // sim ms until which it is stopped (stops)
    RideID    string       // stamp; empty outside a ride
    Phase     string       // "", "pickup", "trip"
    LastSeq   int64
}
type Passenger struct {
    ID       int
    Active   bool
    HasPos   bool
    Pos      geo.LatLng
    RideID   string // only in the trip phase
    Phase    string // "" or "trip"
    Follow   *geo.LatLng // position to copy on this tick (set by the tracker)
    LastSeq  int64
}
```

The world is only touched by the engine goroutine. Any other goroutine (planner, API, B12 tracker) communicates through channels or through the methods called **inside** the tick (see §10).

### 7. Route planner

- Queue (`chan routeReq`, capacity `2 × SIM_DRIVERS`) served by 8 goroutines that call `Router.Route`; results come back through `chan routeRes{DriverID, Gen, Route, Err}`.
- At the start of each tick, the engine drains the results without blocking; a response whose `Gen` differs from the car's current `Gen` is discarded (e.g.: a roaming destination requested before B12 assigns a ride).
- While waiting for the route, the car stays in `WaitingRoute` (stopped, `speed_kmh = 0`).
- Roaming (`Roaming`): upon reaching the end of the route, draw a new destination (see §9) and request a route. Optional prefetch: request the next route when less than 300 m remain.
- Route error while roaming: draw another destination on the next tick (maximum 1 request per car per tick).
- Route error for a ride target: retry with backoff (2, 4, 8 real s); after 3 failures, use `StraightRoute` so the ride doesn't get stuck; `warn` log with `driver_id`, `ride_id`.

### 8. Movement per tick

For each active car, with `dt = simDt` in seconds:

1. If `State == Parked` or `WaitingRoute`: `SpeedKmh = 0`, position unchanged.
2. If `stops == true` and the car is moving, on each tick with probability `p = 0.03 × (dt / 2)` (capped at 0.5) start a stop of `U(10, 40)` simulated s (`State = Stopped`, `SpeedKmh = 0`). Do **not** start stops within 150 m of a ride target (avoids counting geofence readings at the wrong time and delaying arrivals).
3. Segment speed: `fixed` → `speed_kmh / 3.6`; `osrm` → `SpeedsMS[seg]` (if absent or 0, `speed_kmh / 3.6`). Multiply by `SpeedFac = 1 + speed_jitter × U(-1, 1)`, redrawn on each new route and every 30 simulated s. Clamp to the range [5, 110] km/h.
4. Integrate across segments: while there is time `t`, consume `min(t × v, distance to the end of the segment)`, recalculating `v` on the next segment. Upon reaching `Total`: ride target → `State = Parked` exactly at the last point; roaming → new destination.
5. `Pos, Heading = Route.At(RouteD)`. `SpeedKmh = distance traveled in this tick / dt × 3.6` (speed **effective**: 0 when stopped, lower on arrival). When stopped, keeps the last `Heading`.

Reporting `speed_kmh < GEOFENCE_MAX_SPEED_KMH` on 2 readings is what makes the Processor confirm arrival: a car parked at the target **must** report `0`.

### 9. Position sampling

- Hotspots and weights from `config.md` (Centro 5, Copacabana 4, Barra 3, Galeão 2, Maracanã 2), dispersion radius 1.5 km: pick a hotspot by weight, draw distance `r = 1500 × sqrt(U(0,1))` and a uniform angle, convert with `geo` (offset by bearing/distance).
- Boot: passengers and cars without a recovered position (see `RideTracker.Start`) get a point near a hotspot and snapping to a road with `Nearest` (concurrency 8). When `Nearest` fails or the snap is more than 100 m away (water, forest or another off-road area), the point is discarded and the engine draws another one on a later tick: an entity never enters the batch at the drawn point.
- Roaming destination: 60% point near a hotspot; 40% point at `U(1000, 4000)` m in a random direction from the current position. Always clamp to the Rio bounding box with a 0.01° margin (`minLng -43.80, minLat -23.08, maxLng -43.09, maxLat -22.74`).
- Passengers are **static** (`speed_kmh = 0`, `heading = 0`), except when the tracker sets `Follow` (`trip` phase, B12).

### 10. `RideTracker` (internal contract with B12)

File `tracker.go`. B12 implements it in `rides*.go`; until then, `NoopTracker`.

```go
// WorldControl can only be used inside Start or BeforeTick (engine goroutine).
type WorldControl interface {
    OwnsDriver(id int) bool
    OwnsPassenger(id int) bool
    Driver(id int) (DriverView, bool)       // copy: Pos, HasPos, Active, RideID, Phase, State
    Passenger(id int) (PassengerView, bool)
    PlaceDriver(id int, p geo.LatLng)        // recovery: sets position without a route
    PlacePassenger(id int, p geo.LatLng)
    // Takes the car to target stamped with rideID/phase ("pickup" or "trip"); increments Gen,
    // discards the current route and requests a new one from the planner; on arrival, stays Parked reporting 0 km/h.
    DriveTo(driverID int, rideID, phase string, target geo.LatLng)
    // Clears the stamp and goes back to roaming (new random destination).
    ReleaseDriver(driverID int)
    // Stamps the passenger (trip phase) and makes it copy 'pos' on this tick.
    FollowPassenger(passengerID int, rideID string, pos geo.LatLng)
    // Clears the stamp; the passenger stays stopped at 'at'.
    ReleasePassenger(passengerID int, at geo.LatLng)
}

type RideTracker interface {
    // Called once, before the default spawn and the first tick. May block (recovery).
    // Entities with a position set here are not randomly placed.
    Start(ctx context.Context, w WorldControl) error
    // Called at the start of each tick, before movement.
    BeforeTick(simNowMs int64, w WorldControl)
    // Called after car movement and before assembling the batch (the passenger follows the car on the same tick).
    AfterMove(simNowMs int64, w WorldControl)
}

type NoopTracker struct{}
```

- A `Start` error is logged and the engine proceeds with the default spawn (the simulator cannot go down because of the Ride API).
- A car with `RideID != ""` is never deactivated by reducing `active_drivers` until `ReleaseDriver` (see §12).
- `cmd/simulator/main.go` receives the tracker through the constructor: `simulator.NewEngine(cfg, deps, tracker)`. In this task the tracker comes from **one marked line**, the only one in `main.go` that B12 may change (exception in `TODO.md`, CHANGES.md C26):

  ```go
  var tracker simulator.RideTracker = simulator.NoopTracker{} // B12:tracker
  ```

  Before that line, `main.go` must have in scope `ctx`, `cfg` (simulator config, with `RIDEAPI_URL` and `KAFKA_BROKERS`), `vk` (Valkey client), `clock` and `log`, so that B12 can swap the line for a single constructor call without touching the rest of the file.

### 11. Batch and sending

Order within a tick (single goroutine):

1. Read the current `SimConfig` (updated by the poller, §12) and drain planner results.
2. If `paused`: do not move, do not send; update `lastSimNow = simNow`, metrics, and go back to waiting for the next tick.
3. `tracker.BeforeTick` → move cars (§8) → `tracker.AfterMove` → apply passengers' `Follow`.
4. Assemble the batch: one `events.LocationItem` per active car in the pod and per active passenger in the pod, **even when stopped** (keeps `last_seen` and GEO fresh). Deterministic order: cars by id, then passengers by id.
   - `entity_id` = `driver:<id>` / `passenger:<id>`; `kind` = `driver` / `passenger`.
   - `lat`, `lng`: true position + Gaussian noise with σ = `gps_noise_m` **for cars only** (passengers without noise); after the noise, clamp to the bounding box.
   - `speed_kmh` ≥ 0; `heading` normalized to [0, 360).
   - `sim_ts_ms` = `SimNow(now, SIM_EPOCH_MS, TIME_WARP)`; `sent_at_ms` = real `now` at assembly time.
   - `ride_id` and `phase` **only** when stamped (`omitempty`): car in `pickup` or `trip`; passenger only in `trip`.
5. Serialize once and send `POST {INGEST_URL}/v1/locations` with `{"items":[...]}` and `Content-Type: application/json`. If the total exceeds 5000 items (default of `INGEST_MAX_BATCH`), split into sub-batches sent **in sequence**, each one waiting for the response.
6. **Wait for the response before any further send.** Responses:
   - `200 {"accepted": n, "rejected": [...]}` → add up metrics; `debug` log of the rejected ones (with `reason`), `warn` if > 1% of the batch.
   - `503` (`kafka_unavailable`), another `5xx` or a network error → **resend the same body** with backoff 250 ms, 500 ms, 1 s, 1 s… until success or `ctx` canceled; each failure increments `rm_sim_ingest_errors_total{reason}`.
   - `400` → bug: `error` log with the response body, discard the batch, `rm_sim_ingest_errors_total{reason="bad_request"}`.
7. The tick only ends after the send completes. Use `time.Ticker(SIM_TICK_MS)`; if the tick overran the interval, the next one starts immediately (the `Ticker` drops accumulated ticks) and `rm_sim_tick_overruns_total` increments. There are never two batches in flight in the same pod.

HTTP client with a 10 s timeout per request and trace context propagation (`otelhttp`).

### 12. `SimConfig` (Valkey `sim:config`)

```json
{ "paused": false, "speed_kmh": 40, "speed_mode": "fixed", "speed_jitter": 0.15,
  "stops": false, "gps_noise_m": 4, "active_drivers": 500, "active_passengers": 200 }
```

- Defaults when the key does not exist: `paused=false`, `speed_kmh=SIM_SPEED_KMH`, `speed_mode=SIM_SPEED_MODE`, `speed_jitter=0.15`, `stops=false`, `gps_noise_m=4`, `active_drivers=SIM_DRIVERS`, `active_passengers=SIM_PASSENGERS`.
- Validation: `speed_kmh` in [5, 120]; `speed_mode` ∈ {`fixed`, `osrm`}; `speed_jitter` in [0, 0.5]; `gps_noise_m` in [0, 50]; `active_drivers` in [0, `SIM_DRIVERS`]; `active_passengers` in [0, `SIM_PASSENGERS`]. Unknown fields → error.
- Poller: every 1 s, `GET sim:config`; if the JSON changed, decode, validate and publish the new config to the engine (via `atomic.Pointer[SimConfig]`). Valkey error: keep the last config, rate-limited `warn` log (1 per 30 s).
- Invalid value written by third parties: ignore, keep the previous one, `error` log.
- Scaling:
  - `active_drivers` larger: new active cars receive a hotspot position (with `Nearest`, asynchronous; until they have a position they do not enter the batch).
  - `active_drivers` smaller: cars with id above the limit and without `RideID` become inactive (they stop sending; `last_seen` ages and `FindCandidates` ignores them after 30 s). Cars on a ride only become inactive after `ReleaseDriver`.
  - Passengers: same; a passenger in `trip` is not deactivated.
- `paused=true`: nothing moves and **nothing is sent**. It is the safe state for changing `SIM_REPLICAS` (no pod sends, so there are no two sources of `seq` for the same entity). When unpausing, the first `dt` is the nominal one (the clock does not "jump").

### 13. Control API (`HTTP_ADDR`, base `/v1/sim`)

Errors always `{"error": "<codigo>", "message": "<texto>"}`.

| Route | Behavior |
|---|---|
| `GET /v1/sim/config` | `200 SimConfig` in effect (the one from `sim:config`, or the defaults if absent). Valkey unavailable → `503 dependency_unavailable` (C19). |
| `PUT /v1/sim/config` | Body = partial `SimConfig`. Read the current config (`GET sim:config` or defaults), merge field by field (only fields present in the JSON), validate, `SET sim:config <json>`, apply locally immediately and respond with the complete `200 SimConfig`. Invalid body or out of bounds → `400 invalid_body` with the field message. Valkey unavailable → `503 dependency_unavailable` (C19). The other pods apply it in ≤ 1 s via the poller. |
| `GET /v1/sim/stats` | `200 {pod, drivers, passengers, on_trip, ticks, last_tick_ms}` **for this pod**: `pod` = `POD_NAME` (or `local`), `drivers`/`passengers` = active entities of the pod, `on_trip` = cars of the pod with `RideID != ""`, `ticks` = ticks completed since boot, `last_tick_ms` = Unix timestamp (ms) of the end of the last tick (C24). Each call is answered by one pod (the Service balances); aggregation is done by the panel (W03). |

Partial merge: decode the body into `map[string]json.RawMessage`, reject unknown keys, apply each key to the current struct. Race between two simultaneous `PUT`s: last write wins (acceptable).

The handler does not touch the world: it reads atomic counters published by the engine at the end of each tick.

### 14. `main.go`

1. Config, logger (`logx`), OTel (`otelx`), admin (`httpx`) with `/readyz` depending on: OSRM having responded at least once, Valkey `PING` OK, initial spawn completed.
2. Valkey (`valkeyx`), `ConfigStore`, poller.
3. OSRM router, planner, Ingest client.
4. `NewEngine(...)`, `tracker.Start`, default spawn, tick loop in a goroutine.
5. Control API server.
6. `SIGTERM`: stop scheduling ticks, let the in-flight send finish (max. 5 s), close servers; total ≤ 20 s.

## Metrics and logs

All with label `service="simulator"` (via `internal/platform`).

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `rm_sim_tick_seconds` | histogram | — | duration of the entire tick (movement + batch + send, including retries). Buckets: 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10 |
| `rm_sim_entities` | gauge | `kind` (`driver`/`passenger`), `state` | active entities of the pod by state. Cars: `roaming`, `waiting_route`, `stopped`, `pickup`, `parked`, `trip`. Passengers: `idle`, `trip` |
| `rm_sim_ingest_errors_total` | counter | `reason` (`unavailable`, `http_5xx`, `network`, `bad_request`) | send failures to Ingest |
| `rm_sim_osrm_seconds` | histogram | `endpoint` (`route`/`nearest`), `result` (`ok`/`error`) | latency of OSRM calls |
| `rm_sim_ingest_items_total` | counter | `result` (`accepted`/`rejected`) | items per Ingest response |
| `rm_sim_tick_overruns_total` | counter | — | ticks that exceeded `SIM_TICK_MS` |
| `rm_sim_paused` | gauge | — | 1 if paused |

Logs (JSON, `slog`): boot (`pod`, `ordinal`, `replicas`, `owned_drivers`, `owned_passengers`, `time_warp`), applied config change (changed fields), Ingest and OSRM errors with sampling (at most 1 log per reason every 10 s), car without a route to the ride target (`driver_id`, `ride_id`).

## Acceptance criteria

- [ ] `ParseOrdinal` and `Owns` implemented with the rules `driver_id % SIM_REPLICAS == ordinal` and `passenger_id % SIM_REPLICAS == ordinal` (C22); test covers `simulator-0`, `simulator-12`, `a-b-3`, name without suffix, empty with 1 replica, ordinal ≥ replicas; partition test: for N ∈ {1, 2, 3, 5}, ids 1..500 fall into exactly one pod.
- [ ] `Route`: test of `Cum` against `geo.Haversine`, `At(0)`, `At(Total)`, `At` in the middle of a segment (linear interpolation), `d < 0`, `d > Total`, duplicate points, heading equal to the segment bearing; exact final point added when the target is > 1 m away.
- [ ] Movement: test with fixed clock and RNG — 36 km/h for 2 s moves 20 m (±0,5 m); with `TIME_WARP=10` it moves 200 m; crosses segments; upon reaching the target it becomes `Parked` and reports `speed_kmh = 0`; jitter respects `[1-j, 1+j]`; stops do not start at < 150 m from the target.
- [ ] `Sequencer`: `seq` starts at `now_ms + 1`, strictly increasing per entity across consecutive ticks; resend after 503 has the same `seq`; a new `Sequencer` created later starts above the previous last value.
- [ ] Batch assembly: one item per active entity of the pod; JSON field names exactly as in `events.md`; `ride_id`/`phase` omitted outside a ride; passenger only stamped in `trip`; coordinates within the bbox even with noise; `heading` in [0, 360).
- [ ] OSRM client tested with `httptest.Server`: URL with `lng,lat` and the parameters `overview=full&geometries=geojson&annotations=speed`; parsing of geometry and speeds; `code != "Ok"` → `ErrNoRoute`; annotations with wrong size → route without speeds; timeout.
- [ ] Ingest client tested with `httptest.Server` responding 503, 503, 200: three requests with identical body, none overlapping; 400 discards the batch; no second batch starts before the first response.
- [ ] `SimConfig`: defaults from env vars, partial merge, bounds validation, unknown field → `400 invalid_body`; poller applies a change written by another process in ≤ 1,5 s (integration test with `valkey/valkey:8.0`, build tag `integration`).
- [ ] `paused=true` makes the engine stop sending (test with fake Ingest counts 0 requests in 3 ticks) and when unpausing the first `dt` is the nominal one.
- [ ] `active_drivers` reduced deactivates only cars without a ride; increased activates new ones with a position.
- [ ] API: `GET/PUT /v1/sim/config` and `GET /v1/sim/stats` with handler tests (fake store); Valkey down → `503 dependency_unavailable`; `last_tick_ms` is a Unix timestamp in ms.
- [ ] `SimNow` with `SIM_EPOCH_MS` from the environment: test with `TIME_WARP=1` (same as the real clock) and `TIME_WARP=10` (C23).
- [x] `cmd/simulator/main.go` with the line marked `// B12:tracker` and the variables B12 needs in scope.
- [ ] `RideTracker`, `WorldControl` and `NoopTracker` exported and documented; test with a fake tracker that calls `DriveTo` and verifies `pickup` stamp in the next batch and `Parked` + 0 km/h on arrival.
- [ ] End-to-end engine test (without real network): fake OSRM + fake Ingest, 3 ticks with fake clock → 3 POSTs, positions advance, `seq` grows.
- [x] Metrics from the table registered and visible at `/metrics`.
- [ ] `make lint` and `make test` pass.

## How to test

```bash
go test ./internal/simulator/... ./cmd/simulator/...
go test -tags integration ./internal/simulator/...      # Valkey via testcontainers

# local against the cluster (Tilt port-forwards: OSRM 5000, Ingest 18081)
kubectl -n rm-infra port-forward svc/valkey 6379:6379 &
POD_NAME=simulator-0 SIM_REPLICAS=1 SIM_DRIVERS=50 SIM_PASSENGERS=20 \
OSRM_URL=http://localhost:5000 INGEST_URL=http://localhost:18081 VALKEY_ADDR=localhost:6379 \
HTTP_ADDR=:28084 ADMIN_ADDR=:29090 go run ./cmd/simulator

curl -s localhost:28084/v1/sim/config
curl -s -X PUT localhost:28084/v1/sim/config -d '{"speed_kmh":60,"stops":true}'
curl -s localhost:28084/v1/sim/stats
curl -s localhost:29090/metrics | grep rm_sim_

# in the cluster (after I06)
curl -s localhost:18084/v1/sim/stats
kubectl -n rm scale statefulset simulator --replicas 3   # only with paused=true and SIM_REPLICAS=3 in the values
```

## Pitfalls

- **lng/lat order**: OSRM and GeoJSON use `[lng, lat]`; contracts use `{lat, lng}`. Inverting this makes cars appear in the Indian Ocean and makes the Ingest reject everything due to `outside_area`.
- **Sharding formula**: `id % N == ordinal` with ids starting at 1. Using `(id-1) % N` in one place and `id % N` in another makes either two pods send the same car (with different `seq`: the Processor discards half of the ride positions) or no pod send it.
- **Two batches in flight**: firing the POST in a goroutine and continuing the tick breaks per-entity order. Sending is synchronous in the loop.
- **Retry with a new batch**: rebuilding the batch on retry generates new `seq` (safe, but masks the problem and duplicates points). Resend the same bytes.
- **Speed reported when parking**: reporting the "configured" speed instead of the effective speed makes the geofence never count readings (`speed_kmh < 5`) and the ride never reach `auto` mode.
- **GPS noise on the passenger**: a stationary passenger "shaking" pollutes the map; noise only on the car. The noise also cannot take the point out of the bbox.
- **Old route overwriting a new target**: without `Gen`, a cruise route that arrives after `DriveTo` sends the car away from the pickup.
- **OSRM on the tick path**: calling `/route` synchronously inside the tick with 500 cars exceeds the 2 s. Use the planner.
- **High `TIME_WARP`**: with `TIME_WARP=20`, `dt` = 40 s; a car at 40 km/h travels ~450 m per tick and can "jump" the 50 m geofence if it doesn't park exactly at the target. That is why the car always stops **at** the last point of the route, and the last point is the exact target.
- **Changing `TIME_WARP` between restarts** changes the slope of `SimNow` and can make `sim_ts_ms` go backwards; document that `TIME_WARP` only changes when rides are finished.
- **Global state**: no global `rand` or `time.Now` directly in the engine; inject `Clock` and `*rand.Rand` (`math/rand/v2` with seed) for deterministic tests.
- **Valkey down**: the simulator keeps running with the last config; only the control API responds 503.

## Implementer notes

Implemented the full B11 engine in `internal/simulator` and `cmd/simulator/main.go` (16 files + package doc).

Decisions:
- Sharding: `POD_NAME` is read raw from the environment (not the hostname fallback of `config.Common`) so that an empty name with `SIM_REPLICAS=1` means ordinal 0. `Owns`/`OwnedIDs` implement `id % replicas == ordinal` (C22).
- Movement: stops, jitter (redrawn on each new route and every 30 simulated s), segment speeds (`fixed`/`osrm`, clamped to [5,110] km/h) and integration across segments live in `MoveDriver`. A car parks exactly at the ride target and reports the effective speed, 0 when parked.
- Planner: 8 workers, queue `2 x SIM_DRIVERS`, results drained at the start of each tick and discarded when `Gen` is stale. Ride-target route errors retry at 2/4/8 s and fall back to `StraightRoute` after the third failure.
- Optional prefetch of the next roaming route (< 300 m left) was left out; the task marks it optional. A new roaming destination is requested when the car reaches the end of its route, at most one request per car per tick.
- Ingest: the body is marshaled once per sub-batch, so a 503/5xx/network resend has identical bytes and therefore identical `seq`. The HTTP transport uses `otelhttp` for W3C propagation.
- Graceful shutdown: ticks stop being scheduled on SIGTERM; the in-flight send gets 5 s through a context detached from the cancellation (then canceled), and `httpx.Run` shuts the servers down within 20 s.
- `rm_sim_entities` labels a car by movement state first (`parked`, `waiting_route`, `stopped`, `roaming`) and by `pickup`/`trip` while driving to a ride target.

Post-delivery fix (2026-12-12, "passengers in the sea"):
- Spawn points are only accepted after a road snap. `Spawner` reports `OK=false` when `Nearest` fails or the snapped point is more than `maxSpawnSnapM` (100 m) from the drawn one; `Engine.applySpawn` then leaves the entity without a position and `applyLimits` draws a new point on the next tick.
- Why: the old fallback ("`Nearest` failure → use the drawn point") left every entity that spawned while OSRM was still loading at a raw random point. Cars recover by driving, but passengers are static, and their positions persist in `passengers:all` and come back on every restart: many ended up in the sea. Positions created before this fix have to be removed from Valkey once so the passengers respawn.

Deviations / not delivered:
- No automated tests: per AGENTS.md (no-tests policy) the test items of the acceptance criteria were skipped, so those boxes stay unchecked even though the production behavior is implemented. I verified the behavior locally with a temporary harness (sharding partition, Route/At, movement distances and stops, Sequencer, batch JSON, OSRM URL/parsing, Ingest 503/503/200 with identical bodies, tracker DriveTo -> pickup stamp -> Parked at 0 km/h, active_drivers scaling, SimConfig merge/validation, control API and a 3-tick engine run); the harness was not committed.
- `make test` passes (`go test ./...`, no test files) and the new packages pass `golangci-lint` with 0 issues. A full-repo `golangci-lint run` fails locally only on gofmt for pre-existing F02 files (`internal/platform/devauth`, `internal/platform/temporalx`) because the checkout uses CRLF (`core.autocrlf=true`); I did not touch those files.

Contract problems: none. `internal/contracts/api` already had `SimConfig`, `SimConfigPatch` and `SimStats`, and no `internal/platform` helper was missing, so `go.mod`/`go.sum` are unchanged and `docs/contracts/CHANGES.md` was not touched.


