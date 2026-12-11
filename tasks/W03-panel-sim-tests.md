---
id: W03
title: "Panel: simulator controls and tests tab"
track: web
status: todo
assignee: ""
depends_on: [W01]
contracts: [http-api.md, temporal.md, events.md, config.md, database.md]
---

## Context

The project exists to study contention and failures: two requests competing for the same car, duplicate accept, accept at the timer edge, reservation frozen by the debug pause with an expired lock, Valkey restarting. This task gives the panel two tabs to provoke and observe this:

- **Simulator**: reads and changes `SimConfig` (`GET/PUT /v1/sim/config`) and shows `GET /v1/sim/stats` from each pod.
- **Tests**: one-click scenarios that call the same panel API (Ride API, simulator, worker admin), record an event timeline, and give a verdict on the invariant "no driver in two rides", in addition to showing the `make chaos-*` commands (defined by Q01, CHANGES.md C26).

Base: W01 (store, WS client, `rideApi`, `getToken`, `internalFetch`, map context). The scenarios that accept offers reuse the accept logic — but W02's files are not shared: this task has its own server functions.

Milestone: M5 (Quality).

## Objective

Adjust the live simulation and run, from the panel, the four contention scenarios with a verifiable result on screen, without needing a terminal (except the chaos commands, displayed for copying).

## Scope

**In scope**

- `SimConfig` form with validation and partial submission; shortcuts (Pause/Resume, "Few cars").
- Per-pod stats panel (poll).
- Scenario engine (steps, log, timeout, cancellation, verdict) and the scenarios: "Two requests at the same point", "Accept twice", "Accept at second 9,9", "Pause reservations 35 s" (global debug pause, C05).
- Continuous invariant checker on the panel state.
- Cards with `make chaos-valkey`, `make chaos-worker`, `make chaos-relay` (copy, what to expect).
- Own server functions: `getSimConfig`, `putSimConfig`, `getSimStats`, `pauseWorker`, `scenarioRequestRide`, `scenarioAccept`, `scenarioCancel`.

**Out of scope**

- Running `make`/`kubectl` commands from the panel (display only).
- Manual rides and offers (W02).

## Files

- `web/panel/src/features/sim/**` (replaces the W01 stub). Suggestion:
  - `index.tsx` — exports `SimTab`, `TestsTab`
  - `server.ts` — server functions
  - `sim-config-form.tsx`, `sim-stats.tsx`
  - `scenarios/engine.ts` — types `Scenario`, `StepLog`, runner
  - `scenarios/two-requests.ts`, `scenarios/double-accept.ts`, `scenarios/accept-at-edge.ts`, `scenarios/pause-worker.ts`
  - `scenarios/pick.ts` — choosing an isolated car, free passengers, points
  - `invariants.ts` — checks on the store
  - `chaos.tsx`
  - `*.test.ts`

## Specification

### 1. Server functions (`server.ts`)

| Function | Call | Notes |
|---|---|---|
| `getSimConfig()` | `GET {SIMULATOR_URL}/v1/sim/config` | `internalFetch('simulator', …)` |
| `putSimConfig(patch)` | `PUT {SIMULATOR_URL}/v1/sim/config` with the **patch** (only changed fields) | complete `200 SimConfig` response |
| `getSimStats()` | `GET {SIMULATOR_URL}/v1/sim/stats` | returns **one** pod per call (Service ClusterIP balances); the panel aggregates (C24) |
| `pauseWorker({seconds})` | `POST {WORKER_ADMIN_URL}/debug/pause` with `{"seconds": n}` (default 35, 1–60) | `204`; `404` if `DEV_MODE=false`. The pause is global (writes `debug:pause_until_ms` to Valkey), so calling any pod through the Service is enough |
| `scenarioRequestRide({passenger_id, pickup, dest, idempotencyKey})` | `POST /v1/rides` (`ops`, `Idempotency-Key`) | same as W02 |
| `scenarioAccept({offerId, driverId})` | `POST /v1/offers/{encodeURIComponent(offerId)}/accept` (driver token) | also returns measured `server_ms` (`Date.now()` on the server before and after) |
| `scenarioAcceptTwice({offerId, driverId})` | two accept calls **fired together on the server** (`Promise.all`) | prevents browser→server latency from serializing the two calls |
| `scenarioCancel({rideId})` | `POST /v1/rides/{id}/cancel` `{reason:"cenario de teste"}` | cleanup |

All return `ApiResult` (W01), never throw.

### 2. Simulator tab

- Loads `getSimConfig()` on open; form:

| Field | Control | Limits (same as B11) |
|---|---|---|
| `paused` | switch + large "Pause/Resume" button | — |
| `speed_kmh` | slider + number | 5–120 |
| `speed_mode` | select `fixed` / `osrm` | — |
| `speed_jitter` | slider | 0–0,5 |
| `stops` | switch | — |
| `gps_noise_m` | number | 0–50 |
| `active_drivers` | number | 0–`SIM_DRIVERS` (maximum unknown in the panel: accept and show the API's `400 invalid_body`) |
| `active_passengers` | number | same |

- "Apply" sends only the changed fields (diff against the last received `SimConfig`). Success → toast "Applied; all pods in ≤ 1 s" and the form receives the returned `SimConfig`. Error → toast with `message`.
- Shortcuts: "Pause" (`{paused:true}`), "Resume", "Few cars (20)" (`{active_drivers:20}`), "Full fleet" (restores the previous value stored in `localStorage`).
- `TIME_WARP` is not in `SimConfig` (it is an env of several services): read-only in the panel (C24); show fixed text "TIME_WARP is set in the deploy (Tilt/Helm) and requires a restart" — do not edit.
- **Stats**: poll `getSimStats()` every 2 s; since each call lands on a pod, keep a table per `pod` with the last response and its age (`drivers`, `passengers`, `on_trip`, `ticks`, `last_tick_ms` — Unix timestamp in ms — as "1,2 s ago"). A pod with no response for > 30 s is grayed out. Total summed in the footer (approximate; explain in the tooltip).
- The panel's own counters alongside (cars in the viewport, active rides by status, pending offers).

### 3. Scenario engine (`scenarios/engine.ts`)

```ts
interface ScenarioCtx {
  store: PanelStoreApi;                                 // W01 store (read + subscribe)
  waitForEvent(pred: (e: Envelope) => boolean, timeoutMs: number): Promise<Envelope>;
  log(level: 'info' | 'ok' | 'warn' | 'fail', msg: string, data?: unknown): void;
  signal: AbortSignal;                                  // "Stop" button
  serverNow(): number;
}
interface Scenario { id: string; title: string; description: string; expected: string;
                     run(ctx: ScenarioCtx): Promise<'pass' | 'fail' | 'inconclusive'> }
```

- `waitForEvent` subscribes to the `ride_event` events from the W01 store (add a `subscribeEvents(cb)` to W01 in a backward-compatible way if it does not exist) and resolves with the first one that satisfies the predicate, or rejects on timeout.
- One scenario at a time. Each scenario shows: description, what is expected, Run/Stop button, log with relative time (ms), and colored verdict.
- Mandatory **cleanup** in `finally`: cancel rides created by the scenario that are still in `REQUESTED`/`MATCHING`/`ASSIGNED`/`ARRIVED`; restore changed `SimConfig`.
- Scenario Idempotency-Keys with prefix `scenario-<id>-` + UUID (makes them easier to find in the database and in Temporal).
- Scaled timeouts: the panel does not know `TIME_WARP`; use generous timeouts (60 s for offer, 5 min for cycle) and show elapsed time.

### 4. Scenarios

**4.1 Two requests at the same point** (`two-requests`)

Objective: two simultaneous requests with nearly identical pickups next to **a single** available car. Demonstrates lock + fence: only one request gets that car.

1. Choose (`pick.ts`) an available car `d` (without `driverStatus`, with a position) whose nearest available neighbor is > 1000 m away (first-round radius, `SEARCH_RADII_M`). If none exists, offer the button "Reduce to 20 cars and try" (`putSimConfig({active_drivers:20})`, wait 35 s — `DRIVER_STALE_S` = 30 — and search again).
2. Choose two passengers without an active ride. `P` = position of `d` shifted 30 m; `P2` = `P` shifted 5 m. Destination for both: a point ~2 km away (another passenger).
3. Fire the two `scenarioRequestRide` calls with `Promise.all`.
4. Accept policy during the scenario: automatically accept any `DriverOffered` for these two rides (via `scenarioAccept`), recording each offer (`driver_id`, `seq`, `round`).
5. Wait for both rides to reach `ASSIGNED` or `NO_DRIVER` (timeout 3 min).
6. Verdict `pass` if: exactly one ride ends with `driver_id == d`; the other got another driver or `NO_DRIVER`; **at no point** were there two simultaneous pending offers for `d` (calculated from the timeline of `DriverOffered`/`OfferExpired`/`OfferRejected`/`DriverAssigned`); the invariant checker (§5) did not fire. Otherwise `fail`, with the excerpt from the timeline.

**4.2 Accept twice** (`double-accept`)

1. Create a ride (free passenger, destination ~2 km away) and wait for the first `DriverOffered`.
2. `scenarioAcceptTwice({offerId, driverId})`.
3. Acceptable results: both `200 {status:"ASSIGNED"}` (Temporal deduplicates the Update by `UpdateID = offer_id`) **or** one `200` and the other `409 offer_not_current`. Never 5xx, never two `200` responses with different statuses.
4. Wait 3 s and count `DriverAssigned` events for that ride seen by the panel (deduplicated by `event_id`): it must be exactly 1.
5. Cleanup: cancel the ride.

**4.3 Accept at 9.9 seconds** (`accept-at-edge`)

1. Create a ride and wait for `DriverOffered`.
2. Calculate `alvo = Date.parse(expires_at) - 100 ms` on the server clock; schedule the click for `alvo - rttEstimado/2` (estimate RTT with a lightweight call beforehand, e.g. `getSimConfig`). Show how much time remained at send and the arrival `server_ms`.
3. Acceptable, mutually exclusive outcomes:
   - `200 ASSIGNED` → then `DriverAssigned` must follow and **never** `OfferExpired` for that offer;
   - `409 offer_not_current` → `OfferExpired` must arrive (or have already arrived) and the ride proceeds to another candidate;
   - `409 offer_lost` → acceptable (lost fence); the offer must not become `ASSIGNED` and receives `OfferExpired` (the workflow calls `ExpireOffer` on `LOST`, C04).
   `409 offer_not_current` also covers an accept that arrives while the loop is already expiring the offer (substate `EXPIRING`, C03).
4. `fail` if `DriverAssigned` **and** `OfferExpired` appear for the same offer, or if the car becomes `ON_TRIP` without an `ASSIGNED` ride (checker §5).
5. Repeat N times (field, default 5) and show the count of each outcome. With `TIME_WARP > 1` the window is proportionally shorter: show the actual observed offer duration.

**4.4 Pause reservations for 35 s** (`pause-worker`)

Reproduces the demonstration from `temporal.md#debug-pause` (CHANGES.md C05): the lock in Valkey fails (expires), Postgres decides, and the delayed write receives `ErrDriverTaken`.

1. Choose an isolated car `d` (as in 4.1) and two free passengers.
2. `pauseWorker({seconds: 35})` (show `204`, or the `404` error explaining that it requires `DEV_MODE=true`). The pause is global: every `ReserveDriver`, in any pod, that is between acquiring the lock and the `UPDATE` in Postgres waits until it ends.
3. Create ride A next to `d`. A's `ReserveDriver` acquires `lock:driver:{d}` and freezes: **no** `DriverOffered` arrives (show pause countdown).
4. At ~31 s into the pause (A's 30 s lock has expired), create ride B at the same point and automatically accept B's offers. B acquires `d`'s lock and reaches the pause point.
5. Wait for the end of the pause + 15 s. Verdict `pass` if: exactly one of the two rides received `DriverOffered` for `d` (the other's `ReserveDriver` returned `ErrDriverTaken` and it proceeded to another candidate, another round, or `NO_DRIVER`); there were never two pending offers for `d`; `d` is in at most one active ride; the checker (§5) did not trigger. Show the actual event sequence for study.
6. Scenario text: the outcome narrated in the contract is "B reserves, A receives `ErrDriverTaken`"; since B also passes through the pause point while it is active, A and B wake together and either can win. The scenario evaluates the invariant (a single winner), not which ride won.
7. There is no longer a per-pod pause: do not suggest reducing worker replicas.

### 5. Invariant checker (`invariants.ts`)

Pure function over the store state, re-evaluated on every change (500 ms throttle) and shown at the top of the Tests tab:

- **I1** no `driver_id` appears in more than one active ride with status `ASSIGNED`/`ARRIVED`/`IN_PROGRESS`;
- **I2** no driver with two pending offers;
- **I3** every `ASSIGNED`/`ARRIVED`/`IN_PROGRESS` ride has `driverStatus[driver_id] == 'ON_TRIP'`.

Violation → red banner with the ids and timestamp; it remains recorded until "clear". (It is a panel view, subject to event delay: a violation that disappears in < 2 s appears as "transient".)

### 6. Chaos (`chaos.tsx`)

Cards with the command (copy button), what happens, and what to observe. The `make chaos-*` targets are from Q01 (C26); the panel only displays.

| Command | Effect | What to observe |
|---|---|---|
| `make chaos-valkey` | restarts Valkey: loses locks, GEO, `trip:*`, `sim:config`, `ride:*:mode`, `debug:pause_until_ms` | cars disappear from matching for ~2 s; in-progress rides finish (trips recreated); `SimConfig` returns to the env var defaults |
| `make chaos-worker` | kills a worker pod | workflows continue in another pod; in-flight offers/accepts complete via retry |
| `make chaos-relay` | kills the relay leader | another pod takes over the advisory lock; events may arrive duplicated at the gateway (dedupe by `event_id`) but none are lost |

## Metrics and logs

No metrics in the panel. Each scenario's log can be exported as JSON (the "copy log" button) to attach to issues.

## Acceptance criteria

- [ ] The form loads `SimConfig`, sends only the diff, shows `400 invalid_body` errors; Pause/Resume work and cars stop/resume in ≤ 1 s across all pods.
- [ ] Stats aggregated by `pod` with the age of each response.
- [ ] Test for `pick.ts`: correctly chooses an isolated car (position fixture), returns nothing when there is none; correctly offsets points in meters.
- [ ] Test for `invariants.ts` for I1, I2, I3 with fixed states.
- [ ] Scenario engine test: `waitForEvent` resolves/expires; `finally` runs cleanup even with `Parar`.
- [ ] Tests for the verdicts (pure evaluation functions) of each scenario with fixed timelines: `pass` and `fail` cases from the specification.
- [ ] "Two requests at the same point", "Accept twice", "Accept at 9.9 seconds", and "Pause reservations for 35 s" run against the cluster (M4) and show a verdict.
- [ ] Test for the "Pause reservations for 35 s" verdict with fixed timelines: `pass` with B winning, `pass` with A winning, `fail` with `DriverOffered` for `d` in both rides.
- [ ] Stats aggregated by pod; `TIME_WARP` shown only as text (C24).
- [ ] Chaos commands displayed with a copy button.
- [ ] `pnpm typecheck && pnpm lint && pnpm test && pnpm build` pass.

## How to test

```bash
cd web/panel && pnpm test -- features/sim
RIDEAPI_URL=http://localhost:18082 GATEWAY_WS_URL=ws://localhost:18083/ws \
SIMULATOR_URL=http://localhost:18084 WORKER_ADMIN_URL=http://localhost:18085 pnpm dev
# Simulator tab: pause, change speed; Tests tab: run each scenario
```

## Pitfalls

- **Two accepts serialized by the browser**: two browser `fetch` calls to the same origin can go out together, but each one's server function adds variable latency. Fire the two Ride API calls **on the server** (`scenarioAcceptTwice`).
- **"Isolated car" with stopped but still fresh cars**: when reducing `active_drivers`, deactivated cars remain in GEO and with a valid `last_seen` for up to 30 s; wait that long before choosing.
- **Pause is global** (C05): during the 35 s no ride in the cluster receives a new offer (all reservations freeze). Warn in the UI and do not run other scenarios in parallel.
- **Forgetting to restore `SimConfig`**: the next panel user finds 20 cars. Restore in `finally` and save the previous value.
- **"Teleported" passenger**: in the scenarios boarding is next to the car, not at the passenger's position; the passenger jumps to the car on `TripStarted`. This is acceptable for testing; explain it in the scenario text.
- **Verdict with delayed events**: the gateway delivers live, but there is no ordering between rides; evaluate per ride and by `version`, not by global arrival order.

## Implementer notes

