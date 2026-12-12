---
id: B08
title: Ride API
track: backend
status: review
assignee: subagent-B08
depends_on: [F02]
contracts: [http-api.md, temporal.md, database.md, valkey.md, config.md, events.md]
---

## Context

The Ride API is the system's **command** port (ADR-01): the dashboard (and, in theory, real apps) requests rides, accepts/declines offers on behalf of the driver (ADR-08), marks arrival/start/end in manual mode, cancels, and changes the ride mode (Update `set-mode`). Each command becomes a start of `RideWorkflow` or a synchronous Update in Temporal; the HTTP response reflects the result of the workflow handler. It also serves the read **snapshot** (`GET /v1/rides?status=active`) that the dashboard and simulator use when (re)connecting, and issues dev tokens.

This task runs in parallel with the workflow (B04): the tests use a fake Temporal client and, in integration, a fake workflow registered with the same name and the same Updates.

## Objective
Deliver `cmd/rideapi` + `internal/rideapi` implementing exactly the routes from `http-api.md#ride-api-rideapi-base-v1`, with `ride_id = UUIDv5(RIDE_ID_NAMESPACE, Idempotency-Key)`, idempotent start, Updates with the UpdateIDs from `temporal.md`, mapping of validator rejections to `409 <code>`, authorization via dev token, and a consistent snapshot.

## Scope

**In scope**
- HTTP server on `HTTP_ADDR` (`:8080`), admin on `ADMIN_ADDR` (`:9090`).
- Routes `/v1/rides…`, `/v1/offers…`, `/v1/dev/token`.
- Reads from Postgres (snapshot, ride view, offer, authorization) and Valkey (`GEOPOS`, `trip:{ride_id}`). **No writes** to Postgres or Valkey: `rides.mode` and `ride:{ride_id}:mode` are written by the worker's `SetMode` activity, triggered by the `set-mode` Update (CHANGES.md C11).
- Unit tests (fakes) and integration tests (Postgres, Valkey, Temporal dev server).

**Out of scope**
- Workflow (B04), activities (B05/B06).
- Deploy (I06). Gateway/WebSocket (B10).

## Files

Only `cmd/rideapi/**` and `internal/rideapi/**`:

| File | Content |
|---|---|
| `cmd/rideapi/main.go` | config, dependencies, servers, shutdown |
| `internal/rideapi/server.go` | `Server`, `New(deps)`, `Handler()` (mux with the routes), metrics/log/trace middleware |
| `internal/rideapi/auth.go` | JWT middleware (devauth), `requireRole` |
| `internal/rideapi/rides.go` | `POST /v1/rides`, `GET /v1/rides`, `GET /v1/rides/{id}`, `PUT /v1/rides/{id}/mode` |
| `internal/rideapi/commands.go` | `arrived`, `start`, `complete`, `cancel` |
| `internal/rideapi/offers.go` | `accept`, `reject` |
| `internal/rideapi/devtoken.go` | `POST /v1/dev/token` |
| `internal/rideapi/temporal.go` | `Temporal` interface + SDK adapter + error classification |
| `internal/rideapi/store.go` | `Store` interface + Postgres implementation |
| `internal/rideapi/geo.go` | `Positions` interface + Valkey implementation |
| `internal/rideapi/timing.go` | assembly of `ride.Timing` from the environment |
| `internal/rideapi/errors.go` | `writeError(w, status, code, msg)` |
| `internal/rideapi/metrics.go` | metrics |
| `internal/rideapi/*_test.go` | tests |

## Specification

### 1. Dependencies (interfaces for testing)

```go
type Temporal interface {
    // alreadyStarted=true when the SDK returns WorkflowExecutionAlreadyStarted.
    StartRide(ctx context.Context, in ride.RideInput) (alreadyStarted bool, err error)
    // Sends the Update and waits for the result (WaitForStage = Completed); decodes into out.
    Update(ctx context.Context, rideID, name, updateID string, arg, out any) error
}

type Store interface {
    PassengerExists(ctx context.Context, id int) (bool, error)
    GetRide(ctx context.Context, id uuid.UUID) (RideRow, error)                  // ErrNotFound
    GetOffer(ctx context.Context, offerID string) (OfferRow, error)              // ErrNotFound
    Snapshot(ctx context.Context) (api.Snapshot, error)
}

type Positions interface {
    DriverPos(ctx context.Context, driverID int) (ride.LatLng, bool, error)     // GEOPOS drivers:all
    TripProgress(ctx context.Context, rideID string) (TripProgress, bool, error) // HGETALL trip:{ride_id}
}
```

SDK adapter (`temporal.go`):

```go
func (t *sdkTemporal) StartRide(ctx context.Context, in ride.RideInput) (bool, error) {
    _, err := t.c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
        ID:                       "ride-" + in.RideID,
        TaskQueue:                ride.TaskQueue,                                    // "ride"
        WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
        WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_FAIL,
    }, ride.WorkflowType, in)                                                      // "RideWorkflow"
    var already *serviceerror.WorkflowExecutionAlreadyStarted
    if errors.As(err, &already) { return true, nil }
    return false, err
}

func (t *sdkTemporal) Update(ctx context.Context, rideID, name, updateID string, arg, out any) error {
    h, err := t.c.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
        WorkflowID: "ride-" + rideID, UpdateID: updateID, UpdateName: name,
        Args: []any{arg}, WaitForStage: client.WorkflowUpdateStageCompleted,
    })
    if err != nil { return classify(err) }
    return classify(h.Get(ctx, out))
}
```

`classify` returns one of these typed errors:

| Situation | Error | How to detect |
|---|---|---|
| Validator rejection or handler error with message = known code (`offer_not_current`, `invalid_state`, `too_far`) | `RejectedError{Code}` | `errors.As(err, &*temporal.ApplicationError)` and `appErr.Message()` ∈ codes (use `Message()`, not `Error()`, which may have prefixes) |
| Nonexistent or already closed workflow | `ErrWorkflowGone` | `*serviceerror.NotFound` or message "workflow execution already completed" |
| Deadline exceeded | `ErrTimeout` | `context.DeadlineExceeded` |
| Other | generic error | — |

Each Update uses `ctx` with a 30 s timeout.

### 2. Authentication and authorization

- Header `Authorization: Bearer <jwt>`, validated with `devauth` (HS256, `DEV_JWT_SECRET`). Claims: `role` (`ops`|`driver`|`passenger`), `driver_id`, `passenger_id`, `exp`.
- Missing header, invalid or expired token → `401 {"error":"unauthorized"}`. Role not allowed for the route → `403 {"error":"forbidden"}`. Both are generic contract errors (`http-api.md`, CHANGES.md C19).
- Temporal, Postgres, or Valkey unavailable → `503 {"error":"dependency_unavailable"}` (C19) on any route.
- Per-route rules (table from `http-api.md`):

| Route | Allowed |
|---|---|
| `POST /v1/rides` | `ops`; `passenger` only if `body.passenger_id == token.passenger_id` (otherwise 403 `forbidden`) |
| `GET /v1/rides`, `GET /v1/rides/{id}`, `PUT /v1/rides/{id}/mode` | `ops` |
| `POST /v1/offers/{offer_id}/accept|reject` | `driver` with `token.driver_id == offers.driver_id` (otherwise 403 `not_your_offer`) |
| `POST /v1/rides/{id}/arrived|start|complete` | `ops`, or `driver` with `token.driver_id == rides.driver_id` (otherwise 403 `forbidden`) |
| `POST /v1/rides/{id}/cancel` | `ops`, or `passenger` with `token.passenger_id == rides.passenger_id` |
| `POST /v1/dev/token` | no auth, only if `DEV_MODE=true` |

### 3. Routes

Go 1.22+ mux (`mux.HandleFunc("POST /v1/rides", …)`, `r.PathValue("id")`). Errors always `{"error":"<codigo>","message":"<texto>"}`. Request/response types from `internal/contracts/api`.

#### `POST /v1/rides`

Validation order:
1. auth (ops/passenger).
2. Missing or empty `Idempotency-Key` → `400 missing_idempotency_key`.
3. Body `{passenger_id, pickup:LatLng, dest:LatLng}`: invalid JSON, `passenger_id < 1`, missing/NaN coordinates → `400 invalid_body`.
4. `pickup` or `dest` outside Rio's bounding box (`minLng -43.80, minLat -23.08, maxLng -43.09, maxLat -22.74`) → `422 outside_area`.
5. `Store.PassengerExists` false → `400 invalid_body` ("unknown passenger").
6. `rideID := uuid.NewSHA1(RIDE_ID_NAMESPACE, []byte(idempotencyKey))` (UUIDv5; default namespace `6f1c1f7e-3f1e-4f3a-9f5e-2b7f0c1d2e3a`).
7. `Temporal.StartRide(ctx, ride.RideInput{RideID, PassengerID, Pickup, Dest, Timing})`.
   - new → `201 {"ride_id": "…"}`;
   - `alreadyStarted` → `200 {"ride_id": "…"}` (same key → same `ride_id`; the body of the 2nd request is ignored);
   - error → `503 {"error":"dependency_unavailable"}`.

`Timing` (`timing.go`, calculated once at start):

```go
warp := time.Duration(TIME_WARP)                      // integer ≥ 1
ride.Timing{
    OfferTimeout: time.Duration(OFFER_TIMEOUT_S) * time.Second / warp,   // 10 s
    MaxRounds:    MAX_ROUNDS,                                            // 5
    SearchRadiiM: parse(SEARCH_RADII_M),                                 // 1000,2000,3000,5000,8000
    ArrivalWait:  time.Duration(ARRIVAL_WAIT_S) * time.Second / warp,    // 300 s
    ArrivalTolM:  100,
    RoundBackoff: 3 * time.Second / warp,                                // C09
}
```

Invalid config (`TIME_WARP < 1`, empty or non-numeric radius list) → the process does not start.

#### `GET /v1/rides?status=active`

- Only `status=active` is supported; any other value or absent → `400 invalid_query` (generic contract error, C19).
- `Store.Snapshot`: **one transaction** `REPEATABLE READ READ ONLY` with the three queries from `database.md`:
  ```sql
  SELECT id, passenger_id, status, mode, driver_id, pickup_lat, pickup_lng, dest_lat, dest_lng,
         dist_m, fare_cents, version, created_at, updated_at
    FROM rides WHERE status NOT IN ('COMPLETED','CANCELLED','NO_SHOW','NO_DRIVER');
  SELECT id, ride_id, driver_id, round, expires_at
    FROM offers WHERE status = 'PENDING' AND expires_at > now();
  SELECT id, status FROM drivers WHERE status <> 'AVAILABLE';
  ```
- `as_of_ms` = real clock **before** the first query.
- Response `200 Snapshot{as_of_ms, rides:[RideView], offers:[OfferView], drivers:[{id,status}]}`; empty lists as `[]`, never `null`.

#### `GET /v1/rides/{id}`

`id` is not a UUID or does not exist → `404 not_found`. Otherwise `200 RideView` (`dist_m`/`fare_cents`/`driver_id` **omitted** when null, `omitempty`, C12; `pickup`/`dest` as `LatLng`). The same applies to the `RideView`s in the snapshot.

#### `POST /v1/offers/{offer_id}/accept` and `/reject`

1. authenticate `driver`.
2. `offer_id` in the format `<uuid>:<int>`; otherwise `404 not_found`.
3. `Store.GetOffer` → `404 not_found` if it does not exist.
4. `token.driver_id != offer.driver_id` → `403 not_your_offer`.
5. `Temporal.Update(ctx, offer.RideID, "answer-offer", offerID, ride.AnswerOfferInput{OfferID, DriverID: token.driver_id, Accepted: true|false}, &res)`.
   - accept: `res.Status == "ASSIGNED"` → `200 {"status":"ASSIGNED","ride_id":"…"}`; `"LOST"` → `409 offer_lost`.
   - reject: `"REJECTED"` → `200 {"status":"REJECTED"}`.
   - `RejectedError{offer_not_current}` → `409 offer_not_current`.
   - `ErrWorkflowGone` → `409 offer_not_current` (the ride has already ended).
   - other → `503 dependency_unavailable`.

UpdateID = `offer_id` (Temporal deduplicates repeated clicks: the 2nd call receives the same result).

#### `POST /v1/rides/{id}/arrived` (manual or forced)

1. authenticate (ops or the ride's driver); `Store.GetRide` → `404 not_found`.
2. `rides.driver_id` null → `409 invalid_state`.
3. `Positions.DriverPos(driver_id)` (`GEOPOS drivers:all <driver_id>`; response in **lng, lat**) → no position → `409 no_position`.
4. `Update(…, "arrived", rideID+":arrived", ride.ArrivedInput{At: pos}, &res)` → `200 {"status":"ARRIVED"}`; rejection → `409 invalid_state` / `409 too_far`; `ErrWorkflowGone` → `409 invalid_state`.

UpdateID `{ride_id}:arrived` is the same one the Processor uses in `auto` mode: if the Processor has already sent it, the API receives the already existing result.

#### `POST /v1/rides/{id}/start`

authenticate (ops or the ride's driver); `Update(…, "start", rideID+":start", struct{}{}, &res)` → `200 {"status":"IN_PROGRESS"}`; rejection → `409 invalid_state`.

#### `POST /v1/rides/{id}/complete`

1. authenticate (ops or the ride's driver); existing ride; `driver_id` non-null, otherwise `409 invalid_state`.
2. Position: `DriverPos` → absent → `409 no_position`.
3. Progress: `HGETALL trip:{ride_id}` →
   - if it exists and `phase == "trip"`: `DistM = dist_m`; `DurS = (last_sim_ts_ms − trip_start_sim_ts_ms) / 1000` (0 if any field is missing or is negative);
   - otherwise (Valkey restarted, hash expired): **fallback** from the contract (CHANGES.md C17): `DistM = geo.Haversine(pickup, dest)`, `DurS = (now − rides.updated_at) × TIME_WARP` in seconds (`updated_at` of the ride in `IN_PROGRESS`; 0 if negative), `WARN` log and `rm_rideapi_trip_fallback_total` +1.
4. `Update(…, "complete", rideID+":complete", ride.CompleteInput{At, DistM, DurS}, &res)` → `200 {"status":"COMPLETED","fare_cents":N}`; rejection → `409 invalid_state` / `409 too_far`.

#### `POST /v1/rides/{id}/cancel`

Optional body `{reason}` (empty → `"user"`; invalid JSON → `400 invalid_body`). `Update(…, "cancel", rideID+":cancel", ride.CancelInput{Reason}, &res)` → `200 {"status":"CANCELLED"}`; rejection → `409 invalid_state`; `ErrWorkflowGone` → `409 invalid_state`.

#### `PUT /v1/rides/{id}/mode`

Contract: CHANGES.md C11, `temporal.md` (Update `set-mode`). The Ride API **does not** write to `rides` or to Valkey.

1. authenticate ops. Body `{mode}` with `auto` or `manual`; otherwise `400 invalid_body`.
2. `Store.GetRide` → `404 not_found` if it does not exist.
3. `Update(…, "set-mode", rideID+":mode:"+strconv.Itoa(ride.Version), ride.SetModeUpdateInput{Mode}, &res)`. The `{n}` in the UpdateID is a caller counter; here we use `rides.version` read in step 2: repeated clicks before the mode changes deduplicate in Temporal, and each `RideModeChanged` increments the version, releasing the next `n`. (Two concurrent `PUT`s with different modes on the same version: the second receives the first's result; acceptable, the dashboard reflects the mode from the event.)
4. Success → `204`. Rejection `invalid_state` (terminal ride) → `409 invalid_state`; `ErrWorkflowGone` → `409 invalid_state`; other → `503 dependency_unavailable`.
5. The `SetMode` activity (B06) is what writes `rides.mode`, `ride:{ride_id}:mode`, and emits `RideModeChanged`.

#### `POST /v1/dev/token`

- Registered **only** with `DEV_MODE=true` (otherwise 404). No auth.
- Body `{"role":"driver","id":42}` | `{"role":"passenger","id":7}` | `{"role":"ops"}`. Invalid role, `id < 1` for driver/passenger → `400 invalid_body`.
- `devauth` issues HS256 with `exp = now + 12h` and the `driver_id`/`passenger_id` claim according to the role → `200 {"token":"…"}`.

### 4. Metrics, traces, logs

- Middleware on every route: `route` label = mux pattern (e.g., `POST /v1/offers/{offer_id}/accept`), never the raw path.
- Traces: incoming W3C propagation (`otelhttp`) and the Temporal client's OTel interceptor (`temporalx`) links the request to the workflow.

## Metrics and logs

| Metric | Type | Labels |
|---|---|---|
| `rm_rideapi_requests_total` | counter | `route`, `code` (HTTP status) |
| `rm_rideapi_request_seconds` | histogram | `route` |
| `rm_rideapi_workflow_starts_total` | counter | `result` = `started`, `already_started`, `error` |
| `rm_rideapi_updates_total` | counter | `update` (`answer-offer`, `arrived`, `start`, `complete`, `cancel`, `set-mode`), `result` = `ok`, `rejected`, `gone`, `error` |
| `rm_rideapi_trip_fallback_total` | counter | — |

All with `service="rideapi"`. JSON logs per request: `route`, `code`, `duration_ms`, `trace_id`, and `ride_id`/`driver_id`/`offer_id` when present; `WARN` on validator rejections with the code.

## Acceptance criteria

- [x] All routes in the `http-api.md#ride-api-rideapi-base-v1` table with exact bodies, success codes, and error codes.
- [x] `ride_id = UUIDv5(RIDE_ID_NAMESPACE, Idempotency-Key)`; same key → same `ride_id` with `200`; `WorkflowID = ride-{ride_id}`, `REJECT_DUPLICATE`, conflict `FAIL`, task queue `ride`.
- [x] `Timing` built from the environment and divided by `TIME_WARP`, including `RoundBackoff = 3 s / TIME_WARP`.
- [x] Exact UpdateIDs: `offer_id`, `{ride_id}:arrived`, `{ride_id}:start`, `{ride_id}:complete`, `{ride_id}:cancel`, `{ride_id}:mode:{n}`.
- [x] `PUT /mode` only sends the `set-mode` Update; no writes to Postgres or Valkey anywhere in the API (C11).
- [x] Generic errors `401 unauthorized`, `403 forbidden`, `400 invalid_query`, `503 dependency_unavailable`; optional fields omitted (C12, C19).
- [x] Validator rejections become `409` with the rejection code; `LOST` becomes `409 offer_lost`.
- [x] `token.driver_id` checked against the offer (`403 not_your_offer`) and against the ride.
- [x] `arrived`/`complete` attach `GEOPOS` (`409 no_position` without position) and `trip:{ride_id}` with the haversine fallback + `updated_at` × `TIME_WARP` (C17).
- [x] Snapshot in a `REPEATABLE READ` transaction, `as_of_ms` before the queries.
- [x] `/v1/dev/token` only with `DEV_MODE=true`.
- [x] `/healthz`, `/readyz` (Postgres, Valkey, Temporal `CheckHealth`), `/metrics` on the admin; graceful shutdown ≤ 20 s.
- [x] Unit and integration tests passing — **out of scope** in this project (AGENTS.md: no automated tests). Verified with build, vet, lint and a temporary in-process smoke harness with fakes (removed before commit); real testcontainers integration checks are listed as pending in Implementer notes.

## How to test

```bash
go test ./internal/rideapi/... ./cmd/rideapi/... -race -count=1
go test -tags integration ./internal/rideapi/... -race -count=1
make lint
```

Unit (`httptest` + fakes for `Temporal`, `Store`, `Positions`; tokens issued with `devauth` and a test secret):

1. `POST /v1/rides`: no key → 400 `missing_idempotency_key`; bad body → 400 `invalid_body`; outside Rio → 422 `outside_area`; ok → 201 and the fake received `RideID == uuid.NewSHA1(ns, key)` and `Timing` with `TIME_WARP=10` → `OfferTimeout = 1s`, `ArrivalWait = 30s`, `RoundBackoff = 300ms`; fake returns an error → 503 `dependency_unavailable`; fake returns `alreadyStarted` → 200 with the same `ride_id`; passenger with someone else's `passenger_id` → 403.
2. Accept: offer from another driver → 403 `not_your_offer`; nonexistent offer → 404; fake returns `ASSIGNED` → 200 with `ride_id`; `LOST` → 409 `offer_lost`; `RejectedError{offer_not_current}` → 409 `offer_not_current`; UpdateID sent = `offer_id`; `Accepted=true`.
3. Reject → 200 `REJECTED`, `Accepted=false`.
4. Arrived: no position → 409 `no_position`; with position → the fake receives `At` with lat/lng **in the right order**; rejection `too_far` → 409 `too_far`; UpdateID `{id}:arrived`.
5. Complete: with `trip:{id}` (`dist_m=5000`, `trip_start_sim_ts_ms=1000`, `last_sim_ts_ms=601000`) → `DistM=5000`, `DurS=600`; without hash, `TIME_WARP=10` and `updated_at` = now − 60 s (fake clock) → `DistM = haversine(pickup, dest)`, `DurS = 600`, metric incremented; no position → 409 `no_position`; response includes `fare_cents`.
6. Cancel: no body → `Reason="user"`; rejection → 409 `invalid_state`; passenger from another ride → 403.
7. Mode: invalid → 400; nonexistent ride → 404; ok → 204 and the `Temporal` fake received `Update("set-mode", UpdateID "<id>:mode:<version>", {Mode})`; rejection `invalid_state` → 409; `Store`/`Positions` have no write methods.
8. Dev token: `DEV_MODE=false` → 404; `{"role":"driver","id":42}` → valid token with `driver_id=42` and `exp` ≈ 12 h.
9. Auth: no token → 401 `unauthorized`; `driver` on an `ops` route → 403 `forbidden`; `GET /v1/rides?status=x` → 400 `invalid_query`; `GET /v1/rides/{id}` for a ride without a driver → JSON without the `driver_id`, `dist_m`, `fare_cents` keys (C12).
10. Metrics: `rm_rideapi_requests_total{route="POST /v1/rides",code="201"}` increments.

Integration (testcontainers: `postgres:16`, `valkey/valkey:8.0`, `temporalio/temporal` with `server start-dev`; schema from `db/migrations` if it exists, otherwise a copy of the schema from `database.md`):

11. **Fake workflow**: the test starts a worker on the `ride` task queue with a workflow registered as `RideWorkflow` that implements the 6 Updates with simple validators (`set-mode` stores the mode; `answer-offer` accepts only the offer `"<ride>:1"` (seq 1) and counts handler executions in a variable exposed by a test Query).
12. `POST /v1/rides` twice with the same key → 201 and 200, same `ride_id`, a single execution `ride-{ride_id}`.
13. Accept twice (same `offer_id`) → both 200 `ASSIGNED`, handler executed **once** (deduplication by UpdateID). Wrong offer → 409 `offer_not_current` coming from Temporal's real validator.
14. Snapshot with real data: active ride, valid `PENDING` offer, expired offer (does not appear), driver `ON_TRIP`; `COMPLETED` ride does not appear.
15. Manual arrived/complete, reading real `GEOADD drivers:all` and `HSET trip:{id}`.
16. `PUT /mode` twice with the same `rides.version` → a single `set-mode` handler executed; `rides.mode` and `ride:{id}:mode` are not changed by the API.

## Pitfalls

- `GEOPOS` returns **[lng, lat]**; reversing it sends the car into the ocean and the validator responds `too_far`.
- `uuid.NewSHA1` = UUIDv5; do not use `NewMD5` (v3) or `NewRandom`.
- `WorkflowExecutionAlreadyStarted` is success (`200`), not an error.
- Use `ApplicationError.Message()` for the rejection code; `Error()` may include type/cause.
- Do not query the workflow (Query) for authorization: authorization comes from Postgres (`offers.driver_id`, `rides.driver_id`); state validation is the validator's responsibility.
- Do not take the snapshot in standalone queries (without a transaction): rides and offers can become inconsistent with each other.
- Update timeout (30 s) greater than the normal worst case of `ConfirmRide`. The debug pause (C05) only holds `ReserveDriver`, not accept; a timeout here returns `503 dependency_unavailable` and may already have been applied (the panel receives `DriverAssigned` via the Gateway).
- Do not write `rides.mode` or `ride:{id}:mode`: it is the `SetMode` activity (C11).
- Do not read `LOCK_TTL_MS`/`DRIVER_STALE_S` here (they belong to the worker); read `OFFER_TIMEOUT_S`, `MAX_ROUNDS`, `SEARCH_RADII_M`, `ARRIVAL_WAIT_S`, `TIME_WARP`, `RIDE_ID_NAMESPACE`.
- `route` in metrics is the pattern, not the path (cardinality).

## Implementer notes

## Implementer notes

### Decisions

- `Server.New(Deps)` owns all dependencies through the interfaces of the specification (`Temporal`, `Store`, `Positions`); `cmd/rideapi/main.go` only assembles config, clients, admin and servers. No dependency interface has write methods, so the API cannot write to Postgres or Valkey (C11).
- `POST /v1/rides` decodes pickup/dest as pointers to distinguish an absent coordinate (400 `invalid_body`) from a coordinate that merely falls outside the Rio bbox (422 `outside_area`).
- `OfferView.Seq` is derived from the offer id `{ride_id}:{seq}` with `events.ParseOfferID`, because the snapshot query mandated by `database.md` selects `id, ride_id, driver_id, round, expires_at` (no `seq` column).
- Manual completion uses `trip:{ride_id}` only when the hash exists and `phase == "trip"`; otherwise it logs a WARN, increments `rm_rideapi_trip_fallback_total` and uses `haversine(pickup, dest)` plus `(now - rides.updated_at) × TIME_WARP` seconds, clamped at zero.
- The `route` metric label is the ServeMux pattern; a catch-all pattern returns JSON `404 not_found`.

### Deviations

- `internal/rideapi/auth.go` implements the JWT middleware with `devauth.Verify` (and stores the returned `*devauth.Claims` in request state) instead of calling `devauth.Middleware` directly. `devauth.Middleware` installs claims with `r.WithContext`, whose request clone hides the pattern set by `http.ServeMux` from the metrics/log middleware. The 401 behavior (`{"error":"unauthorized","message":...}`) and claim validation are identical.
- For the same reason, `Server.Handler()` installs `otelhttp.NewHandler` directly for W3C propagation instead of `httpx.Middleware`; the admin server still uses `httpx.NewAdmin` (`/healthz`, `/readyz`, `/metrics`) and shutdown uses `httpx.Run` (20 s budget).

### Verification performed

- `go build ./...`, `go vet ./internal/rideapi/... ./cmd/rideapi/...`, `gofmt` and `golangci-lint run ./internal/rideapi/... ./cmd/rideapi/...` (0 issues) all pass.
- Temporary in-process harness (`httptest` + fakes for `Temporal`, `Store`, `Positions`, tokens issued by `devauth`), deleted before commit: verified UUIDv5 derivation, `Timing` with `TIME_WARP=10` (1 s / 30 s / 300 ms), 201 + 200 idempotent start, 400/403/404/409/422 error codes, `omitempty` fields, all six UpdateIDs, offer ownership and `not_your_offer`, GEOPOS lat/lng order, `no_position`, fallback distance/duration and metric, dev-token gating, and `rm_rideapi_requests_total{route="POST /v1/rides",code="201"}`.

### Pending (require shared infrastructure)

- Integration checks from "How to test" (testcontainers Postgres 16 / Valkey / Temporal `server start-dev`, fake `RideWorkflow` with the six Updates): real `REPEATABLE READ` snapshot with data, real `GEOPOS`/`HGETALL`, duplicate-acceptance deduplication by `UpdateID` and `set-mode` by `rides.version`. Not run: they need Docker/containers, which are out of scope for this worktree.
- The task's automated unit/integration test files are not delivered (AGENTS.md: automated tests out of scope).
- `golangci-lint run ./...` on the whole repository fails on pre-existing gofmt issues in `internal/contracts/events/{doc,envelope,kafka}.go` (owned by F02, untouched here). The packages owned by this task are lint-clean.

### Shared files and contracts

- No changes to `go.mod`, `go.sum`, `Makefile`, `deploy/**` or `docs/contracts/**`; no contract gaps found.
