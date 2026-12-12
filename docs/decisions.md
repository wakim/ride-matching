# Architecture decisions

Short format: decision, reason, consequence. Changing a decision requires updating this file and the affected contracts in the same PR.

### ADR-01 Commands go directly to Temporal; facts go through Kafka
- **Reason:** commands need a synchronous response and validation against current state (Temporal Update with validator). Facts have high volume or multiple consumers.
- **Consequence:** there are only two domain topics: `locations` and `ride-events`. There is no orders topic.

### ADR-02 Postgres is the arbiter of double-match; the lock in Valkey is an optimization
- **Reason:** `INCR` in Valkey is not a safe source of fencing token (asynchronous replication, restart resets it). The token originates in `UPDATE … fence = fence + 1 RETURNING fence`.
- **Consequence:** every write to the driver after the reservation uses `WHERE fence = $t AND offer_ride = $r`. If Valkey goes down, the system becomes slower, never incorrect.

### ADR-03 One `RideWorkflow` per ride, from request to payment
- **Reason:** durable timers, retries, and a state machine without infrastructure code.
- **Consequence:** the workflow only decides; all I/O stays in idempotent activities. `WorkflowID = ride-{ride_id}` with `REJECT_DUPLICATE`.

### ADR-04 Transactional outbox + Relay with advisory lock
- **Reason:** avoid dual writes (Postgres and Kafka). An advisory lock in a dedicated session provides a single leader without depending on Valkey.
- **Consequence:** at-least-once publication; consumers deduplicate by `event_id`. The Relay reads `published_at IS NULL`, never by id watermark.

### ADR-05 Positions carry `ride_id`, `phase`, `seq`, and `sim_ts_ms`
- **Reason:** there is no ordering between `locations` and `ride-events`. With the ride and phase stamped on the position itself, the Processor does not depend on the other topic.
- **Consequence:** the simulator needs to know each car's phase (it follows `ride-events`). The Processor fetches the ride target from Postgres on first use and stores it in `trip:{ride_id}`.

### ADR-06 Single Location Processor (GEO + geofence)
- **Reason:** same topic, same storage, same scaling metric.
- **Consequence:** one service, one consumer group. Slow ride logic would delay GEO; acceptable at the project's volume.

### ADR-07 Gateway with a consumer group per pod, without pub/sub
- **Reason:** with 2 pods and one operator, each pod reading everything is cheap and eliminates a hop.
- **Consequence:** it does not scale to dozens of pods; documented as a known limit.

### ADR-08 No driver app; the dashboard acts on behalf of the driver with a dev token
- **Reason:** focus on the backend. The API is the same one a real app would use.
- **Consequence:** `DEV_MODE=true` enables `POST /v1/dev/token`. The Ride API always checks `token.driver_id` against the offer.

### ADR-09 Simulator in the cluster, real OSRM routes, sharding by `driver_id % N`
- **Reason:** realistic load and movement; the simulator scales like any service.
- **Consequence:** change replicas with the simulation paused. Post-restart recovery via `GEOPOS drivers:all` and `GET /v1/rides?status=active`.

### ADR-10 Integration tests with testcontainers; cluster only for E2E
- **Reason:** allow backend tasks to proceed in parallel without waiting for the cluster infrastructure.
- **Consequence:** each service has tests that bring up Redpanda, Valkey, and Postgres in containers; Temporal uses `testsuite` (unit) or the dev server (integration).

### ADR-11 Logs in Loki, collected from stdout by Alloy
- **Reason:** logs are already structured JSON on stdout (`service`, `trace_id`, `ride_id`, `driver_id`). Tailing them keeps the application unchanged and lets Grafana correlate logs with Tempo traces by `trace_id`.
- **Consequence:** Loki runs in `rm-obs` with 24h retention and no PVC (logs are lost if the pod restarts); only low-cardinality fields (namespace, pod, container, service, level) are labels, the rest is parsed from the line with `| json`. `kubectl logs` remains the fallback.
