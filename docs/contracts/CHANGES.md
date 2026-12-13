# Changes to the contracts

Record of the decisions made after the first version of the contracts. Each item is already applied in the indicated contract; this file exists for anyone who wrote or read a task before the change.

## Round 2 (gaps identified while detailing the tasks)

| # | Decision | Contracts |
|---|---|---|
| C01 | **Offer ID** becomes `<ride_id>:<seq>`, with `seq` sequential per ride (1, 2, 3…), independent of the search round. `offers` gains the `seq` column and `UNIQUE (ride_id, seq)`; `round` still exists (it only chooses the radius). | database, events, temporal |
| C02 | `FindCandidates` returns `DistanceM`; `ReserveDriver` receives `{RideID, DriverID, Round, Seq, ExpiresAt, DistanceM}` and uses that value in `DriverOffered.distance_m`. | temporal, events |
| C03 | Substates of `MATCHING`: `SEARCHING`, `OFFERING`, `CONFIRMING`, `EXPIRING`. The `answer-offer` validator requires `Sub == OFFERING` **and** no cancellation requested. The loop changes to `EXPIRING` synchronously before calling `ExpireOffer`. | temporal |
| C04 | `LOST` result (lost fence in `ConfirmRide`): the workflow calls `ExpireOffer` to mark the offer `EXPIRED` (the driver release affects 0 rows, which is expected). | temporal |
| C05 | **Debug pause** becomes global: `POST /debug/pause {"seconds": 35}` writes `debug:pause_until_ms` to Valkey; every worker pod checks that key. The pause point is **inside `ReserveDriver`, after acquiring the lock and before the `UPDATE` in Postgres**. `ReserveDriver` has `StartToCloseTimeout 60s`. Default 35 s (> `LOCK_TTL_MS` of 30 s), maximum 60 s. Demonstrates that the lock expires, another ride reserves through Postgres, and the delayed write receives `ErrDriverTaken`. | temporal, valkey, http-api |
| C06 | `RideState` (Query) no longer has `Version`. | temporal |
| C07 | Non-retryable activity error `ErrInvalidState` for impossible transitions in the database. | temporal |
| C08 | The `complete` handler responds after `CompleteRide` (status `COMPLETED` and fare recorded). `ChargePayment` runs in the workflow's main body, afterwards. | temporal |
| C09 | No candidates in a round: the workflow waits `RoundBackoff = 3 s / TIME_WARP` before the next one. | temporal |
| C10 | `rides.status` remains `REQUESTED` until the first offer; `ReserveDriver` changes it to `MATCHING`. | database, temporal |
| C11 | Ride mode goes through the workflow: `PUT /v1/rides/{id}/mode` sends the `set-mode` Update; the `SetMode` activity writes `rides.mode`, `ride:{id}:mode` to Valkey, and the `RideModeChanged` event. The Ride API no longer writes to `rides`. | http-api, temporal, events, database |
| C12 | Optional fields are **omitted** when absent (`omitempty`), never `null`. | events, http-api |
| C13 | Outbox gains `traceparent text NULL`; the envelope's `occurred_at` = `outbox.created_at`. | database, events |
| C14 | The Processor only runs ride logic for `kind = driver`. Passenger positions with `ride_id` feed only GEO. | events, valkey |
| C15 | `apply_trip_position.lua`: the order of checks is missing hash → old `seq` → phase. An item with a phase earlier than the hash's (`pickup` when the hash is in `trip`) returns `-1`. Initialization clears `last_*`. | valkey |
| C16 | Processor upon the Update response: success or `invalid_state` → marks `*_acked`; nonexistent workflow (`NotFound`) → marks `*_acked` and logs; `too_far` → does not mark, tries again at the next position; `manual` mode → neither sends nor marks. Other errors: retry with backoff before committing the offset. Update wait: `WaitForStage: Completed`. | valkey, temporal |
| C17 | Manual `complete` without `trip:{ride_id}`: the Ride API uses `haversine(pickup, dest)` and the ride's `updated_at` in `IN_PROGRESS` until now × `TIME_WARP`. | http-api |
| C18 | Ingest rejection codes: `invalid_entity_id`, `kind_mismatch`, `outside_area`, `invalid_seq`, `invalid_speed`, `invalid_heading`, `invalid_phase`, `ride_id_without_phase`. Batch or body too large: `413 batch_too_large` / `413 body_too_large`. | http-api, events |
| C19 | Generic HTTP errors: `401 unauthorized`, `403 forbidden`, `400 invalid_query`, `503 dependency_unavailable`; `complete` gains `409 no_position`. | http-api |
| C20 | **Gateway becomes a StatefulSet** (`gateway-0`, `gateway-1`), so that the consumer group `gateway-<POD_NAME>` is reused on restart. `POD_NAME` (Downward API) is injected into all pods. `GATEWAY_ALLOWED_ORIGINS` (default `*` with `DEV_MODE`). | config, kafka, http-api |
| C21 | The `positions` message uses `id` = full `entity_id` and gains `removed: [entity_id]` for entities without a position for more than 30 s. | http-api |
| C22 | Simulator sharding: a car belongs to the pod if `driver_id % SIM_REPLICAS == ordinal`; a passenger if `passenger_id % SIM_REPLICAS == ordinal`. | config |
| C23 | `sim_ts_ms = SIM_EPOCH_MS + (now_ms − SIM_EPOCH_MS) × TIME_WARP`, with `SIM_EPOCH_MS = 1767225600000` (2026-01-01 UTC). It never goes back on restart and is the same across pods. | config, events |
| C24 | `/v1/sim/stats`: `last_tick_ms` is a Unix timestamp in ms; each call is served by one pod; the dashboard aggregates. `TIME_WARP` is env only (the dashboard displays it, does not change it). | http-api |
| C25 | Infrastructure numbers: headless service `simulator-headless`; processor KEDA with `lagThreshold 1000`, max. 12; worker KEDA with backlog target 20, max. 6; Postgres port-forward 15432; reading Kafka from the host via `kubectl exec … rpk`. `migrate` is a Job with `PG_DSN`. OSRM stays in namespace `rm`. | config |
| C26 | Owners of unowned pending items: `metrics-server` → I08; `make chaos-*` → Q01; Dockerfile and dashboard `/healthz` → W01; `.dockerignore` → F01. B03 and B12 may change **one marked line** in the service's `main.go` (B02 and B11 leave the marker). | TODO |

## Round 3 (when aligning the tasks)

| # | Decision | Contracts |
|---|---|---|
| C27 | Pause demonstration: since the pause is global, A and B freeze at the same point; at the end, exactly one wins via Postgres (either one) and the fence increments once. Tests verify the invariant, not the winner. | temporal |
| C28 | `set-mode` with an invalid value is rejected with `invalid_mode` (the Ride API validates beforehand and responds 400). | temporal |
| C29 | `OfferView` gains `seq`. | http-api |
| C30 | `RoundBackoff` is not applied after the last round; `MarkNoDriver` comes next. | temporal |
| C31 | `ride:{id}:mode` is written by the `SetMode` activity (worker); JSON examples omit absent fields instead of `null`. | valkey, http-api |

## Round 4 (version alignment)

| # | Decision | Contracts |
|---|---|---|
| C32 | Valkey runtime moves from 8 to **9.2** (`valkey/valkey:9.2.2`), and the Prometheus sidecar to `redis_exporter v1.99.0`. Keys, types, TTLs and Lua scripts are unchanged; integration-test images should use the same 9.2 line. | valkey |

## Round 5 (panel ride-request UX)

| # | Decision | Contracts |
|---|---|---|
| C33 | The panel gains `OSRM_URL` (default `http://osrm.rm.svc:5000`) to preview the route of a ride request. It only calls OSRM's read-only `GET /route/v1/driving`; no new OSRM contract. | config |

## Round 6 (runtime time warp)

| # | Decision | Contracts |
|---|---|---|
| C34 | **Runtime time warp**: `SimConfig` gains `time_warp` (integer [1, 60], default `TIME_WARP`). The simulated clock is monotonic: a change re-anchors `sim_ts_ms` at its current value and it advances at the new warp (the C23 formula holds between changes). The Ride API reads `sim:config` at ride creation and divides `Timing` by the current warp; rides in flight keep theirs. C24's "env only" is superseded for the simulator and the Ride API; the panel now edits it. | http-api, config, events, temporal, valkey |

## Round 7 (fault injection)

| # | Decision | Contracts |
|---|---|---|
| C35 | **Dev fault injection**: the Ride API exposes `GET/POST/DELETE /v1/dev/faults` under `DEV_MODE` (ops only) backed by a runtime registry (`pg_latency`, `valkey_latency`, `kafka_pause`, `http_error`), with `rm_faults_active{kind}` and `rm_faults_injected_total{kind}`. Entries carry a TTL and only affect the Ride API pod; the `make chaos-*` commands are unchanged. | http-api, config |
