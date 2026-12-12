---
id: B05
title: "Matching activities: lock, fence, offers, debug pause"
track: backend
status: review
assignee: subagent-B05
depends_on: [F02]
contracts: [temporal.md, database.md, valkey.md, events.md, config.md]
---

## Context

`RideWorkflow` (B04) decides; the activities perform the I/O. This task implements the activities of the **matching** phase and the shared core of the `internal/ride/activities` package. This is where the anti double-match guarantee lives (ADR-02): the lock in Valkey is only an optimization; the deciding factor is the `UPDATE … fence = fence + 1 … RETURNING fence` in Postgres, and every subsequent write to the driver is conditioned by `WHERE fence = $t AND offer_ride = $r`.

Also included here is the **debug pause** (`temporal.md#debug-pause`, CHANGES.md C05): a **global** gate that holds `ReserveDriver` between acquiring the lock and the `UPDATE` in Postgres while the Valkey key `debug:pause_until_ms` is in the future, to demonstrate that the lock expires, another ride reserves via Postgres, and the delayed write receives `ErrDriverTaken`. The HTTP endpoint that writes the key belongs to B07 (using `Gate.Pause` from here).

B05 and B06 work **in the same package** in distinct files. The split rule is in section 1 and is identical in B06.

## Objective

Deliver idempotent `CreateRide`, `FindCandidates`, `ReserveDriver`, `ExpireOffer`, `RejectOffer`, `ConfirmRide`, and `MarkNoDriver`, with lock + fence + transactional outbox; the shared core `repo.go` (`Activities` struct, transaction/outbox/lock helpers, metrics); and the global pause gate `pause.go` (reads `debug:pause_until_ms` in Valkey). All covered by integration tests with Postgres and Valkey in testcontainers.

## Scope

**In scope**
- `internal/ride/activities/repo*.go`: shared core (struct, constructor, helpers, metrics, errors).
- `internal/ride/activities/matching*.go`: the 7 matching activities.
- `internal/ride/activities/pause*.go`: global pause gate (`Gate`, `PauseStore` over Valkey).
- Unit and integration tests (build tag `integration`).

**Out of scope**
- Lifecycle activities (`MarkArrived`, `MarkStarted`, `ReleaseDriver`, `CompleteRide`, `ChargePayment`, `CancelRide`, `MarkNoShow`, `SetMode`): B06, `lifecycle*` files.
- Workflow (B04), worker registration, and `/debug/pause` endpoint (B07).
- Migrations (I03): the tests use a copy of the schema (see "How to test").

## Files

Only `internal/ride/activities/{matching,pause,repo}*`:

| File | Contents |
|---|---|
| `repo.go` | **shared core** (literal block from section 1): `Config`, `Clock`, `PauseGate`, `Metrics`, `Activities`, `New`, `inTx`, `emit`, `insertEvent`, `releaseLock`, `nonRetryable` |
| `repo_valkey.go` | matching Valkey helpers: lock acquisition, `GEOSEARCH`, `ZMSCORE` |
| `matching.go` | `CreateRide`, `FindCandidates`, `ReserveDriver`, `MarkNoDriver` |
| `matching_offer.go` | `ExpireOffer`, `RejectOffer`, `ConfirmRide` (and shared helper `closeOffer`) |
| `pause.go` | `Gate` (implements `PauseGate`), `PauseStore`, `NewValkeyPauseStore`, constant `PauseKey = "debug:pause_until_ms"` |
| `pause_test.go`, `matching_test.go` | unit |
| `repo_testenv_integration_test.go` | containers + schema + fixtures (helper names prefixed with `mt`) |
| `matching_integration_test.go`, `pause_integration_test.go` | integration |

Minimal additions to `go.mod`/`go.sum`.

## Specification

### 1. B05 / B06 split rule (identical in both tasks)

- `repo.go` belongs to **B05** and is the **only** shared file. Its contents are the block below (stable API). The rule is also in `TODO.md` ("File owners").
- **First B05 commit, within the first hour**: only `repo.go` (+ `go.mod`/`go.sum` if needed), in a small PR `B05: shared activities core`, reviewed and merged with priority, before the rest of B05.
- **B06 starts immediately** without waiting: it copies this block to `internal/ride/activities/repo.go` **locally, without committing** (it may add it to `.git/info/exclude`). When the core PR is in `main`, B06 **deletes the local copy** and runs `git rebase origin/main`. B06 never commits `repo.go`.
- B06 uses only what is in this block. A signature change here after the merge requires coordinating with B06 (note in both tasks).
- Test helpers: each task has its own, with its own prefix (`mt…` in B05, `lc…` in B06), so there are no duplicate symbols in the same package.

```go
package activities

import (
    "context"
    "encoding/json"
    "fmt"
    "log/slog"
    "time"

    "github.com/google/uuid"
    "github.com/jackc/pgx/v5"
    "github.com/jackc/pgx/v5/pgxpool"
    "github.com/prometheus/client_golang/prometheus"
    "github.com/valkey-io/valkey-go"
    "go.temporal.io/sdk/temporal"

    "ridematching/internal/contracts/events"
    "ridematching/internal/platform/outbox"
    "ridematching/internal/platform/valkeyx"
)

// Non-retryable error types: ride.ErrTypeDriverTaken ("ErrDriverTaken"), ride.ErrTypeFenceLost
// ("ErrFenceLost") and ride.ErrTypeInvalidState ("ErrInvalidState", impossible transition in the database;
// temporal.md, CHANGES.md C07), all from internal/contracts/ride.

type Config struct {
    LockTTL      time.Duration // LOCK_TTL_MS (30 s)
    DriverStale  time.Duration // DRIVER_STALE_S (30 s)
    WriteTimeout time.Duration // 5 s: ReserveDriver write timeout after a debug pause
}

type Clock interface{ Now() time.Time }
type RealClock struct{}

func (RealClock) Now() time.Time { return time.Now() }

// PauseGate: Wait blocks while debug:pause_until_ms (Valkey) is in the future and returns true
// if it blocked. Only ReserveDriver calls it (between the lock and the UPDATE; temporal.md#debug-pause).
// Implemented by *Gate (pause.go).
type PauseGate interface {
    Wait(ctx context.Context) (waited bool)
}

type Metrics struct {
    LockDenied    prometheus.Counter       // rm_worker_lock_denied_total
    LockErrors    prometheus.Counter       // rm_worker_lock_errors_total
    FenceLost     prometheus.Counter       // rm_worker_fence_lost_total
    FencedNoop    *prometheus.CounterVec   // rm_worker_fenced_noop_total{activity}
    Offers        *prometheus.CounterVec   // rm_worker_offers_total{result}
    Reserve       *prometheus.CounterVec   // rm_worker_reserve_total{result}
    Idempotent    *prometheus.CounterVec   // rm_worker_activity_idempotent_total{activity}
    InvalidState  *prometheus.CounterVec   // rm_worker_invalid_state_total{activity}
    Candidates    prometheus.Histogram     // rm_worker_candidates
    MatchingSec   *prometheus.HistogramVec // rm_ride_matching_seconds{result}
    PauseActive   prometheus.Gauge         // rm_worker_pause_active (ReserveDriver stopped at the pause point in this pod)
    PauseBlocked  prometheus.Counter       // rm_worker_pause_blocked_total (ReserveDriver that stopped at the pause point)
    RidesFinished *prometheus.CounterVec   // rm_rides_finished_total{status}
    FareCents     prometheus.Histogram     // rm_ride_fare_cents
    Payments      prometheus.Counter       // rm_payments_captured_total
}

// NewMetrics registers everything in reg (the worker wraps reg with the service label).
// Buckets: Candidates 0,1,2,3,5,10; MatchingSec 1,2,5,10,20,30,60,120,300;
// FareCents 500,1000,1500,2000,3000,5000,8000,12000.
func NewMetrics(reg prometheus.Registerer) *Metrics { /* B05 implements */ }

type Activities struct {
    DB     *pgxpool.Pool
    Valkey valkey.Client
    Clock  Clock
    Pause  PauseGate
    Cfg    Config
    Log    *slog.Logger
    M      *Metrics
}

func New(db *pgxpool.Pool, vk valkey.Client, clock Clock, pause PauseGate, cfg Config,
    log *slog.Logger, m *Metrics) *Activities {
    if cfg.WriteTimeout == 0 {
        cfg.WriteTimeout = 5 * time.Second
    }
    return &Activities{DB: db, Valkey: vk, Clock: clock, Pause: pause, Cfg: cfg, Log: log, M: m}
}

func (a *Activities) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
    return pgx.BeginFunc(ctx, a.DB, fn)
}

// emit increments rides.version and inserts the event into the outbox with that version (same transaction).
func (a *Activities) emit(ctx context.Context, tx pgx.Tx, rideID, typ string, payload any) (int, error) {
    var v int
    if err := tx.QueryRow(ctx,
        `UPDATE rides SET version = version + 1, updated_at = now() WHERE id = $1 RETURNING version`,
        rideID).Scan(&v); err != nil {
        return 0, fmt.Errorf("bump version %s: %w", rideID, err)
    }
    return v, a.insertEvent(ctx, tx, rideID, typ, v, payload)
}

// insertEvent writes the envelope with the already-known version (used directly only by CreateRide, version=1).
func (a *Activities) insertEvent(ctx context.Context, tx pgx.Tx, rideID, typ string, version int, payload any) error {
    raw, err := json.Marshal(payload)
    if err != nil {
        return fmt.Errorf("marshal %s: %w", typ, err)
    }
    return outbox.Insert(ctx, tx, events.Envelope{
        EventID: uuid.NewString(), Type: typ, RideID: rideID, Version: version,
        OccurredAt: a.Clock.Now().UTC(), Payload: raw, // adjust to the exact types from F02
    })
}

func lockKey(driverID int) string { return fmt.Sprintf("lock:driver:%d", driverID) }

// source of release_lock.lua exported by valkeyx (F02); EVALSHA with fallback to EVAL.
var releaseLockScript = valkey.NewLuaScript(valkeyx.ReleaseLockLua)

// releaseLock is best effort: an error only generates a log and a metric (Valkey is not the source of truth).
func (a *Activities) releaseLock(ctx context.Context, driverID int, rideID string) {
    err := releaseLockScript.Exec(ctx, a.Valkey, []string{lockKey(driverID)}, []string{rideID}).Error()
    if err != nil {
        a.M.LockErrors.Inc()
        a.Log.WarnContext(ctx, "release lock", "driver_id", driverID, "ride_id", rideID, "err", err)
    }
}

func nonRetryable(typ, msg string) error {
    return temporal.NewNonRetryableApplicationError(msg, typ, nil)
}
```

If F02 named something differently (`valkeyx.ReleaseLockLua`, fields of `events.Envelope`, `outbox.Insert`), adjust it **in this** file in the core PR; the API above (names of the fields/methods of `Activities`) does not change.

### 2. Common conventions for all activities in this file

- Methods of `*Activities` with **the same name as the contract** (the worker registers with `RegisterActivity(acts)`, name = method name). Signature `func (a *Activities) X(ctx context.Context, in ride.XInput) (Out, error)` with the types from `internal/contracts/ride`.
- Do not call `activity.GetInfo`/`activity.GetLogger` (the activities are called directly in tests); use `a.Log` with `ride_id`, `driver_id`, `offer_id`.
- Order: (1) Valkey reads/lock, (2) **only in `ReserveDriver`**: pause point (`pauseCtx`, section 5), (3) transaction, (4) best-effort post-commit (lock release). No other activity goes through the gate (C05).
- Every transaction starts by locking the row that serializes concurrent attempts of the **same** activity (`offers … FOR UPDATE` or `rides … FOR UPDATE`). This is mandatory: two attempts of the same activity can run together (previous attempt still alive after exceeding `StartToClose`, re-execution by `execMust` from B04).
- Events: `emit` (increments `rides.version`) for every event, except `RideCreated` (version 1 in the INSERT). Types and payloads from `events.md`, using the structs from `internal/contracts/events`.
- Errors: `ErrDriverTaken` and `ErrFenceLost` via `nonRetryable(ride.ErrTypeDriverTaken, …)` / `nonRetryable(ride.ErrTypeFenceLost, …)` (strings `"ErrDriverTaken"`, `"ErrFenceLost"`). Impossible transition → `nonRetryable(ride.ErrTypeInvalidState, …)` (`"ErrInvalidState"`, C07) and `M.InvalidState{activity}.Inc()`. I/O errors → `fmt.Errorf("…: %w", err)` (retryable).
- Events with optional fields follow `omitempty` (C12).

### 3. `CreateRide(ctx, in ride.RideInput) error`

```sql
INSERT INTO rides (id, passenger_id, status, pickup_lat, pickup_lng, dest_lat, dest_lng, version)
VALUES ($1, $2, 'REQUESTED', $3, $4, $5, $6, 1)
ON CONFLICT (id) DO NOTHING
RETURNING version;
```

- 1 row → `insertEvent(…, "RideCreated", 1, {passenger_id, pickup, dest})`, same transaction.
- 0 rows (`pgx.ErrNoRows`) → **already applied**: returns `nil` without an event; increments `Idempotent{activity="CreateRide"}`.
- FK violation of `passenger_id` (SQLSTATE `23503`) → `nonRetryable(ride.ErrTypeInvalidState, "unknown passenger")`.
- Initial status `REQUESTED`; it stays this way until the first offer (C10).

### 4. `FindCandidates(ctx, in ride.FindCandidatesInput) ([]ride.Candidate, error)`

No writes, no gate.

1. `GEOSEARCH drivers:all FROMLONLAT {lng} {lat} BYRADIUS {RadiusM} m ASC COUNT 50 WITHDIST` (note: **lng before lat**).
2. Remove the ids in `in.Exclude`.
3. `ZMSCORE drivers:last_seen id1 id2 …`; keeps only non-null scores and `score ≥ Clock.Now().UnixMilli() − Cfg.DriverStale.Milliseconds()` (`sent_at_ms` is wall-clock time).
4. `SELECT id FROM drivers WHERE id = ANY($1) AND status = 'AVAILABLE'`.
5. Keeps the order by distance from step 1, truncates at `in.Limit` (default 10 if 0). `DistanceM` = distance from `WITHDIST` (the workflow passes this value to `ReserveDriver`, C02).
6. Observes `M.Candidates` with the final size.

Valkey or Postgres error → retryable error (the workflow treats an exhausted failure as an empty round).

### 5. `ReserveDriver(ctx, in ride.ReserveDriverInput) (ride.Hold, error)`

Contract input: `{RideID, DriverID, Round, Seq, ExpiresAt, DistanceM}` (CHANGES.md C01, C02). `offerID = fmt.Sprintf("%s:%d", in.RideID, in.Seq)`: `Seq` is sequential per ride (1, 2, 3…), independent of the round; `Round` is only recorded (`offers.round`, `DriverOffered.round`). Activity options in B04: `StartToCloseTimeout 60s`, `ScheduleToCloseTimeout 90s`.

Exact sequence:

1. **Lock (optimization)**: `SET lock:driver:{id} {ride_id} NX PX {LockTTL ms}`.
   - OK → acquired.
   - nil → `GET lock:driver:{id}`: equal to `ride_id` → retry of the same activity: `PEXPIRE lock:driver:{id} {LockTTL ms}` and continues. Different → `M.LockDenied.Inc()`, `M.Reserve{result="lock_denied"}`, returns `ErrDriverTaken` (non-retryable).
   - Connection error with Valkey → **fail-open**: `M.LockErrors.Inc()`, log `WARN`, continues without the lock (Postgres decides).
2. **Pause point** (`temporal.md#debug-pause`): `wctx, cancel := a.pauseCtx(ctx)`, helper from `matching.go`:
   ```go
   func (a *Activities) pauseCtx(ctx context.Context) (context.Context, context.CancelFunc) {
       if a.Pause != nil && a.Pause.Wait(ctx) { // ignores ctx cancellation while waiting
           return context.WithTimeout(context.WithoutCancel(ctx), a.Cfg.WriteTimeout)
       }
       return ctx, func() {}
   }
   ```
   If it waited, the write continues with a detached context (a "zombie" process that wakes up after the pause ends).
3. Transaction with `wctx`:
   ```sql
   -- 3a. already applied?
   SELECT driver_id, fence, round, seq FROM offers WHERE id = $offer_id;
   ```
   If it exists: `driver_id == in.DriverID` → **already applied**: returns `Hold{offerID, RideID, DriverID, fence, Round, Seq}` without any write/event (`Idempotent{activity="ReserveDriver"}`, `Reserve{result="idempotent"}`). Different `driver_id` → invariant violated: `nonRetryable(ride.ErrTypeInvalidState, "offer id reused")`.
   ```sql
   -- 3b. decision + fencing token
   UPDATE drivers
      SET status = 'OFFERED', fence = fence + 1, offer_ride = $ride_id, updated_at = now()
    WHERE id = $driver_id AND status = 'AVAILABLE'
   RETURNING fence;
   ```
   0 rows →
   ```sql
   SELECT fence FROM drivers WHERE id = $driver_id AND status = 'OFFERED' AND offer_ride = $ride_id;
   ```
   returned a row → retry of the same reservation, use that fence; otherwise → rollback, `releaseLock` (only if we acquired it; the script only deletes if the owner is still this ride), `Reserve{result="taken"}`, returns `ErrDriverTaken`. This is the outcome of the delayed write in the pause demonstration.
   ```sql
   -- 3c. offer
   INSERT INTO offers (id, ride_id, driver_id, seq, round, fence, expires_at)
   VALUES ($offer_id, $ride_id, $driver_id, $seq, $round, $fence, $expires_at)
   ON CONFLICT (id) DO NOTHING;
   ```
   Only if inserted (RowsAffected = 1):
   ```sql
   -- 3d. ride + event (REQUESTED → MATCHING on the first offer, C10)
   UPDATE rides SET status = 'MATCHING', updated_at = now()
    WHERE id = $ride_id AND status IN ('REQUESTED','MATCHING');
   ```
   and `emit(tx, rideID, "DriverOffered", {offer_id, driver_id, seq, round, expires_at (RFC 3339 UTC), distance_m: in.DistanceM})` (the `emit` does `version = version + 1 … RETURNING version`, equivalent to step 3 of `database.md`).
4. Post-commit: `M.Offers{result="offered"}`, `M.Reserve{result="reserved"}`; returns the `Hold{OfferID, RideID, DriverID, Fence, Round, Seq}`. The lock is **not** released here (it remains until `ExpireOffer`/`RejectOffer`/`ConfirmRide` or TTL).

`distance_m` comes from the input (`FindCandidates` → workflow → `ReserveDriver`, C02); do not query `GEOPOS`.

### 6. `ExpireOffer(ctx, hold ride.Hold) error` and `RejectOffer(ctx, hold ride.Hold) error`

Same helper `closeOffer(ctx, hold, newStatus, eventType, metricResult)`:

1. Transaction (no pause gate):
   ```sql
   SELECT status FROM offers WHERE id = $offer_id FOR UPDATE;
   ```
   - does not exist → `nonRetryable(ride.ErrTypeInvalidState, "offer not found")`.
   - `status <> 'PENDING'` → **already applied** (or already resolved by another path): commit without write, without event; `Idempotent`.
   - `PENDING`:
   ```sql
   UPDATE drivers SET status = 'AVAILABLE', offer_ride = NULL, updated_at = now()
    WHERE id = $driver_id AND fence = $fence AND offer_ride = $ride_id;
   -- 0 rows → already released or another ownership: continues (FencedNoop{activity}), not an error
   UPDATE offers SET status = 'EXPIRED' | 'REJECTED' WHERE id = $offer_id;
   ```
   and `emit(tx, rideID, "OfferExpired" | "OfferRejected", {offer_id, driver_id})`.
2. Post-commit: `releaseLock(driverID, rideID)` (always, also on the "already applied" path); `M.Offers{result="expired"|"rejected"}` only when it applied now.

The workflow also calls `ExpireOffer` after a `LOST` to close the `PENDING` offer (the release affects 0 rows, the offer becomes `EXPIRED`, `OfferExpired` is emitted; CHANGES.md C04).

### 7. `ConfirmRide(ctx, hold ride.Hold) error`

1. Transaction (no pause gate):
   ```sql
   SELECT status FROM offers WHERE id = $offer_id FOR UPDATE;
   ```
   - `ACCEPTED` → **already applied**: commit, `nil`, without event (`Idempotent`).
   - `EXPIRED`/`REJECTED` → `ErrFenceLost` (the offer is no longer valid).
   - `PENDING`:
   ```sql
   UPDATE drivers SET status = 'ON_TRIP', updated_at = now()
    WHERE id = $driver_id AND fence = $fence AND offer_ride = $ride_id AND status = 'OFFERED';
   -- 0 rows → rollback, M.FenceLost.Inc(), Offers{result="lost"}, returns ErrFenceLost
   UPDATE offers SET status = 'ACCEPTED' WHERE id = $offer_id;
   UPDATE rides SET status = 'ASSIGNED', driver_id = $driver_id, fence = $fence, updated_at = now()
    WHERE id = $ride_id AND status = 'MATCHING'
   RETURNING pickup_lat, pickup_lng, dest_lat, dest_lng, created_at;
   -- 0 rows → nonRetryable(ErrInvalidState)
   ```
   and `emit(tx, rideID, "DriverAssigned", {offer_id, driver_id, pickup, dest})`.
2. Post-commit: `releaseLock(driverID, rideID)` (also on the `ErrFenceLost` and "already applied" paths); `Offers{result="accepted"}`; `MatchingSec{result="assigned"}.Observe(now − created_at)` only when it applied now.

### 8. `MarkNoDriver(ctx, in ride.MarkNoDriverInput) error`

```sql
SELECT status, created_at FROM rides WHERE id = $1 FOR UPDATE;
-- NO_DRIVER → already applied (nil, no event)
-- REQUESTED | MATCHING →
UPDATE rides SET status = 'NO_DRIVER', updated_at = now() WHERE id = $1;
-- + emit "NoDriverFound" {rounds}
-- other → nonRetryable(ErrInvalidState)
```

Post-commit (only if it applied now): `MatchingSec{result="no_driver"}.Observe(now − created_at)`, `RidesFinished{status="NO_DRIVER"}`. It does not go through the gate.

### 9. Idempotency table

| Activity | "Already applied" when | Returns | Event on retry |
|---|---|---|---|
| CreateRide | `INSERT … ON CONFLICT DO NOTHING` does not insert | `nil` | no |
| ReserveDriver | there is an `offers.id = offer_id` with the same driver; or `drivers` is already `OFFERED` for this ride | the same `Hold` (same `Fence`) | no |
| ExpireOffer / RejectOffer | `offers.status <> 'PENDING'` | `nil` | no |
| ConfirmRide | `offers.status = 'ACCEPTED'` | `nil` | no |
| MarkNoDriver | `rides.status = 'NO_DRIVER'` | `nil` | no |

### 10. Global pause gate (`pause.go`)

Contract: `temporal.md#debug-pause`, `valkey.md` (key `debug:pause_until_ms`, TTL 60 s), CHANGES.md C05. The pause state lives **only in Valkey**; no pause state in the process (so it applies to all worker pods).

```go
const PauseKey = "debug:pause_until_ms"

// PauseStore isolates Valkey for unit tests.
type PauseStore interface {
    UntilMs(ctx context.Context) (ms int64, ok bool, err error) // GET debug:pause_until_ms
    SetUntilMs(ctx context.Context, ms int64) error             // SET debug:pause_until_ms <ms> PX 60000
}
func NewValkeyPauseStore(vk valkey.Client) PauseStore

type Gate struct { /* store PauseStore, clock Clock, m *Metrics, poll time.Duration (200 ms), closed chan struct{} */ }

func NewGate(store PauseStore, clock Clock, m *Metrics) *Gate
// Pause writes until = now + d (d from 1 to 60 s, validated by B07); the last call wins.
func (g *Gate) Pause(ctx context.Context, d time.Duration) (until time.Time, err error)
func (g *Gate) Wait(ctx context.Context) bool
func (g *Gate) Close()                           // releases all Wait (worker shutdown)
```

Semantics:

- `Wait` is called **only** by `ReserveDriver`, after acquiring the lock and before `UPDATE drivers` (the contract's pause point). No other activity pauses; there is no pause for `ConfirmRide`.
- `Wait` reads the key: absent, Valkey error (log `WARN`, fail-open) or `now >= until` → returns `false` immediately. Otherwise `PauseBlocked.Inc()`, `PauseActive.Inc()` and loop: sleeps `min(200 ms, until − now)` with `time.NewTimer`, re-reads the key each iteration (the pause can be extended by another `POST` or expire by TTL) and exits when `now >= until` or the key disappears; then `PauseActive.Dec()` and returns `true`.
- `Wait` **ignores cancellation of the activity's `ctx`** (simulates a frozen process). With the default of 35 s and a `StartToCloseTimeout` of 60 s, the attempt is usually still alive when it wakes; even so, the write uses the detached context from `pauseCtx`.
- `Wait` returns before the end only if `Close()` is called (shutdown).
- Injected clock (`Clock`) for tests; `poll` configurable in the test.
- Default 35 s (> `LOCK_TTL_MS` of 30 s), maximum 60 s: range validation at the endpoint (B07).

Demonstration of what the gate allows (`temporal.md`): ride A takes the driver's lock and freezes; the lock expires (30 s); ride B takes the lock and reserves through Postgres; A wakes up, runs `UPDATE … WHERE status='AVAILABLE'`, gets 0 rows and returns `ErrDriverTaken`.

Note: since the pause is global, if B reaches the pause point before the pause ends (e.g., B created at 31 s of a 35 s pause), B also waits, and A and B wake up together; then Postgres decides which of the two wins. The invariant (a single winner, the other receives `ErrDriverTaken`) holds in both cases; test 12 covers both variants.

## Metrics and logs

All registered by `NewMetrics` in `repo.go` (`service` label is added by the worker):

| Metric | Type | Where |
|---|---|---|
| `rm_worker_lock_denied_total` | counter | lock held by another ride |
| `rm_worker_lock_errors_total` | counter | Valkey error in lock/release (fail-open) |
| `rm_worker_fence_lost_total` | counter | `ConfirmRide` with 0 rows |
| `rm_worker_fenced_noop_total{activity}` | counter | conditional release with 0 rows (`ExpireOffer`, `RejectOffer`; `ReleaseDriver` in B06) |
| `rm_worker_offers_total{result}` | counter | `offered`, `accepted`, `rejected`, `expired`, `lost` |
| `rm_worker_reserve_total{result}` | counter | `reserved`, `taken`, `lock_denied`, `idempotent` |
| `rm_worker_activity_idempotent_total{activity}` | counter | retry found effect already applied |
| `rm_worker_invalid_state_total{activity}` | counter | `ErrInvalidState` returned |
| `rm_worker_candidates` | histogram | size of the `FindCandidates` list |
| `rm_ride_matching_seconds{result}` | histogram | `assigned` (ConfirmRide), `no_driver` (MarkNoDriver), measured from `rides.created_at` |
| `rm_worker_pause_active` | gauge | `ReserveDriver` stopped at the pause point on this pod right now |
| `rm_worker_pause_blocked_total` | counter | `ReserveDriver` that stopped at the pause point |

(`rm_rides_finished_total`, `rm_ride_fare_cents`, `rm_payments_captured_total` are declared here and used by B06.)

JSON logs (`a.Log`): `INFO` "driver reserved" (`ride_id`, `driver_id`, `offer_id`, `seq`, `round`, `fence`); `INFO` "lock denied"; `WARN` "fence lost" (`ride_id`, `driver_id`, `fence`); `WARN` "fenced write affected 0 rows"; `INFO` "activity already applied" (`activity`); `WARN` "reserve paused before write" (`ride_id`, `driver_id`, `until`); `WARN` "pause key unreadable" (fail-open).

## Acceptance criteria

- [x] Core PR (`repo.go`) opened in the first hour, small, with the content of section 1 (rule also in `TODO.md`); B06 rebases on it. PR: https://github.com/wakim/ride-matching/pull/29 (branch `task/B05-activities-core`, first commit of this branch).
- [x] The 7 activities with the contract's exact names, methods of `*Activities`.
- [x] Reservation and conditional-write SQL identical to `database.md` (plus the `SELECT … FOR UPDATE` statements for serialization).
- [x] Every ride change increments `rides.version` and inserts into the outbox with that version, in the same transaction.
- [x] Retries are idempotent and **do not** duplicate events (implemented; automated verification out of scope per AGENTS.md — see notes).
- [x] `ErrDriverTaken`, `ErrFenceLost` and `ErrInvalidState` are non-retryable `ApplicationError`s with type equal to the name.
- [x] `offer_id = <ride_id>:<seq>`, `offers.seq` and `offers.round` recorded, `DriverOffered` with `seq`, `round` and `distance_m = in.DistanceM` (C01, C02); `rides.status` goes from `REQUESTED` to `MATCHING` on the first offer (C10).
- [x] Lock: `SET NX PX`, renewal via `PEXPIRE` on retry of the same ride, release via `release_lock.lua` with owner, fail-open if Valkey goes down.
- [x] Global pause gate with the semantics of section 10: state only in `debug:pause_until_ms` (Valkey), pause point only in `ReserveDriver` between the lock and the `UPDATE`, 200 ms poll, ignores cancellation, extension and `Close`.
- [ ] Integration tests from the "How to test" section passing with `make test-int` — **out of scope**: AGENTS.md forbids automated tests and this environment must not start testcontainers/cluster. Implementation ready for them; details in Implementer notes.
- [x] Metrics from the table registered and incremented at the indicated points.

## How to test

```bash
go test ./internal/ride/activities/... -race -count=1                     # unit (Gate with fake PauseStore, payload assembly)
go test -tags integration ./internal/ride/activities/... -race -count=1 -run 'Matching|Pause|Reserve|Confirm|Expire|Find'
make test-int
```

Environment (`repo_testenv_integration_test.go`, prefix `mt`): `postgres:16` and `valkey/valkey:8.0` via testcontainers; schema: if `../../../db/migrations/001_init.up.sql` exists, apply it; otherwise apply the `mtSchema` constant, a literal copy of the schema from `database.md`. Fixtures insert drivers/passengers/rides directly via SQL. Injectable fake clock. Real `Gate` on the container's Valkey (`NewValkeyPauseStore`) in pause tests; `Pause: nil` in the others. `Metrics` with one `prometheus.NewRegistry()` per test (read values with `testutil.ToFloat64`).

Required tests:

1. **Concurrent ride**: 2 rides, 1 driver, `ReserveDriver` for both in goroutines with a barrier, 50 repetitions → exactly one `Hold`, the other `ErrDriverTaken`; `drivers.fence` incremented once; a single row in `offers`.
2. **Postgres decides without Valkey**: same test with the lock disabled (delete the key between calls, or point `Valkey` to a stopped container) → still exactly one winner; `rm_worker_lock_errors_total` > 0 in the stopped-Valkey case.
3. **Lock**: key `lock:driver:{id}` = `ride_id` with TTL ≈ `LockTTL`; another ride with the lock held → `ErrDriverTaken` + `rm_worker_lock_denied_total` = 1, without touching Postgres; retry of the same ride renews the TTL; `release_lock` does not delete another owner's lock.
4. **ReserveDriver retry**: two calls with the same input → same `Hold` (same `Fence`), one row in `offers` with `id = <ride>:<seq>`, `seq` and `round` from the input, one `DriverOffered` in the outbox (payload with `seq`, `round`, `distance_m` = `in.DistanceM`), `rides.version` incremented once, `rides.status` went from `REQUESTED` to `MATCHING`.
5. **Old fence affects 0 rows**: ride 1 reserves (fence f), `ExpireOffer(hold1)`; ride 2 reserves (fence f+1); `ConfirmRide(hold1)` → `ErrFenceLost` and `rm_worker_fence_lost_total` = 1; release with `hold1` (via `ExpireOffer` of a `PENDING` offer manually assembled with fence f) → `drivers` remains `OFFERED` for ride 2.
6. **ConfirmRide idempotent**: two calls → `nil` in both, one `DriverAssigned`; driver `ON_TRIP`, ride `ASSIGNED` with `driver_id` and `fence`; lock released.
7. **Concurrent zombies**: two simultaneous `ConfirmRide(hold)` → both `nil`, a single event (proof of `FOR UPDATE`).
8. **Versions**: `CreateRide` (v1) → `ReserveDriver` (v2, `Seq` 1) → `ExpireOffer` (v3) → `ReserveDriver` (v4, `Seq` 2, same `Round` 1) → `ConfirmRide` (v5); versions in the outbox `1..5` strictly increasing and equal to the final `rides.version`; retries in between do not change the sequence.
9. **FindCandidates**: GEO with 5 drivers; one with old `last_seen`, one `ON_TRIP`, one in `Exclude` → returns the 2 remaining in distance order; `Limit` respected.
10. **MarkNoDriver**: applies, retry without a new event; on an `ASSIGNED` ride → non-retryable `ErrInvalidState`.
11. **Pause (unit, fake `PauseStore` + fake clock)**: `Pause(ctx, 2s)` writes `now+2000`; `Wait` blocks ~2 s re-reading the store on each `poll`; extending the value in the store during the wait prolongs it; deleting the key releases it; `Close` releases it; with no key or a past value returns `false` immediately; store error returns `false` (fail-open); canceled `ctx` **does not** release it; `rm_worker_pause_blocked_total` and `rm_worker_pause_active` correct.
12. **Pause (integration): fence demonstration with global pause** (reproduces `temporal.md#debug-pause` with short times): `Config.LockTTL = 1s`; two `Activities` instances (different pods) over the same Postgres and Valkey, both with a real `Gate`.
    - Main variant: `gate.Pause(ctx, 3s)` (writes `debug:pause_until_ms`); A: `ReserveDriver(rideA, d, Seq 1)` in a goroutine with `ctx` canceled after 100 ms → acquires the lock and stops at the pause point (no row in `offers`, `drivers.status` still `AVAILABLE`); after 1.2 s (lock expired), B, in an instance with `Pause: nil` (simulates the reservation that reaches the pause point only after the pause ends; do not delete the key, which is global and would release A), calls `ReserveDriver(rideB, d, Seq 1)` → acquires the lock (A's expired) and returns `Hold` with fence f+1. At the end of the pause A wakes up, runs the `UPDATE`, gets 0 rows and returns `ErrDriverTaken` (non-retryable), even with `ctx` canceled (write with detached context). Asserts: a single row in `offers` for `d` (B's), `drivers.offer_ride = rideB`, a single `DriverOffered`, A's `rides` row remains `REQUESTED`, `GET lock:driver:{d}` = `rideB` (A's release did not delete B's lock), `rm_worker_pause_blocked_total` = 1, `rm_worker_reserve_total{result="taken"}` = 1.
    - Global variant: B also with the real `Gate`, started at 1.2 s (still inside the pause) → B also stops at the pause point; at the end, exactly one `Hold` and one `ErrDriverTaken` between A and B, one row in `offers`, `drivers.fence` incremented once, `rm_worker_pause_blocked_total` = 2.
13. **Other activities do not pause**: with `debug:pause_until_ms` in the future, `ConfirmRide`, `ExpireOffer`, `CreateRide` and `FindCandidates` finish without waiting.

## Pitfalls

- `GEOSEARCH … FROMLONLAT` uses **lng, lat**.
- Without the initial `SELECT … FOR UPDATE`, two concurrent `ConfirmRide` attempts make the second see 0 rows in `UPDATE drivers` and return a false `ErrFenceLost`.
- Do not emit an event on the "already applied" path; do not increment `version` twice (the `UPDATE rides SET status` does not touch `version`; only `emit` does).
- `offer_id` uses `Seq` (per ride, C01), not `Round`; two offers from the same round have the same `round` and different `seq`.
- An in-memory pause in the process or in another activity (e.g. `ConfirmRide`) is not the contract: state comes from Valkey, and the point is inside `ReserveDriver` (C05).
- `GEOPOS` to calculate `distance_m` is no longer necessary: use `in.DistanceM` (C02).
- Lock release **after** the commit and best effort; never fail the activity because of Valkey.
- `ErrDriverTaken` must be non-retryable, otherwise Temporal retries a lost race 5 times.
- Do not use `context.WithoutCancel` outside `pauseCtx`; reads before the gate respect the normal `ctx`.
- `ZMSCORE` returns nil for a missing member: treat it as "no recent position".
- Domain errors with `err.Error()` do not matter here; the workflow classifies by `ApplicationError.Type()`.
- `expires_at` goes into the payload as RFC 3339 UTC (`time.RFC3339Nano`), not in ms.

## Implementer notes

**Decisions / deviations**

- `repo.go` is the literal stable block of section 1, adjusted only to F02's real names (explicitly allowed there): `outbox.Insert` also returns `created_at` (only the error is kept), `Envelope.Type` needs `events.EventType(typ)`, and F02 does not export `valkeyx.ReleaseLockLua` (the script is embedded as `valkeyx/scripts/release_lock.lua`), so its 5-line source is mirrored in `repo.go` with a comment to keep both in sync. `lockKey` delegates to `valkeyx.KeyDriverLock` so the key format comes from F02. No field, method or signature of `Activities`/`Config`/`PauseGate`/`Metrics`/`New`/`emit`/`insertEvent`/`inTx`/`releaseLock`/`nonRetryable` changed; B06 can copy the block verbatim.
- `repo_valkey.go` uses `valkeyx.AcquireDriverLock` (SET NX PX, GET + PEXPIRE on same-ride retry) and the F02 key constants. `GEOSEARCH` uses `FROMLONLAT <lng> <lat> ... WITHDIST ASC COUNT 50`; `ZMSCORE` nil entries are treated as "no recent position".
- `reserve` serializes same-activity attempts with `SELECT … FROM offers … FOR UPDATE`; `closeOffer` and `ConfirmRide` do the same; `MarkNoDriver` locks the `rides` row. Idempotent paths never emit or bump `version`; fence-conditioned releases with 0 rows increment `FencedNoop` and are not errors.
- `pauseCtx` is the only place that detaches the write context; `Gate.Wait` also uses `context.WithoutCancel` for its Valkey reads because the contract requires ignoring the activity context's cancellation. `Gate.Wait` is called only from `ReserveDriver` (after the lock, before the UPDATE); no other activity goes through the gate. `Gate.Until()` only feeds the "reserve paused before write" log.
- Small robustness addition: if an `Activities` value is built without `New`, `pauseCtx` defaults `WriteTimeout` to 5 s (same as `New`) so a paused write cannot get an already-expired context.
- No new dependencies: `go.mod`/`go.sum`, Makefile and deploy were **not** changed (all libraries were already present in F01/F02).
- No contract gap found; no contract change proposed.

**Verification performed**

- `go build ./...` — OK.
- `go vet ./...` — OK.
- `golangci-lint run ./internal/ride/activities/...` — 0 issues. Repository-wide `golangci-lint run ./...` still reports 3 pre-existing gofmt issues in `cmd/simulator/main.go` and `internal/contracts/ride/{constants,doc}.go` (files owned by other tasks, untouched here).
- `go test ./internal/ride/activities/... -count=1` and with `-tags integration` — compile OK; "no test files" by design (AGENTS.md: automated tests out of scope).
- `-race` cannot run here: CGO is disabled and no `gcc` is installed.

**Pending / out of scope**

- Automated unit and integration tests listed in "How to test" (including the 13 scenarios and `make test-int`) were not written or executed. They require testcontainers (postgres:16, valkey 9.2) and the injected fake clock; no shared cluster/container was started. The code paths are ready for those checks (constructors, fake `PauseStore`, per-test registry via `NewMetrics`, `Gate.Close` for shutdown).
- Manual cluster checks were not run: they need the shared kind environment (forbidden by the delegation instructions).

**PRs**

- Core PR #29 from `task/B05-activities-core` (points at the first commit, `repo.go` only) for B06 to rebase on; final PR from `task/B05-matching-activities` contains that commit plus the matching/pause implementation. Merge order is up to the reviewer; merging the core PR first shrinks the final PR to the remaining files automatically.

