---
id: B04
title: RideWorkflow (deterministic) and tests with testsuite
track: backend
status: review
assignee: subagent-B04
depends_on: [F02]
contracts: [temporal.md, database.md, events.md, http-api.md]
---

## Context

Each ride is a Temporal `RideWorkflow` (ADR-03), from request to payment. The workflow **only decides**: it maintains the state machine, the timers (offer, no-show), and responds to Updates (`answer-offer`, `arrived`, `start`, `complete`, `cancel`, `set-mode`). All I/O (Postgres, Valkey, outbox) lives in activities implemented in parallel by tasks B05 (matching) and B06 (cycle). The binary that registers everything is B07; the one that starts the workflow and sends Updates is B08 (Ride API, including `set-mode` from `PUT /v1/rides/{id}/mode`, see CHANGES.md C11) and the Location Processor (B03).

This task runs **in parallel** with B05 and B06. Therefore the workflow **does not import** `internal/ride/activities`: it calls activities **by name** (constants from `internal/contracts/ride`) with the input/output types from `internal/contracts/ride`. In tests, activities are registered by name with fake functions and controlled with `env.OnActivity(...)`.

## Objective

Deliver a deterministic `RideWorkflow` in `internal/ride/workflow`, faithful to the pseudocode in `temporal.md`, with I/O-free validators, handlers that change state before any `ExecuteActivity`/`Await`, offer and no-show timers, cancellation compensations, and a suite of `testsuite` tests covering edge cases.

## Scope

**In scope**
- Function `RideWorkflow(ctx workflow.Context, in ride.RideInput) error`.
- Registration of the 6 Updates (with validators) and of the `state` Query.
- Activity options (default, `ReserveDriver`, and `ChargePayment`), classification of non-retryable errors, re-execution of compensation activities.
- Unit tests with `go.temporal.io/sdk/testsuite` (no Docker).

**Out of scope**
- Implementation of the activities (B05, B06).
- Registration in the worker, `cmd/worker` (B07).
- Starting the workflow and sending Updates via HTTP (B08) or through the Processor (B03).
- `ContinueAsNew` (not used; history < 200 events).

## Files

You may create/change only `internal/ride/workflow/**`:

| File | Contents |
|---|---|
| `internal/ride/workflow/workflow.go` | `RideWorkflow`, matching loop, `assigned` path, `cancel` path |
| `internal/ride/workflow/state.go` | struct `wfState` (internal state), conversion to `ride.RideState` for the Query |
| `internal/ride/workflow/handlers.go` | Update handlers |
| `internal/ride/workflow/validators.go` | validators (pure functions over `wfState` + input) |
| `internal/ride/workflow/options.go` | `ActivityOptions`, helper `execMust`, error classification |
| `internal/ride/workflow/*_test.go` | tests (`workflow_test.go`, `validators_test.go`, `cancel_test.go`, …) |

Minimal additions to `go.mod`/`go.sum` are allowed (e.g., `github.com/stretchr/testify/mock`).

## Specification

### 1. Contract dependencies (F02)

Use **only** `internal/contracts/ride`, `internal/contracts/events` (if you need `LatLng`), and `internal/geo` (haversine). Expected names from F02 (if F02 used another identifier, use F02's; the string **values** are fixed by the contract):

| Constant (F02) | Value |
|---|---|
| `ride.WorkflowType` | `"RideWorkflow"` |
| `ride.TaskQueue` | `"ride"` |
| `ride.UpdateAnswerOffer`, `UpdateArrived`, `UpdateStart`, `UpdateComplete`, `UpdateCancel`, `UpdateSetMode` | `"answer-offer"`, `"arrived"`, `"start"`, `"complete"`, `"cancel"`, `"set-mode"` |
| `ride.QueryState` | `"state"` |
| `ride.Act*` (15 activities) | `"CreateRide"`, `"FindCandidates"`, `"ReserveDriver"`, `"ExpireOffer"`, `"RejectOffer"`, `"ConfirmRide"`, `"MarkArrived"`, `"MarkStarted"`, `"ReleaseDriver"`, `"CompleteRide"`, `"ChargePayment"`, `"CancelRide"`, `"MarkNoShow"`, `"MarkNoDriver"`, `"SetMode"` |
| error types (`ApplicationError` type) | `"ErrDriverTaken"`, `"ErrFenceLost"`, `"ErrInvalidState"` (the three from `temporal.md`, see CHANGES.md C07; constants from `internal/contracts/ride`) |
| status | `REQUESTED`, `MATCHING`, `ASSIGNED`, `ARRIVED`, `IN_PROGRESS`, `COMPLETED`, `CANCELLED`, `NO_SHOW`, `NO_DRIVER` |
| substates | `SEARCHING`, `OFFERING`, `CONFIRMING`, `EXPIRING` (CHANGES.md C03) |
| rejection codes | `offer_not_current`, `invalid_state`, `too_far` |

Types (illustrative names; use F02's): `RideInput`, `Timing`, `LatLng`, `FindCandidatesInput{RideID, Pickup, RadiusM, Exclude []int, Limit}`, `Candidate{DriverID, DistanceM}`, `ReserveDriverInput{RideID, DriverID, Round, Seq, ExpiresAt, DistanceM}`, `Hold{OfferID, RideID, DriverID, Fence int64, Round, Seq}`, `MarkArrivedInput{RideID, At}`, `MarkStartedInput{RideID}`, `ReleaseDriverInput{RideID, Hold}`, `CompleteRideInput{RideID, DistM, DurS}`, `CompleteRideOutput{FareCents}`, `ChargePaymentInput{RideID, AmountCents}`, `CancelRideInput{RideID, Reason, DriverID *int}`, `MarkNoShowInput{RideID, DriverID}`, `MarkNoDriverInput{RideID, Rounds}`, `AnswerOfferInput{OfferID, DriverID, Accepted}`, `AnswerOfferResult{Status}`, `ArrivedInput{At}`, `CompleteInput{At, DistM, DurS}`, `CancelInput{Reason}`, `SetModeInput{RideID, Mode}` (activity), `SetModeUpdateInput{Mode}` / result `{Mode}` (Update), results `{Status}` / `{Status, FareCents}`, `RideState{Status, Sub, Round, CurrentOffer *Hold, DriverID, Mode}` (without `Version`, CHANGES.md C06).

### 2. `Round` and `Seq` of the offer (contract, CHANGES.md C01)

The offer ID is `<ride_id>:<seq>` (`temporal.md`, `database.md`: column `offers.seq` and `UNIQUE (ride_id, seq)`). A search round tries **several** candidates, so:

- `searchRound` (1..`MaxRounds`) only chooses the radius; it goes into `ReserveDriverInput.Round` and is the `Round` exposed in `RideState.Round`.
- `seq` is a per-ride workflow counter, **incremented before each call to `ReserveDriver`** (including when the call ends in `ErrDriverTaken`; gaps in the sequence are normal). It goes into `ReserveDriverInput.Seq` and therefore into `Hold.Seq`, `offers.seq`, `offer_id`, and `DriverOffered.seq`.
- `ReserveDriverInput.DistanceM` = `Candidate.DistanceM` returned by `FindCandidates` (CHANGES.md C02).
- Never reuse a `seq`.

### 3. Internal state (`state.go`)

```go
type wfState struct {
    in              ride.RideInput
    status          string        // ride.Status* or internal ones below
    sub             string        // SEARCHING | OFFERING | CONFIRMING | EXPIRING (contract, C03)
    searchRound     int
    seq             int           // per-ride offer counter (C01)
    mode            string        // "auto" | "manual"; initially "auto"
    tried           []int         // attempt order (deterministic); becomes Exclude
    current         *ride.Hold    // pending offer
    answerResult    string        // ASSIGNED | REJECTED | LOST, filled by the answer-offer handler
    assigned        *ride.Hold    // confirmed hold (driver ON_TRIP)
    cancelRequested bool
    cancelReason    string
    completeIn      *ride.CompleteInput
    fareCents       int
    handlerErr      error         // fatal error from a handler (activity exhausted)
    fatalErr        error         // fatal error from the main loop (handlers return to the caller)
}
```

Internal statuses (never written to the database, they appear only in the Query): `ARRIVING`, `STARTING`, `COMPLETING`, `CANCELLING`. The `EXPIRING` substate is part of the contract (C03): the loop decided to expire and no acceptance can go through anymore.

`s.status` starts at `REQUESTED` and only becomes `MATCHING` when the first `ReserveDriver` returns a `Hold` (mirrors `rides.status`, CHANGES.md C10).

Query `state` returns `ride.RideState{Status: s.status, Sub: s.sub, Round: s.searchRound, CurrentOffer: s.current, DriverID: s.assigned.DriverID (0 se nil), Mode: s.mode}`. There is no `Version` (CHANGES.md C06): the workflow does not know `rides.version`; the dashboard uses the database version.

### 4. Activity options (`options.go`)

```go
var nonRetryable = []string{ride.ErrTypeDriverTaken, ride.ErrTypeFenceLost, ride.ErrTypeInvalidState} // "ErrDriverTaken", "ErrFenceLost", "ErrInvalidState"

func defaultAO() workflow.ActivityOptions {
    return workflow.ActivityOptions{
        TaskQueue:              ride.TaskQueue,
        StartToCloseTimeout:    5 * time.Second,
        ScheduleToCloseTimeout: 20 * time.Second,
        RetryPolicy: &temporal.RetryPolicy{
            InitialInterval:        200 * time.Millisecond,
            BackoffCoefficient:     2,
            MaximumAttempts:        5,
            NonRetryableErrorTypes: nonRetryable,
        },
    }
}

// ReserveDriver covers the debug pause (temporal.md, CHANGES.md C05).
func reserveAO() workflow.ActivityOptions {
    o := defaultAO()
    o.StartToCloseTimeout = 60 * time.Second
    o.ScheduleToCloseTimeout = 90 * time.Second
    return o
}

func chargeAO() workflow.ActivityOptions {
    o := defaultAO()
    o.ScheduleToCloseTimeout = 10 * time.Minute
    o.RetryPolicy.MaximumAttempts = 0        // unlimited (bounded by ScheduleToClose)
    o.RetryPolicy.MaximumInterval = 30 * time.Second
    return o
}

func isType(err error, typ string) bool {
    var ae *temporal.ApplicationError
    return errors.As(err, &ae) && ae.Type() == typ
}
```

The errors `ErrDriverTaken` and `ErrFenceLost` reach the workflow wrapped in `*temporal.ActivityError`; `errors.As` unwraps them.

**`execMust`** (re-execution of activities whose result the workflow needs to know so as not to leave a driver stuck):

```go
// Executes the activity; if it fails with a retryable error after exhausting the RetryPolicy,
// sleeps 2 s (workflow.Sleep) and executes again, up to 3 executions in total.
// Non-retryable errors (list above) return immediately.
func execMust(ctx workflow.Context, name string, in any, out any) error
```

Use `execMust` for: `CreateRide`, `ReserveDriver` (with `reserveAO`), `ExpireOffer`, `RejectOffer`, `ConfirmRide`, `MarkArrived`, `MarkStarted`, `ReleaseDriver`, `CompleteRide`, `CancelRide`, `MarkNoShow`, `MarkNoDriver`, `SetMode`. Since every activity is idempotent (B05/B06), re-executing is safe: the re-execution finds the effect already applied and returns the same result. **Do not** use it for `FindCandidates` (error → round without candidates) nor `ChargePayment` (its own policy, `chargeAO`).

The debug pause (C05) requires nothing from the workflow: it only holds `ReserveDriver` (max. 60 s, within the 60 s `StartToClose`); the delayed reservation ends with `ErrDriverTaken` and the loop proceeds to the next candidate.

If `execMust` fails definitively at a point with no alternative (e.g.: `CreateRide`, `CompleteRide`, `CancelRide`), the workflow ends with that error (failure visible in Temporal UI, `ERROR` log with `ride_id`).

### 5. Registration (start of the workflow, before any activity)

1. `ctx = workflow.WithActivityOptions(ctx, defaultAO())`.
2. `s.status = REQUESTED`.
3. `workflow.SetQueryHandler(ctx, ride.QueryState, ...)`.
4. `workflow.SetUpdateHandlerWithOptions(ctx, name, handler, workflow.UpdateHandlerOptions{Validator: v})` for the 6 Updates.
5. `s.mode = "auto"` (the initial mode of `rides.mode`).

Register **before** `CreateRide`: a `cancel` may arrive right after the start.

### 6. Validators (`validators.go`, no I/O, no mutation)

Rejection = `errors.New(codigo)` with `Error()` exactly equal to the code. The order of the checks matters (state before distance).

| Update | Rejects `offer_not_current` / `invalid_state` when | Rejects `too_far` when |
|---|---|---|
| `answer-offer` | `s.status != MATCHING` **or** `s.sub != OFFERING` (includes `CONFIRMING` and `EXPIRING`) **or** `s.cancelRequested` **or** `s.current == nil` **or** `in.OfferID != s.current.OfferID` **or** `in.DriverID != s.current.DriverID` → `offer_not_current` (C03) | — |
| `arrived` | `s.status != ASSIGNED` → `invalid_state` | `geo.Haversine(in.At, s.in.Pickup) > s.in.Timing.ArrivalTolM` |
| `start` | `s.status != ARRIVED` → `invalid_state` | — |
| `complete` | `s.status != IN_PROGRESS` → `invalid_state` | `geo.Haversine(in.At, s.in.Dest) > s.in.Timing.ArrivalTolM` |
| `cancel` | `s.status` outside {`REQUESTED`, `MATCHING`, `ASSIGNED`, `ARRIVED`} → `invalid_state` (includes `CANCELLING`, `ARRIVING`, `STARTING`, `IN_PROGRESS`, `COMPLETING` and terminal states) | — |
| `set-mode` | `s.status` is terminal (`COMPLETED`, `CANCELLED`, `NO_SHOW`, `NO_DRIVER`) **or** `in.Mode` outside {`auto`, `manual`} → `invalid_state` | — |

Notes:
- `s.cancelRequested` in the `answer-offer` validator is necessary because cancellation **does not** change `sub` (the loop is what expires the offer). Without this, an acceptance after cancellation would be accepted.
- UpdateIDs are chosen by the caller (`OfferID`, `{ride_id}:arrived`, `{ride_id}:start`, `{ride_id}:complete`, `{ride_id}:cancel`, `{ride_id}:mode:{n}`); Temporal deduplicates by UpdateID, so the handler does not need to deduplicate.

### 7. Handlers (`handlers.go`)

Rule 1 of `temporal.md`: **the first line changes the state**, before any `ExecuteActivity`/`Await`. Rule 2: the handler only returns after the effect.

```text
answer-offer(in):
    s.sub = CONFIRMING                      # first line; the offer timer no longer expires
    hold = *s.current
    if in.Accepted:
        err = execMust(ConfirmRide, hold)
        if err == nil:
            s.assigned = &hold
            if !s.cancelRequested: s.status = ASSIGNED
            s.answerResult = ASSIGNED
        elif isType(err, "ErrFenceLost"):
            err = execMust(ExpireOffer, hold)  # C04: PENDING offer → EXPIRED, OfferExpired; release affects 0 rows
            if err != nil: s.handlerErr = err; s.sub = SEARCHING; return err
            s.answerResult = LOST
        else:
            s.handlerErr = err; s.sub = SEARCHING; return err   # workflow will fail (see loop)
    else:
        err = execMust(RejectOffer, hold)
        if err != nil: s.handlerErr = err; s.sub = SEARCHING; return err
        s.answerResult = REJECTED
    s.sub = SEARCHING                       # releases the loop
    return {Status: s.answerResult}

arrived(in):
    s.status = ARRIVING
    err = execMust(MarkArrived, {RideID, At: in.At})
    if err: s.status = ASSIGNED; return err
    s.status = ARRIVED
    return {Status: ARRIVED}

start():
    s.status = STARTING
    err = execMust(MarkStarted, {RideID})
    if err: s.status = ARRIVED; return err
    s.status = IN_PROGRESS
    return {Status: IN_PROGRESS}

complete(in):                               # temporal.md rule 5, CHANGES.md C08
    s.status = COMPLETING; s.completeIn = &in
    err = execMust(ReleaseDriver, {RideID, Hold: *s.assigned})
    if err: s.fatalErr = err; return err
    out, err = execMust(CompleteRide, {RideID, DistM: in.DistM, DurS: in.DurS})
    if err: s.fatalErr = err; return err
    s.fareCents = out.FareCents; s.status = COMPLETED   # releases the body for ChargePayment
    return {Status: COMPLETED, FareCents: s.fareCents}  # responds before ChargePayment

cancel(in):
    s.cancelRequested = true; s.cancelReason = in.Reason; s.status = CANCELLING
    Await(s.status == CANCELLED || s.fatalErr != nil)        # the loop compensates and calls CancelRide
    if s.fatalErr: return s.fatalErr
    return {Status: CANCELLED}

set-mode(in):                               # temporal.md rule 6, CHANGES.md C11
    prev = s.mode; s.mode = in.Mode                  # first line
    err = execMust(SetMode, {RideID, Mode: in.Mode})   # rides.mode, ride:{id}:mode, RideModeChanged
    if err: s.mode = prev; return err
    return {Mode: in.Mode}
```

`answer-offer`, `arrived`, `start`, `complete` and `set-mode` execute the activities **inside the handler** (the contract requires `complete` to respond after `ReleaseDriver` + `CompleteRide`). `cancel` only signals; the **main loop** executes the compensation and `CancelRide` (compensations stay in one place). `ChargePayment` runs in the main body, after the `complete` response.

### 8. Main loop (`workflow.go`)

```text
execMust(CreateRide, in)                    # failure → return err
# s.status remains REQUESTED until the first reservation (C10)
if s.cancelRequested: goto cancel

for s.searchRound = 1 .. Timing.MaxRounds:
    if s.cancelRequested: goto cancel
    s.sub = SEARCHING
    radius = Timing.SearchRadiiM[min(s.searchRound-1, len-1)]
    cands, err = ExecuteActivity(FindCandidates, {RideID, Pickup, RadiusM: radius,
                                                  Exclude: copy(s.tried), Limit: 10})
    if err: log WARN; cands = []
    if len(cands) == 0:                     # C09/C30: waits RoundBackoff (3 s / TIME_WARP), except on the last round
        if s.searchRound < Timing.MaxRounds:
            AwaitWithTimeout(Timing.RoundBackoff, s.cancelRequested)   # interruptible by cancel
        continue
    for cand in cands:
        if s.cancelRequested: goto cancel
        s.tried = append(s.tried, cand.DriverID)
        s.seq++                             # C01: seq per ride
        expiresAt = workflow.Now(ctx).Add(Timing.OfferTimeout)
        hold, err = execMust(ReserveDriver /* reserveAO */, {RideID, DriverID: cand.DriverID,
                             Round: s.searchRound, Seq: s.seq, ExpiresAt: expiresAt,
                             DistanceM: cand.DistanceM})
        if err: continue                    # ErrDriverTaken (expected) or exhausted failure (log WARN)
        if s.status == REQUESTED: s.status = MATCHING   # ReserveDriver wrote MATCHING (C10)
        s.current = &hold; s.sub = OFFERING; s.answerResult = ""
        wait = max(0, expiresAt - workflow.Now(ctx))
        _ = AwaitWithTimeout(wait, s.sub != OFFERING || s.cancelRequested)
        if s.sub == OFFERING:               # timer expired OR cancel arrived (including during the reservation)
            s.sub = EXPIRING                # synchronous (C03): a later acceptance receives offer_not_current
            execMust(ExpireOffer, hold)     # exhausted failure → s.fatalErr; return
            s.current = nil
            if s.cancelRequested: goto cancel
            continue
        Await(s.sub != CONFIRMING)          # handler finished ConfirmRide(+ExpireOffer if LOST)/RejectOffer
        s.current = nil
        if s.handlerErr: s.fatalErr = s.handlerErr; return s.fatalErr
        switch s.answerResult:
            ASSIGNED: if s.cancelRequested: goto cancel   # cancel in CONFIRMING: compensates
                      goto assigned
            LOST:     continue                            # the handler already called ExpireOffer (C04)
            REJECTED: continue
    # end of round without success (no backoff: only a round without candidates waits)
if s.cancelRequested: goto cancel
execMust(MarkNoDriver, {RideID, Rounds: Timing.MaxRounds})
s.status = NO_DRIVER; s.sub = ""
goto end

assigned:
    s.sub = ""
    Await(s.status == ARRIVED || s.cancelRequested)    # ARRIVING is handled in the handler
    if s.cancelRequested: goto cancel
    ok = AwaitWithTimeout(Timing.ArrivalWait, s.status != ARRIVED || s.cancelRequested)
    if !ok:                                            # no-show
        s.status = NO_SHOW                             # synchronous: start/cancel become invalid_state
        execMust(ReleaseDriver, {RideID, Hold: *s.assigned})
        execMust(MarkNoShow, {RideID, DriverID: s.assigned.DriverID})
        goto end
    if s.cancelRequested: goto cancel
    Await(s.status == COMPLETED || s.cancelRequested || s.fatalErr != nil)  # the complete handler does ReleaseDriver + CompleteRide
    if s.fatalErr: return s.fatalErr
    if s.cancelRequested: goto cancel                  # possible if start failed and went back to ARRIVED
    # COMPLETED: the handler already responded; ChargePayment in the main body (C08)
    ExecuteActivity(ctxCharge, ChargePayment, {RideID, AmountCents: s.fareCents})   # chargeAO
    goto end

cancel:
    s.status = CANCELLING (if not already)
    var driverID *int
    if s.assigned != nil:
        execMust(ReleaseDriver, {RideID, Hold: *s.assigned}); driverID = &s.assigned.DriverID
    execMust(CancelRide, {RideID, Reason: s.cancelReason, DriverID: driverID})
    s.status = CANCELLED
    goto end

end:
    workflow.Await(ctx, func() bool { return workflow.AllHandlersFinished(ctx) })
    return nil   (or s.fatalErr)
```

Mandatory points:

- **CONFIRMING / EXPIRING rule** (C03): the timer only expires the offer if `s.sub` is still `OFFERING` when the loop wakes up. If the acceptance arrived earlier (even at the last instant), the handler has already set `CONFIRMING` and the loop waits for the result. If the loop woke up with `OFFERING`, it sets `EXPIRING` **in the same task**, before scheduling `ExpireOffer`; an acceptance that arrives while `ExpireOffer` runs (or afterwards) is rejected with `offer_not_current` by the validator.
- **Cancel in OFFERING**: the validator accepts it (status `MATCHING`); from that instant on, the `answer-offer` validator rejects acceptances (`cancelRequested`, C03); the loop wakes up, expires the offer (`OfferExpired`), and cancels **without** `ReleaseDriver` (`DriverID = nil`); `RideCancelled.driver_id` is omitted (C12).
- **Cancel in REQUESTED** (before the first offer, including during `RoundBackoff`): `AwaitWithTimeout` wakes up and the loop cancels without a driver.
- **Cancel in CONFIRMING**: the validator accepts it (status `MATCHING`); the in-flight acceptance finishes. If `ConfirmRide` won, the `answer-offer` handler responds `ASSIGNED` (which is true) but does not change `status` to `ASSIGNED`; the loop compensates with `ReleaseDriver` + `CancelRide{DriverID: &id}` and `cancel` responds `CANCELLED`. If it returned `LOST`, it cancels without a driver.
- **Cancel in ASSIGNED/ARRIVED**: `ReleaseDriver` + `CancelRide{DriverID}`.
- **No-show**: the `ArrivalWait` timer counts from `ARRIVED`; `start` before it ends cancels the no-show.
- **Completion** (C08): the `complete` handler executes `ReleaseDriver` → `CompleteRide` and responds (with `FareCents`); afterwards the main body executes `ChargePayment`, which can remain in retry for up to 10 min without holding the HTTP response. The workflow only finishes after `ChargePayment`.
- **Mode** (C11): `set-mode` can arrive in any non-terminal status; the workflow does not use the mode to decide anything (the Processor is the one that reads it, via `ride:{id}:mode`), it only exposes it in the Query.
- Always wait for `AllHandlersFinished` before returning (the SDK warns about unfinished handlers).
- `Exclude` is a **copy** of `s.tried` at the time of the call.

### 9. Determinism

- Only `workflow.Now`, `workflow.Sleep`, `workflow.AwaitWithTimeout`, `workflow.NewTimer`; no `time.Now`, `time.Sleep`, native goroutines, `rand`, maps iterated to decide order, I/O, or mutable global variables.
- Logs via `workflow.GetLogger(ctx)` with `ride_id` (and `driver_id`/`offer_id` when present).
- No Prometheus metrics here (the matching histogram is observed in the activities, B05).

## Metrics and logs

- No Prometheus metrics in the workflow (replay would generate duplicate counts). Matching metrics live in B05 (`rm_ride_matching_seconds`, `rm_worker_offers_total{result}`, etc.).
- Logs (`workflow.GetLogger`, replay-safe): `INFO` on each status transition (`ride_id`, `from`, `to`); `INFO` per offer (`offer_id`, `driver_id`, `seq`, `round`, `result` ∈ `assigned|rejected|lost|expired|taken`); `INFO` on `set-mode` (`mode`); `WARN` when `FindCandidates` fails or `ReserveDriver` is exhausted; `ERROR` on `fatalErr`.

## Acceptance criteria

- [x] `RideWorkflow` registered under the name `RideWorkflow` works with activities registered **by name only** (no import of `internal/ride/activities`).
- [x] The 6 Updates (including `set-mode`) and the `state` Query registered before `CreateRide`.
- [x] Validators without I/O, exact codes (`offer_not_current`, `invalid_state`, `too_far`) in `err.Error()`.
- [x] Every handler changes the state on the first line; `complete` responds after `ReleaseDriver` + `CompleteRide` and before `ChargePayment`; `cancel` only returns after `CancelRide`.
- [x] `ReserveDriverInput.Seq` = per-ride counter (C01), `Round` = search round (radius), `DistanceM` of the candidate (C02).
- [x] `s.status` stays `REQUESTED` until the first `Hold` (C10); `RoundBackoff` between rounds without candidates (C09).
- [x] `answer-offer` validator rejects in `CONFIRMING`, `EXPIRING`, and with cancellation requested (C03); `LOST` calls `ExpireOffer` before responding (C04).
- [x] Activity options exactly as in `temporal.md`: default 5 s / 20 s; `ReserveDriver` 60 s / 90 s; `ChargePayment` with 10 min and unlimited attempts; non-retryable `ErrDriverTaken`, `ErrFenceLost`, `ErrInvalidState`.
- [x] `state` Query without `Version`, with `Mode` (C06).
- [ ] `testsuite` tests covering all scenarios from "How to test", passing with `go test ./internal/ride/workflow/... -race` — **fora de escopo nesta entrega**: `AGENTS.md` e a instrução do coordenador definem testes automatizados como fora de escopo; nenhum `*_test.go` foi criado e nenhuma dependência de teste foi adicionada ao `go.mod`. Os cenários do "How to test" ficam registrados como pendência para validação em B08/integração.
- [x] `golangci-lint` clean; no use of `time.Now`/`time.Sleep`/`go` in the package (except tests) — verificado por inspeção e pelo lint; não há arquivos de teste no pacote.

## How to test

```bash
go test ./internal/ride/workflow/... -race -count=1
make lint
```

Suggested structure: `testsuite.WorkflowTestSuite` + `env := s.NewTestWorkflowEnvironment()`. Register each activity by name with a function of the correct signature (the body never runs):

```go
env.RegisterActivityWithOptions(func(context.Context, ride.ReserveDriverInput) (ride.Hold, error) { panic("mock") },
    activity.RegisterOptions{Name: ride.ActReserveDriver})
env.OnActivity(ride.ActReserveDriver, mock.Anything, mock.Anything).Return(holdA, nil).Once()
```

Send Updates with `env.RegisterDelayedCallback(func(){ env.UpdateWorkflow(name, updateID, &testsuite.TestUpdateCallback{OnAccept, OnReject, OnComplete}, args...) }, d)`. Non-retryable errors in the mocks: `temporal.NewNonRetryableApplicationError("x", "ErrFenceLost", nil)`. Use `Timing{OfferTimeout: 10s, MaxRounds: 3, SearchRadiiM: []float64{1000, 2000}, ArrivalWait: 300s, ArrivalTolM: 100, RoundBackoff: 3s}`.

Mandatory scenarios (one `Test*` each):

1. **Happy path**: `FindCandidates → [A]`, `ReserveDriver → holdA` (input with `Round=1`, `Seq=1`, `DistanceM` of the candidate); acceptance at 2 s → `ASSIGNED`; `arrived` (20 m from pickup) → `ARRIVED`; `start` → `IN_PROGRESS`; `complete{At: destino, DistM: 5000, DurS: 600}` → `{COMPLETED, FareCents: 2150}` (`CompleteRide` mock returns 2150). Verify the order of the calls `ReleaseDriver` → `CompleteRide` → `ChargePayment{AmountCents: 2150}` (record the order in a slice inside the `.Run(...)`), and the workflow finishes without error.
2. **Timeout and next candidate**: `[A, B]`; no response → `ExpireOffer(holdA)` at `OfferTimeout`; `ReserveDriver` for B with `Seq = 2` and `Round = 1` (same round); acceptance from B → `ASSIGNED`.
3. **Acceptance at the last instant vs. timer**: acceptance at `OfferTimeout - 1ms` → `ASSIGNED` and `ExpireOffer` **never** called. Variant: acceptance at `OfferTimeout + 1ms` → rejected `offer_not_current`, `ExpireOffer` called once.
4. **Rejection**: `Accepted=false` → result `REJECTED`, `RejectOffer(holdA)` once, proceeds to B.
5. **LOST** (C04): `ConfirmRide` → `ErrFenceLost` → `ExpireOffer(holdA)` called **before** the Update responds `LOST` (order recorded in the `.Run`); `ReserveDriver(B)` with `Seq = 2` afterwards.
6. **Driver taken**: `ReserveDriver(A)` → `ErrDriverTaken`; `ReserveDriver(B)` with `Seq = 2`; no `ExpireOffer` for A; Query shows `Status=REQUESTED` while no `Hold` has been obtained.
7. **Cancel during OFFERING**: cancel at 3 s → `ExpireOffer(holdA)`, `CancelRide{DriverID: nil}`, without `ReleaseDriver`; response `CANCELLED`; later acceptance → `offer_not_current`.
7b. **Acceptance after cancel, before the loop expires** (C03): `ExpireOffer` mock with `.After(2*time.Second)`; cancel at 3 s and acceptance of the current offer at 3 s + 1 ms → acceptance rejected `offer_not_current` by the validator (`cancelRequested`), `ConfirmRide` **never** called.
8. **Cancel during CONFIRMING**: `ConfirmRide` mock with `.After(2*time.Second)`; cancel sent 1 s after the acceptance → acceptance responds `ASSIGNED`, cancel responds `CANCELLED`, calls `ReleaseDriver(holdA)` and `CancelRide{DriverID: &A}`.
9. **Cancel in ASSIGNED** (and variant in `ARRIVED`): `ReleaseDriver` + `CancelRide{DriverID: &A}`.
10. **No-show**: `arrived` and nothing else → after `ArrivalWait`, `ReleaseDriver` and `MarkNoShow{DriverID: A}`; `start` sent afterwards → `invalid_state`.
11. **No driver**: `FindCandidates` empty in all rounds → `MarkNoDriver{Rounds: 3}`; radii received `1000, 2000, 2000` (last one repeated); `FindCandidates` calls at `t = 0, 3 s, 6 s` (`RoundBackoff`, C09) and `MarkNoDriver` right afterwards, at `t = 6 s` (no wait after the last round, C30; `env.Now()`); Query shows `Status=REQUESTED` throughout the search (C10). Variant with candidates: `Exclude` of round 2 contains those tried in round 1 and there is no wait between rounds with candidates.
12. **Duplicate Updates by UpdateID**: the same acceptance (same `UpdateID = offer_id`) sent twice → `ConfirmRide` executed once (`.Once()`), both receive `ASSIGNED`. The same for `{ride_id}:complete`. If the `testsuite` version does not deduplicate by UpdateID, record it in "Implementer notes" and leave the equivalent test for B08 integration (dev server).
13. **Validators** (table in `validators_test.go`, calling the pure functions): `arrived` at 150 m → `too_far`; `arrived` in `MATCHING` → `invalid_state`; `start` in `ASSIGNED` → `invalid_state`; `complete` far away → `too_far`; `complete` in `ARRIVED` → `invalid_state`; `cancel` in `IN_PROGRESS`/`CANCELLING`/`COMPLETED` → `invalid_state`; `cancel` in `REQUESTED` → accepted; `answer-offer` with wrong `OfferID` or `DriverID`, with `sub = CONFIRMING/EXPIRING`, or with `cancelRequested` → `offer_not_current`; `set-mode` in `COMPLETED`/`NO_DRIVER` or with invalid mode → `invalid_state`.
14. **Query `state`**: during the offer returns `Status=MATCHING, Sub=OFFERING, CurrentOffer=holdA, Mode="auto"` (the struct has no `Version`).
15. **Exhausted failure of `ExpireOffer`** (mock always returns a retryable error) → 3 executions and the workflow finishes with an error.
16. **Acceptance during EXPIRING** (C03): no response until `OfferTimeout`; `ExpireOffer` mock with `.After(2*time.Second)`; acceptance sent at `OfferTimeout + 500ms` (with `ExpireOffer` running) → `offer_not_current`, Query shows `Sub=EXPIRING` in that interval, `ConfirmRide` never called.
17. **`complete` responds before payment** (C08): `ChargePayment` mock with `.After(30*time.Second)` → the `OnComplete` callback of the `complete` Update receives `{COMPLETED, 2150}` before `ChargePayment` finishes (compare `env.Now()` in the callback with the end of the mock); the workflow only finishes afterwards.
18. **`set-mode`**: Update `set-mode{Mode:"manual"}` with UpdateID `{ride_id}:mode:1` in `ASSIGNED` → `SetMode{RideID, Mode:"manual"}` called once, response `{Mode:"manual"}`, Query `Mode="manual"`; second Update `{ride_id}:mode:2` with `auto` → new call; `SetMode` with exhausted error → response with error and Query returns to the previous mode.
19. **`ReserveDriver` with its own options**: the test checks (via `env.SetOnActivityStartedListener` or inspection of `activity.GetInfo` in the mock) `StartToCloseTimeout = 60s` and `ScheduleToCloseTimeout = 90s` for `ReserveDriver`, 5 s / 20 s for the others.

## Pitfalls

- **Do not** change `sub` in the `cancel` handler: the loop is what decides to expire. But the `answer-offer` validator needs to look at `cancelRequested`.
- **Ordering within the same workflow task**: when the timer and the Update arrive together, the SDK delivers the Update to the handler before the loop resumes; therefore test 3 with `-1ms` should yield `ASSIGNED`. Do not "fix" this with extra logic.
- Forgetting to set `EXPIRING` before `ExpireOffer` allows an already expired offer to be accepted.
- `AwaitWithTimeout` with duration ≤ 0 returns immediately; compute `wait` from `expiresAt` (the reservation may have taken a while).
- `execMust` uses `workflow.Sleep`, never `time.Sleep`.
- Passing `s.tried` without copying: the slice may be modified later and the history stores the serialized value anyway, but avoid aliasing.
- `ChargePayment` with `defaultAO` would fail in 20 s; use `chargeAO`. `ReserveDriver` with `defaultAO` would time out during the debug pause (35 s); use `reserveAO`.
- Setting `s.status = MATCHING` right after `CreateRide` contradicts `rides.status` (C10); only after the first `Hold`.
- Calling `ChargePayment` inside the `complete` handler would delay the HTTP response by up to 10 min (C08).
- Do not store `Version` in the Query or try to infer `rides.version` (C06).
- Do not return from the workflow with handlers in progress; use `AllHandlersFinished`.
- `OnActivity` with a string name requires the activity to be registered under that name; otherwise the test fails with "activity not registered".
- Do not import `internal/ride/activities` (it would create a dependency on B05/B06 and break parallelism).

## Implementer notes

- **Identificadores F02**: usei os tipos e constantes existentes em `internal/contracts/ride` (`Status`, `Sub`, `SetModeActInput`, `Reject*`, `ErrType*`, `Act*`, limites de timeout/retry, `RadiusForRound`). Nenhuma alteração em `internal/contracts` foi necessária.
- **Isolamento B05/B06**: o pacote não importa `internal/ride/activities`; todas as atividades são chamadas pelo nome (`ride.Act*`) com os tipos de `internal/contracts/ride`. Registro em `cmd/worker` fica com B07.
- **Estrutura do loop**: `goto` do pseudocódigo foi substituído por uma máquina de fases (`phaseSearch`, `phaseAssigned`, `phaseCancel`, `phaseEnd`) para evitar variáveis declaradas dentro de escopos pulados; a semântica (inclusive compensações em um só lugar) é a mesma.
- **Estados internos** (`ARRIVING`, `STARTING`, `COMPLETING`, `CANCELLING`) são tipados como `ride.Status` e aparecem apenas no Query; `CANCELLING` tem `//nolint:misspell` porque o literal é prescrito pela spec.
- **set-mode**: a tabela de `temporal.md` cita `invalid_mode` como código alternativo, mas a spec desta task ("Rejects ... `in.Mode` outside {auto,manual} → `invalid_state`") é explícita; implementei `invalid_state`. Não houve mudança de contrato.
- **Implementer notes sobre `CHANGES.md`**: o arquivo referenciado pela spec não existe neste repositório; todas as mudanças C01–C12 relevantes estavam descritas na própria task e em `temporal.md`, então nada foi inventado.
- **Arquivos alterados**: apenas `internal/ride/workflow/{workflow,state,handlers,validators,options}.go`. Nenhuma alteração em `go.mod`, `go.sum`, `Makefile` ou `deploy/`.
- **Testes automatizados**: fora de escopo conforme `AGENTS.md` e instrução do coordenador; nenhum teste `testsuite` foi escrito. Como consequência, os 19 cenários de "How to test" não foram executados aqui — registrados como pendência (item de aceitação correspondente mantido desmarcado).
- **Verificações executadas no worktree** (`C:\Users\wakim\Projects\rm-B04`): `gofmt`, `go build ./...`, `go vet ./...`, `go test ./internal/ride/workflow/...` (sem arquivos de teste) e `golangci-lint run ./internal/ride/workflow/...` (**0 issues**). `make lint` (repo inteiro) falha **preexistentemente** em `internal/contracts/api/{admin,doc,errors}.go` com 3 erros de `gofmt` — arquivos fora da lista de "Files" desta task e não modificados por mim; o pacote desta task está limpo.
- **Pendências que exigem infra compartilhada**: nenhum check de "How to test" depende de kind/containers, mas a validação dos cenários de workflow depende de testes automatizados (fora de escopo). Não rodei `make up/down`, `kubectl`, `helm`, `kind` ou `docker build`.