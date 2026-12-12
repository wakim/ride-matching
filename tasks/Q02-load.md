---
id: Q02
title: "Load testing with k6"
track: quality
status: review
assignee: subagent-Q02
depends_on: [B01, B08]
contracts: [http-api.md, events.md, config.md, kafka.md]
---

## Context

The project promises "real scalability": HPA in Ingest and Ride API, KEDA in Processor (lag) and Worker (backlog). That can only be seen under load. This task creates **k6** scripts for two paths:

1. **GPS ingestion** (`POST /v1/locations`, B01) with batches of 500 items — exercises Ingest → `locations` → Processor and lag-based scaling.
2. **Ride requests** (`POST /v1/rides`, B08) with automated acceptance via the API — exercises Temporal, Worker, locks, fence and outbox.

The scripts run from the laptop against Tilt port-forwards (quick to use, but the port-forward is a bottleneck) or inside the cluster as a Job (real numbers).

## Objective
`k6 run loadtest/ingest.js` and `k6 run loadtest/rides.js` produce results with thresholds that pass on a laptop with the cluster up, and the documentation in the task itself says what to watch in Grafana while they run.

## Scope

**In scope**

- `loadtest/ingest.js`, `loadtest/rides.js`, common library in `loadtest/lib/`.
- Generation of valid items (`events.md`) without interfering with the simulator and matching.
- Automated acceptance of offers via API (snapshot + driver token).
- Thresholds, custom metrics, profiles (`smoke`, `load`, `stress`).
- Local execution (port-forward) and in the cluster (Job + ConfigMap in `loadtest/k8s/`).

**Out of scope**

- Dashboards (Q03). HPA/KEDA tuning (I06/I08) — only report what was observed.

## Files

```
loadtest/
  ingest.js
  rides.js
  lib/config.js        reads __ENV with defaults
  lib/geo.js           Rio bbox, hotspots, random point
  lib/auth.js          POST /v1/dev/token and token cache
  lib/items.js         LocationItem generation
  k8s/job.yaml         k6 Job (grafana/k6 image) mounting the scripts via ConfigMap
  k8s/kustomization.yaml  configMapGenerator with ingest.js, rides.js and lib/*
```

(Optional and minimal: `load-ingest` and `load-rides` targets in the root `Makefile`.)

## Specification

### 1. Common configuration (`lib/config.js`)

| `__ENV` | Default | Usage |
|---|---|---|
| `INGEST_URL` | `http://localhost:18081` | Ingest |
| `RIDEAPI_URL` | `http://localhost:18082` | Ride API |
| `PROFILE` | `smoke` | `smoke` / `load` / `stress` |
| `BATCH` | `500` | items per batch (≤ `INGEST_MAX_BATCH`) |
| `ENTITY_BASE` | `100000` | first synthetic id |
| `ENTITIES` | `20000` | number of synthetic entities |
| `SIM_DRIVERS` | `500` | real car ids (for acceptance) |
| `SIM_PASSENGERS` | `200` | real passenger ids |
| `RIDE_FLOW` | `cancel` | `cancel` (cancels after `ASSIGNED`) or `full` (lets it complete) |
| `TIME_WARP` | `1` | same value as the cluster; used in `sim_ts_ms` and in the thresholds |
| `SIM_EPOCH_MS` | `1767225600000` | epoch of the simulated clock (`config.md`, CHANGES.md C23) |

### 2. `ingest.js`

- **Synthetic entities**: `driver:<ENTITY_BASE + i>` and `passenger:<ENTITY_BASE + i>`. Ids above the seed (2000/1000) do not exist in `drivers`, so `FindCandidates` discards them by the status filter in Postgres and the simulator is not affected. Never use ids 1..2000.
- Each VU owns a disjoint range of entities (`ENTITIES / VUs`), which keeps `seq` increasing per entity without coordination: `seq = Date.now() * 1000 + contador local` (always increasing for the same entity within the VU).
- Item (`events.md`): `entity_id`, `kind`, `seq`, `lat`/`lng` inside the bbox (near a hotspot, with a small offset on each send to simulate movement), `speed_kmh` 0–60, `heading` 0–360, `sim_ts_ms = SIM_EPOCH_MS + (Date.now() − SIM_EPOCH_MS) × TIME_WARP` (contract formula, C23), `sent_at_ms = Date.now()`; **without** `ride_id`/`phase` (we do not want to trigger the Processor's ride path).
- Request: `POST {INGEST_URL}/v1/locations` with `{"items":[...BATCH]}`; checks: status 200, `accepted == BATCH`, `rejected.length == 0`. Tag `name: ingest_batch`.
- `constant-arrival-rate` scenario (batches/s):

| Profile | Batches/s | Items/s | Duration | Pre-allocated VUs |
|---|---|---|---|---|
| `smoke` | 2 | 1 000 | 1 min | 5 |
| `load` | 20 | 10 000 | 10 min | 50 |
| `stress` | `ramping-arrival-rate` 10 → 100 over 10 min | up to 50 000 | 12 min | 200 |

- Custom metrics: `items_accepted` (Counter), `items_rejected` (Counter), `batch_503` (Counter — `kafka_unavailable`), `batch_413` (Counter — `batch_too_large`/`body_too_large`, should not occur with `BATCH ≤ INGEST_MAX_BATCH`).
- Thresholds (`load`):
  - `http_req_failed{name:ingest_batch} < 0.01`
  - `http_req_duration{name:ingest_batch}`: `p(95) < 300`, `p(99) < 800` (ms)
  - `items_rejected` count `< 1`
  - `checks > 0.99`
- `stress` has no latency thresholds (the goal is to find the knee); record the batch/s at which p95 exceeds 1 s.

### 3. `rides.js`

Two simultaneous scenarios:

- **`requesters`** (`ramping-arrival-rate`): each iteration
  1. chooses a random `passenger_id` in 1..`SIM_PASSENGERS` (they may repeat; requests from the same passenger are allowed by the API) and a random `pickup` near a hotspot (radius 1,5 km), `dest` 1–4 km away;
  2. `POST /v1/rides` with `ops` token and `Idempotency-Key = uuidv4()` (`k6/crypto` or `https://jslib.k6.io/k6-utils/1.4.0/index.js`); check `201`. k6 VUs do not share memory, so the `requester` does not pass the `ride_id` along: the `acceptor` discovers rides from the snapshot and measures times from the `created_at` of the `RideView`.
  3. Tag `name: create_ride`.
- **`acceptor`** (1 VU, `constant-vus`, loop every 250 ms):
  1. `GET /v1/rides?status=active` with `ops` token;
  2. for each pending `OfferView` (`id = <ride_id>:<seq>`, C01) whose `id` has not yet been answered by this VU: get the `driver_id` token (cache by `driver_id`, `POST /v1/dev/token {"role":"driver","id":N}`), `POST /v1/offers/{encodeURIComponent(id)}/accept`; check `200` **or** `409 offer_not_current` / `offer_lost` (counted separately); tag `name: accept`;
  3. `RIDE_FLOW=cancel`: for `ASSIGNED` rides, `POST /v1/rides/{id}/cancel {"reason":"k6"}` (frees the driver for the next request; measures matching throughput without exhausting the fleet). `RIDE_FLOW=full`: `ARRIVED` rides receive `POST /start`, and the simulator completes the rest.
  4. Metrics: `time_to_offer` (Trend: first time the offer appears − `created_at`; the ride stays `REQUESTED` until the first offer and then becomes `MATCHING`, C10), `time_to_assigned` (Trend: `ASSIGNED` seen − `created_at`), `rides_no_driver` (Counter: `NO_DRIVER` does not appear in the active snapshot, so count rides that disappear from the snapshot without having been seen as `ASSIGNED` and confirm with `GET /v1/rides/{id}`), `accept_conflicts` (Counter by code: `offer_not_current`, `offer_lost`), `dependency_unavailable` (Counter of `503 dependency_unavailable` on any route, C19).

Profiles:

| Profile | Requests/s | Duration | Fleet (`active_drivers`) |
|---|---|---|---|
| `smoke` | 0,2 | 2 min | 500 |
| `load` | 1 → 3 | 10 min | 500 |
| `stress` | 1 → 10 | 10 min | 500 |

Thresholds (`load`):

- `http_req_duration{name:create_ride}`: `p(95) < 500`
- `http_req_duration{name:accept}`: `p(95) < 1500` (the Update waits for the `ConfirmRide`)
- `http_req_failed{name:create_ride} < 0.01`
- `time_to_assigned`: `p(95) < 5000` with `TIME_WARP=1` (scales with the offer timeout, the acceptor interval and the `RoundBackoff` of 3 s / `TIME_WARP` when a round has no candidates, C09)
- `checks > 0.98`

`setup()`: obtains the `ops` token (`POST /v1/dev/token` → 404 = `DEV_MODE` off: abort), checks `GET /v1/rides?status=active` (aborts on `401 unauthorized`/`403 forbidden`).
`teardown()`: cancels rides still active created by the test (identified by `passenger_id`/time window; acceptable to cancel all active ones if the environment is test-only — document at the top of the script).

### 4. Execution

Local (Tilt port-forwards):

```bash
k6 run -e PROFILE=smoke loadtest/ingest.js
k6 run -e PROFILE=load  loadtest/ingest.js
k6 run -e PROFILE=load  loadtest/rides.js
# without k6 installed
docker run --rm -i -v "$PWD/loadtest:/scripts" grafana/k6 run -e INGEST_URL=http://host.docker.internal:18081 /scripts/ingest.js
```

In the cluster (recommended for `load`/`stress`; avoids the `kubectl port-forward` bottleneck):

```bash
kubectl -n rm apply -k loadtest/k8s
kubectl -n rm logs -f job/k6
kubectl -n rm delete -k loadtest/k8s
```

The Job uses `INGEST_URL=http://ingest.rm.svc:8080`, `RIDEAPI_URL=http://rideapi.rm.svc:8080`, `PROFILE` and the script via a variable (`SCRIPT=ingest.js`), with `resources.limits.cpu: 2`.

Optional: send k6 metrics to Prometheus with `-o experimental-prometheus-rw` and `K6_PROMETHEUS_RW_SERVER_URL` (requires the remote-write receiver enabled by I07).

### 5. Reference targets (laptop, 8 cores / 16–32 GB, kind)

| Path | Target | Watch |
|---|---|---|
| Ingest via port-forward | ≥ 5 000 items/s with p95 < 300 ms | the port-forward is usually the bottleneck before Ingest |
| Ingest in the cluster | ≥ 10 000 items/s sustained (`load` profile); knee between 20 000 and 50 000 | Ingest HPA scaling up due to CPU; `processor` group lag rising and KEDA scaling the Processor (`lagThreshold 1000`) up to 12; lag returns to ~0 in < 1 min after the load |
| Ride requests | 3 requests/s sustained with 500 cars, `time_to_assigned` p95 < 5 s | worker KEDA on task queue backlog (target 20, max. 6, `config.md`); `rm_worker_lock_denied_total`, `rm_worker_reserve_total{result}` and `rm_worker_fence_lost_total`; `rm_relay_pending_rows` near 0 |

The actual numbers go in "Implementer notes" (machine, profile, result, observed bottleneck).

## Metrics and logs

Custom k6 metrics: `items_accepted`, `items_rejected`, `batch_503`, `batch_413`, `time_to_offer`, `time_to_assigned`, `rides_no_driver`, `accept_conflicts{code}`, `dependency_unavailable`. Final summary with `handleSummary` writing `loadtest/out/<script>-<perfil>.json` (folder ignored by git).

## Acceptance criteria

- [x] `ingest.js` with `smoke`/`load`/`stress` profiles, synthetic entities outside the seed range, `seq` increasing per entity, checks and thresholds from §2.
- [x] `rides.js` with `requesters` + `acceptor`, acceptance with the offer's driver token, `RIDE_FLOW` `cancel`/`full`, metrics and thresholds from §3.
- [ ] `setup`/`teardown` leave the environment with no active rides created by the test. (Implemented; needs a cluster to verify.)
- [ ] `loadtest/k8s` applies a working Job in the `rm` namespace. (Manifests render locally; applying needs a cluster.)
- [ ] `smoke` of both scripts passes against the cluster (record summarized output in the notes).
- [ ] `load` of the ingest run on the cluster with the result and HPA/KEDA observations noted.
- [ ] During `ingest.js`, no synthetic car appears as a candidate (verify: no `DriverOffered` with `driver_id >= ENTITY_BASE`).

## How to test

```bash
k6 run -e PROFILE=smoke loadtest/ingest.js
k6 run -e PROFILE=smoke loadtest/rides.js
k6 inspect loadtest/ingest.js     # validates syntax/options
```

## Pitfalls

- **Real IDs in synthetic items**: moving `driver:42` in GEO with k6 messes up matching and the geofence of real rides. Use IDs ≥ `ENTITY_BASE`.
- **`seq` shared between VUs**: two VUs sending the same entity break the order; use disjoint ranges per VU.
- **Items outside the bbox**: Ingest rejects them (`outside_area`); the rejected-items threshold catches it.
- **Port-forward as a bottleneck**: low numbers on the laptop may come from `kubectl port-forward`, not from the service. Compare with the Job on the cluster.
- **Slow acceptor**: with 1 VU and many requests, offers expire before acceptance and the test measures the acceptor. Monitor `accept_conflicts{code="offer_not_current"}`; if it grows, increase the frequency or use 2 VUs with partitioning by `driver_id % 2`.
- **Fleet exhausted**: in `RIDE_FLOW=full`, cars stay busy for minutes; with 3 requests/s the fleet of 500 runs out. Use `cancel` to measure matching.
- **`TIME_WARP`**: with `TIME_WARP=10` the offer lasts 1 s; the acceptor at 250 ms still catches most, but adjust thresholds. Pass the same cluster `TIME_WARP` to k6 so `sim_ts_ms` follows the contract formula.
- **Active debug pause** (W03/Q01): freezes all cluster reservations for up to 60 s (C05); do not run load alongside it.

## Implementer notes

Decisions:

- `lib/config.js` is the only reader of `__ENV`; it validates `PROFILE`, `RIDE_FLOW`, `TIME_WARP`,
  `BATCH`, `ENTITIES` and `ENTITY_BASE` at init time so a bad invocation aborts before any load.
- `lib/items.js` splits the synthetic id space by the profile's **maxVUs** (not by the current VU
  count), so even a `ramping-arrival-rate` that scales past `preAllocatedVUs` can never give the same
  entity to two VUs. Even slots are `driver:<base+idx>`, odd slots are `passenger:<base+idx>`;
  `seq = Date.now() * 1000 + per-entity counter`, strictly increasing per entity.
- `ingest.js`: `stress` ramps 10 -> 100 batches/s over 10 min and then holds 100 for 2 min (12 min
  total) to observe the knee; thresholds exist only for `load` (and none for `stress`, per §2).
- `rides.js`: the arrival-rate executors only accept integer rates, so `smoke` (0,2 requests/s) uses
  `timeUnit: '10s'` with 2 iterations per unit instead of a fractional rate (k6 v2.4.0 rejects 0.2).
  The `acceptor` is a single `constant-vus` VU looping every 250 ms, with per-VU state (offers already
  answered, rides seen, cancels/starts already sent).
- `time_to_assigned` threshold is `5000 / TIME_WARP` ms, as the task says it scales with the
  configured warp.
- `teardown()` cancels **all** active rides: VU state cannot be shared back to it. This is only
  acceptable in a test-only cluster (allowed by the task) and is documented at the top of the script.
- `handleSummary` writes `loadtest/out/<script>-<profile>.json` and a compact text summary to stdout.
  `loadtest/out/.gitignore` ignores the JSON files (the folder must exist for the write).
- `loadtest/k8s`: `job.yaml` uses `grafana/k6:2.4.0`, `SCRIPT`/`PROFILE` env vars, the internal service
  URLs and `resources.limits.cpu: 2`; `workingDir: /` plus an emptyDir at `/loadtest/out` because the
  ConfigMap volume is read-only. The Makefile gained only the optional `load-ingest`/`load-rides`
  targets (`PROFILE ?= smoke`).

Verification performed (no shared infra):

- `node --check` on every script (copied to `.mjs`), and an invariant harness in Node for the
  generator: 20 000 entities over 50 VUs, disjoint ranges, strictly increasing `seq`, always inside
  the Rio bbox, no `ride_id`/`phase`, 500 items per batch.
- k6 v2.4.0 (official Windows release, downloaded to a temp dir, not committed): `k6 inspect` passes
  for `smoke`/`load`/`stress` of both scripts and for `RIDE_FLOW=full`. It caught the fractional
  `target: 0.2` problem of the smoke profile, fixed with `timeUnit: '10s'`.
- A mock Ride API / Ingest (Node, temp dir) was used for a runtime smoke without a cluster: ingest
  recorded 6 000 `items_accepted` with `checks` rate 1; the rides acceptor produced `time_to_offer`,
  `time_to_assigned`, `rides_no_driver` and `accept_conflicts{code=offer_not_current}` with
  `checks` rate 1 in both `RIDE_FLOW` modes.
- `kubectl kustomize --load-restrictor=LoadRestrictionsNone loadtest/k8s` renders the hashed
  ConfigMap and the Job (kubectl v1.37.4, Kustomize v5.8.1).
- `go build ./...` still passes; no Go file was touched.

Deviations and open items:

- `kubectl apply -k loadtest/k8s` alone fails: Kustomize refuses to read the scripts one level
  above the kustomization root ("security; file is not in or below ..."). The working command is
  `kubectl kustomize --load-restrictor=LoadRestrictionsNone loadtest/k8s | kubectl -n rm apply -f -`
  (also documented at the top of `kustomization.yaml`). Keeping the scripts in `loadtest/` and the
  kustomization in `loadtest/k8s/` as the task requires makes this restriction unavoidable.
- Pending, require a cluster and were not run: applying the Job; `smoke` of both scripts; `load` of
  `ingest.js` with HPA/KEDA observations; confirming that no `DriverOffered` has
  `driver_id >= ENTITY_BASE`; verifying `setup`/`teardown` leave no active rides.
- No automated Go tests were added (out of scope per AGENTS.md); the k6 scripts are the deliverable.

