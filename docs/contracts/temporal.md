# Contract: Temporal

Go types and constants in `internal/contracts/ride`. Workflow in `internal/ride/workflow`, activities in `internal/ride/activities`, registration in `cmd/worker`.

## Identification

| Item | Value |
|---|---|
| Namespace | `default` |
| Task queue | `ride` |
| Workflow type | `RideWorkflow` |
| WorkflowID | `ride-{ride_id}` |
| ID reuse policy | `WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE` |
| ID conflict policy | `WORKFLOW_ID_CONFLICT_POLICY_FAIL` (the caller treats `WorkflowExecutionAlreadyStarted` as success) |

## Input

```go
type RideInput struct {
    RideID      string
    PassengerID int
    Pickup      LatLng
    Dest        LatLng
    Timing      Timing
}
type Timing struct {
    OfferTimeout   time.Duration // OFFER_TIMEOUT_S / TIME_WARP
    MaxRounds      int           // MAX_ROUNDS
    SearchRadiiM   []float64     // SEARCH_RADII_M; round i uses min(i, len-1)
    ArrivalWait    time.Duration // ARRIVAL_WAIT_S / TIME_WARP
    ArrivalTolM    float64       // 100: tolerance of the arrived/complete validators
    RoundBackoff   time.Duration // 3s / TIME_WARP: wait between rounds without candidates
}
```

The Ride API builds `Timing` from its environment variables (see `config.md`) divided by the current `TIME_WARP`: it reads `sim:config.time_warp` at ride creation (falling back to the boot value) and the worker never reads `TIME_WARP` (C34). Rides already in flight keep the `Timing` they started with.

## States

`Status` (same as `rides.status`): `REQUESTED → MATCHING → ASSIGNED → ARRIVED → IN_PROGRESS → COMPLETED`, terminal `CANCELLED`, `NO_SHOW`, `NO_DRIVER`.

Substate during search (`REQUESTED`/`MATCHING`): `SEARCHING`, `OFFERING` (pending offer), `CONFIRMING` (acceptance or rejection being processed), `EXPIRING` (the loop is expiring the offer). `rides.status` remains `REQUESTED` until the first offer.

## Updates

All with a validator **without I/O** (only reads workflow state). Validator rejection = error with code in `err.Error()` exactly equal to the "Rejection code" column.

| Update | Input | Result | Validator accepts if | Rejection code | UpdateID |
|---|---|---|---|---|---|
| `answer-offer` | `{OfferID string, DriverID int, Accepted bool}` | `{Status: "ASSIGNED" \| "REJECTED" \| "LOST"}` | `Sub == OFFERING`, no cancellation requested, and `OfferID` and `DriverID` equal to the current offer | `offer_not_current` | `OfferID` |
| `arrived` | `{At LatLng}` | `{Status: "ARRIVED"}` | `Status == ASSIGNED` and `haversine(At, Pickup) <= ArrivalTolM` | `invalid_state` / `too_far` | `{ride_id}:arrived` |
| `start` | `{}` | `{Status: "IN_PROGRESS"}` | `Status == ARRIVED` | `invalid_state` | `{ride_id}:start` |
| `complete` | `{At LatLng, DistM float64, DurS float64}` | `{Status: "COMPLETED", FareCents int}` | `Status == IN_PROGRESS` and `haversine(At, Dest) <= ArrivalTolM` | `invalid_state` / `too_far` | `{ride_id}:complete` |
| `cancel` | `{Reason string}` | `{Status: "CANCELLED"}` | `Status` in `REQUESTED`, `MATCHING`, `ASSIGNED`, `ARRIVED` | `invalid_state` | `{ride_id}:cancel` |
| `set-mode` | `{Mode string}` (`auto` \| `manual`) | `{Mode}` | `Status` non-terminal; `Mode` valid | `invalid_state` / `invalid_mode` | `{ride_id}:mode:{n}` (n = caller counter; the mode can change several times) |

Handler rules:

1. The first line of each handler changes state synchronously (`Sub = CONFIRMING`, `Status = CANCELLING` internal etc.) **before** any `ExecuteActivity` or `Await`.
2. The handler waits for the effect to finish (`workflow.Await`) and only then returns, so that the HTTP response reflects the result.
3. `answer-offer` with `Accepted=true`: `ConfirmRide`; `ErrFenceLost` → `ExpireOffer` (marks the offer `EXPIRED`; the release affects 0 rows, as expected) and result `LOST`; the loop proceeds to the next candidate.
4. `answer-offer` with `Accepted=false`: `RejectOffer` → `REJECTED`.
5. `complete` responds after `ReleaseDriver` and `CompleteRide` (status `COMPLETED` and fare recorded). `ChargePayment` runs afterwards, in the main body.
6. `set-mode`: `SetMode` activity and responds.

## Query

`state` → `RideState{Status, Sub, Round, CurrentOffer *Hold, DriverID int, Mode string}` (for debugging).

## Search Attributes

Registered in the `default` namespace by the `temporal-search-attributes`
Helm hook Job (`deploy/infra/temporal/search-attributes`), idempotent and run on
every deploy. All four are `Keyword`:

| Name | Set by |
|---|---|
| `RideID` | workflow start (`ride-` prefix is not included: the value is the ride UUID) |
| `PassengerID` | workflow start (decimal string) |
| `DriverID` | when a driver is assigned (decimal string) |
| `RideStatus` | every change of `Status`; values are the `Status` constants above |

The workflow uses `workflow.UpsertTypedSearchAttributes` (the untyped
`UpsertSearchAttributes` is deprecated). Internal transitional statuses
(`ARRIVING`, `STARTING`, `COMPLETING`, cancel in progress) are never exposed
as `RideStatus`.

Search Attributes are per namespace and per cluster, and a Temporal dev server
loses them on reset. The hook Job registers them again; until it runs, a ride
start fails its workflow task with "no mapping defined for search attribute"
(Postgres remains the source of truth, but the workflow cannot progress).

Example query (Temporal UI, `temporal workflow list --query`, or the dev
endpoint below):

```text
RideStatus = "ASSIGNED" AND PassengerID = "7"
```

`GET /v1/dev/rides/search?query=...` (only with `DEV_MODE=true`, role `ops`)
returns `[{workflow_id, run_id, status, attributes}]` using
`client.ListWorkflow`: `status` is the workflow execution status (`Running`,
`Completed`, ...) and `attributes` holds the indexed fields (`RideStatus`,
`PassengerID`, `DriverID`, `RideID` and the Temporal built-ins). It pages
through visibility and returns at most 1000 executions; an invalid query is
`400 invalid_query`. Metric: `rm_rideapi_search_total{result}`.

## Workflow flow (pseudocode)

```text
CreateRide
seq = 0
for round in 1..MaxRounds:
    Sub = SEARCHING
    cands = FindCandidates(pickup, radius(round), exclude=tried)
    if cands empty:
        if round < MaxRounds: Sleep(RoundBackoff)
        continue
    for cand in cands:
        if cancelRequested: goto cancel
        tried += cand.DriverID; seq += 1
        hold, err = ReserveDriver(ride, cand.DriverID, round, seq, expires_at = now + OfferTimeout, cand.DistanceM)
        if err == ErrDriverTaken: continue
        Sub = OFFERING; current = hold
        timerFired = false; start timer(OfferTimeout) -> timerFired = true
        Await(timerFired || Sub != OFFERING || cancelRequested)
        if Sub == OFFERING:              # nobody responded, or a cancellation arrived
            Sub = EXPIRING               # synchronous: from here on the validator rejects acceptances
            ExpireOffer(hold)
            if cancelRequested: goto cancel
            continue
        Await(Sub != CONFIRMING)         # handler finished ConfirmRide/RejectOffer
        if Status == ASSIGNED: goto assigned
        # REJECTED or LOST: next candidate
    if cancelRequested: goto cancel
MarkNoDriver; return

assigned:
    Await(Status in {ARRIVED, CANCELLING})
    ARRIVED: ok = AwaitWithTimeout(ArrivalWait, Status != ARRIVED)
             if !ok: ReleaseDriver; MarkNoShow; return
    Await(Status in {COMPLETING, CANCELLING})
    COMPLETING: (handler) ReleaseDriver; fare = CompleteRide(dist, dur) → responds; (body) ChargePayment(fare); return
cancel / CANCELLING: if driver held: ReleaseDriver; CancelRide; return
```

Constraints: deterministic workflow (`workflow.Now`, `workflow.NewTimer`, no native goroutines, no I/O). Expected maximum history < 200 events; no `ContinueAsNew`.

## Activities

Default options: `StartToCloseTimeout 5s`, `ScheduleToCloseTimeout 20s`, initial retry 200 ms, backoff 2, maximum 5 attempts. Exceptions: `ReserveDriver` with `StartToCloseTimeout 60s` and `ScheduleToCloseTimeout 90s` (covers the debug pause); `ChargePayment` with `ScheduleToCloseTimeout 10m` and unlimited attempts. Non-retryable errors: `ErrDriverTaken`, `ErrFenceLost`, `ErrInvalidState` (via `temporal.NewNonRetryableApplicationError` with the type equal to the name).

| Activity | Input | Output | Effect (see `database.md` and `valkey.md`) | Event |
|---|---|---|---|---|
| `CreateRide` | `RideInput` | — | upsert into `rides` (`REQUESTED`, `version=1`) | `RideCreated` |
| `FindCandidates` | `{RideID, Pickup, RadiusM, Exclude []int, Limit=10}` | `[]Candidate{DriverID, DistanceM}` | `GEOSEARCH drivers:all … ASC COUNT 50`, filters `last_seen` ≥ now − `DRIVER_STALE_S` and `drivers.status='AVAILABLE'` | — |
| `ReserveDriver` | `{RideID, DriverID, Round, Seq, ExpiresAt, DistanceM}` | `Hold{OfferID, RideID, DriverID, Fence, Round, Seq}` | lock in Valkey; debug pause point; `UPDATE … fence+1 RETURNING`; offer; `rides.status=MATCHING` | `DriverOffered` |
| `ExpireOffer` | `Hold` | — | releases the driver with fence; `offers.status=EXPIRED`; `release_lock` | `OfferExpired` |
| `RejectOffer` | `Hold` | — | same with `REJECTED` | `OfferRejected` |
| `ConfirmRide` | `Hold` | — | `drivers ON_TRIP` with fence; `offers ACCEPTED`; `rides ASSIGNED, driver_id, fence`; `release_lock` | `DriverAssigned` |
| `MarkArrived` | `{RideID, At}` | — | `rides ARRIVED` | `DriverArrived` |
| `MarkStarted` | `{RideID}` | — | `rides IN_PROGRESS` | `TripStarted` |
| `ReleaseDriver` | `{RideID, Hold}` | — | releases the driver with fence (idempotent) | — |
| `CompleteRide` | `{RideID, DistM, DurS}` | `{FareCents}` | `fare = 500 + round(DistM/1000*250) + round(DurS/60*40)`; `rides COMPLETED, dist_m, dur_s, fare_cents` | `TripCompleted` |
| `ChargePayment` | `{RideID, AmountCents}` | — | `INSERT payments … ON CONFLICT DO NOTHING` (mock) | `PaymentCaptured` |
| `CancelRide` | `{RideID, Reason, DriverID?}` | — | `rides CANCELLED` | `RideCancelled` |
| `MarkNoShow` | `{RideID, DriverID}` | — | `rides NO_SHOW` | `PassengerNoShow` |
| `MarkNoDriver` | `{RideID, Rounds}` | — | `rides NO_DRIVER` | `NoDriverFound` |
| `SetMode` | `{RideID, Mode}` | — | `rides.mode`; `SET ride:{id}:mode` in Valkey (24 h) | `RideModeChanged` |

## Debug pause

With `DEV_MODE=true`, `POST /debug/pause {"seconds": 35}` on the admin of any worker pod writes `debug:pause_until_ms` to Valkey (maximum 60 s). Every `ReserveDriver`, in any pod, that is **between acquiring the lock and the `UPDATE` in Postgres** while `now < pause_until_ms` waits until the end of the pause (check every 200 ms, ignoring cancellation of the activity context to simulate a "zombie" process).

Demonstration: ride A acquires the driver lock and freezes; the lock expires (30 s); ride B acquires the same lock, which proves that the lock alone does not protect. Since the pause is global, B also freezes at the same point; when the pause ends, A and B perform the `UPDATE … WHERE status='AVAILABLE'` and **exactly one** wins (whichever one), the other receives 0 rows and `ErrDriverTaken`, and `drivers.fence` increments only once. The lock failed; Postgres decided. Tests verify this invariant, not which ride wins.
