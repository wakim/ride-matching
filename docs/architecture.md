# Architecture

Text version of the [interactive diagram](architecture.html). The exact formats (payloads, keys, tables) are in [contracts/](contracts/); this document explains the design and the why.

## Overview

```
                         ┌──────────────────────── Cluster Kubernetes (kind) ────────────────────────┐
 GPS Simulator ──GPS──► Location Ingest ──► [locations] ──► Location Processor ──► Valkey (GEO, trips)
 (StatefulSet)  ◄route─ OSRM (Rio)              │                   │ arrived/complete (Update)
      ▲                                         │                   ▼
      │ reads ride-events                       │              Temporal ◄──poll── Ride Worker ──► Postgres
      │                                         │                   ▲               │ lock           │ outbox
 Panel ──request/accept──► Ride API ──start/Updates──┘               │           Valkey          Outbox Relay
 (browser)   ◄──WS── Realtime Gateway ◄── [locations] + [ride-events] ◄──────────────────────────────┘
```

The rule that organizes everything:

- **Commands** (request a ride, accept, arrive, start, finish, cancel) go **straight to Temporal** through the Ride API or the Location Processor. They need a synchronous response and validation against the current state of the ride.
- **Facts** (position received, offer made, driver assigned…) go through **Kafka**. They have high volume or multiple consumers.
- **Postgres decides**, **Valkey accelerates**, **Temporal remembers**.

## Components

| Service | k8s type | Responsibility | Scale |
|---|---|---|---|
| `simulator` | StatefulSet | Moves cars and passengers through the streets of Rio, sends positions to Ingest, follows `ride-events` to know where to drive | replicas (sharding `driver_id % N`) |
| `osrm` | Deployment | Routes and "nearest" over the Rio OSM graph | fixed |
| `ingest` | Deployment | Receives batches of positions, validates, produces to `locations` | HPA (CPU) |
| `processor` | Deployment | Consumes `locations`: GEO of drivers/passengers, `last_seen`, distance and geofence of rides; sends `arrived`/`complete` Updates | KEDA (lag), max. 12 |
| `rideapi` | Deployment | Panel HTTP API: starts workflows, sends Updates, read snapshots, dev tokens | HPA (CPU) |
| `worker` | Deployment | Temporal worker: `RideWorkflow` and activities (Valkey, Postgres, outbox) | KEDA (task queue backlog) |
| `relay` | Deployment (2 replicas) | Reads the outbox and publishes to `ride-events`; a single leader via Postgres advisory lock | fixed |
| `gateway` | StatefulSet (2 replicas) | WebSocket for the panel; each pod consumes `locations` and `ride-events` with its own consumer group | fixed |
| `panel` | Deployment | TanStack Start: map, offers, rides, simulator controls | fixed |
| Infra | Helm | Redpanda, Valkey, Postgres, Temporal, KEDA, kube-prometheus-stack, Tempo, OTel Collector, Loki, Alloy | — |

## Flows

### 1. GPS position

1. On each tick (2 real seconds), each simulator pod sends **one batch** with the position of all its cars and passengers to `POST /v1/locations` and waits for the response before the next batch. Each item carries `seq` (increasing per entity), `sim_ts_ms`, `speed_kmh` and, if the car is on a ride, `ride_id` and `phase`.
2. Ingest validates and produces each item to `locations` with key `entity_id` (`driver:42`, `passenger:7`), and only responds after the Kafka ack. Since batches are sequential per pod and each entity belongs to a single pod, the order per entity is preserved.
3. The Location Processor (consumer group `processor`):
   - `GEOADD drivers:all` or `passengers:all` and `ZADD drivers:last_seen`;
   - if the item is from a driver and has `ride_id`, it runs the Lua script `apply_trip_position` (discards an old `seq`, adds distance in the `trip` phase, counts readings in the geofence) and, upon confirming the geofence, sends the `arrived` or `complete` Update to the workflow (`auto` mode).
4. Each Gateway pod consumes `locations` with its own consumer group, keeps the last position per entity and sends to the panel, at most once per second, only what is in the viewport.

### 2. Ride request and matching

1. In the panel you choose a passenger and a destination; the panel calls `POST /v1/rides` with `Idempotency-Key`.
2. The Ride API derives `ride_id = UUIDv5(namespace, Idempotency-Key)` and starts `RideWorkflow` with `WorkflowID = ride-{ride_id}` and `WorkflowIDReusePolicy = REJECT_DUPLICATE`. `AlreadyStarted` is success (retry). It responds `201 {ride_id}`.
3. The workflow runs `CreateRide` (upsert of the ride + `RideCreated` in the outbox) and enters the round loop:
   - `FindCandidates`: `GEOSEARCH drivers:all` within the round radius, filters by `status = AVAILABLE` in Postgres and recent `last_seen`, excludes those already tried;
   - `ReserveDriver` for the first candidate: lock in Valkey (optimization) + `UPDATE … fence = fence + 1 … RETURNING fence` in Postgres (decision) + offer + `DriverOffered` in the outbox, in one transaction;
   - waits up to 10 s for an `answer-offer` Update; no response, `ExpireOffer`; refusal, `RejectOffer`; tries the next one.
4. A round with no candidates waits 3 s / `TIME_WARP`. After `max_rounds` unsuccessful rounds: `MarkNoDriver`.

### 3. Accept (you in the driver role)

1. The panel shows the offer (coming from `DriverOffered` through the Gateway) with a countdown to `expires_at`.
2. Accepting calls `POST /v1/offers/{offer_id}/accept` with that driver's dev token. The Ride API checks `token.driver_id == offer.driver_id` and sends the `answer-offer` Update with `UpdateID = offer_id`.
3. The validator (no I/O) requires that the offer be the current one and the state `OFFERING`. The handler changes the state to `CONFIRMING` **before** calling any activity; the offer timer only expires if the state is still `OFFERING`.
4. `ConfirmRide` writes ride `ASSIGNED` and driver `ON_TRIP` with `WHERE fence = $t AND offer_ride = $r`, plus `DriverAssigned` in the outbox. The Update responds `ASSIGNED`.

### 4. Ride cycle

1. The simulator receives `DriverAssigned` and takes the car to the pickup point (`phase = pickup`).
2. Geofence (50 m, `speed_kmh < 5` in 2 readings) → `arrived` Update with the position; the validator checks the distance (no I/O).
3. You click Start → `start` Update → `TripStarted`; the simulator takes car and passenger to the destination (`phase = trip`) and the Processor adds up the distance with `sim_ts_ms`.
4. Geofence at the destination → `complete {dist_m, dur_s}` Update → `ReleaseDriver`, `CompleteRide` (fare + `TripCompleted`) and, after the response, `ChargePayment` (mock).
5. `manual` mode (per ride): the Processor does not send Updates; you click Arrived/Finish and the Ride API attaches the last position (`GEOPOS`) and the accumulated distance (`trip:{ride}`).

### 5. Real time

The Relay publishes each outbox event to `ride-events` (key `ride_id`, header `event_id`). Each Gateway pod consumes with its own group and forwards to the panel. On (re)connect, the panel opens the WebSocket **before** fetching the snapshot (`GET /v1/rides?status=active`) and discards events with a `version` lower than or equal to the snapshot's.

## Observability

- **Metrics**: every service exposes `/metrics` on the admin port (`rm_*` prefix, label `service`); Prometheus scrapes it plus Redpanda, Valkey, Temporal, the Collector, node-exporter and kube-state-metrics. Grafana is the UI.
- **Traces**: services export OTLP to the OTel Collector, which forwards to Tempo. `traceparent` crosses HTTP (W3C) and Kafka headers, so one ride can be followed across services.
- **Logs**: services write JSON to stdout (`service`, `trace_id`, `ride_id`, `driver_id`). Alloy tails the pod logs and ships them to Loki; Grafana queries them with LogQL and correlates with Tempo by `trace_id`.

## Anti double-match

| Layer | Mechanism | Guarantees |
|---|---|---|
| Idempotency | `WorkflowID = ride-{ride_id}`, `REJECT_DUPLICATE`, deterministic `UpdateID` | retries do not create duplicate rides or accepts |
| Lock in Valkey | `SET lock:driver:{id} {ride_id} NX PX 30000`, release via Lua with owner | avoids useless contention; it is **not** the guarantee |
| Fence in Postgres | `UPDATE drivers SET status='OFFERED', fence=fence+1, offer_ride=$r WHERE id=$d AND status='AVAILABLE' RETURNING fence` | only one wins; the token is born in the database that decides |
| Conditional writes | confirm, release, expire: `WHERE fence=$t AND offer_ride=$r` | a late write from another ownership affects 0 rows |

## Mandatory edge cases

- Cancel with an accept in flight: both Updates go through the same workflow; the first to change the state wins.
- Cancel in `ASSIGNED`/`ARRIVED`: compensation `ReleaseDriver` + `RideCancelled`.
- Car with no position for more than 30 s: ignored by `FindCandidates`.
- `ChargePayment` fails: the driver has already been released; payment retrying, idempotent by `ride_id`.
- Relay goes down after publishing and before marking: it republishes; consumers deduplicate by `event_id`.
- Two Relays: impossible, only the owner of `pg_try_advisory_lock` in a dedicated session publishes.
- Valkey restarts: it loses locks, GEO and trips; the fence remains in Postgres; the GEO is rebuilt in 2 s; trips are recreated at the next position (the partial distance lost is acceptable and recorded in a metric).

## Simulated time

`TIME_WARP` (default 1, integer 1–60) speeds up the simulator: each 2 real-second tick advances `2 s × TIME_WARP` on the simulated clock. It is the boot default; the panel changes it at runtime through `SimConfig.time_warp` (`sim:config`, applied by every pod within 1 s). The simulated clock is monotonic: a change re-anchors it at the current `sim_ts_ms` instead of going backwards. Ride speed and duration use `sim_ts_ms`. Temporal timers are real: the workflow timeouts are divided by the `TIME_WARP` in effect when the ride is created (the Ride API reads `sim:config`); rides already in flight keep their `Timing`.
