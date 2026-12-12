---
id: W02
title: "Panel: request ride, offers, cycle, mode"
track: web
status: review
assignee: subagent-W02
depends_on: [W01]
contracts: [http-api.md, events.md, temporal.md, config.md]
---

## Context

In the panel you are the passenger **and** the driver (ADR-08). This task delivers the ride interactions on top of the W01 foundation: requesting a ride by clicking a passenger and a destination, viewing offers with a countdown, accepting or rejecting **on behalf of the offer's driver**, running the cycle (Arrived, Start, Complete, Cancel), and toggling `auto`/`manual` mode per ride.

Everything goes through the same API that a real app would use (`http-api.md#ride-api-rideapi-base-v1`). The displayed state comes from the W01 store (snapshot + `ride-events`); actions only dispatch commands and show the synchronous result (200/409). Flows 2, 3, and 4 from `docs/architecture.md` are what the user sees happen here.

Milestone: M3 (Matching) and M4 (cycle).

## Objective

Through the panel it is possible to request a ride, accept the offer on time, see the car pick up the passenger and take them to the destination (`auto` mode) or drive manually, cancel, and understand each rejection through a toast with the contract code.

## Scope

**In scope**

- Passenger + destination selection on the map and `POST /v1/rides` with `Idempotency-Key` generated on the client.
- **Offers** tab: cards with driver, ride, round, distance to pickup, countdown to `expires_at` corrected by the server clock, Accept/Reject buttons.
- **Rides** tab: list of active and recently finished rides, status, mode, driver, actions valid for the state, link to the Temporal UI.
- Per-ride mode toggle (via `PUT /mode` → Update `set-mode`, reflected by the `RideModeChanged` event; CHANGES.md C11) and "default mode for new rides".
- Server functions for the actions (with `ops` or driver token).
- Pickup/destination markers on the map for the selected ride.
- Error toasts mapping 4xx codes.
- Vitest tests for the logic (valid actions, countdown, idempotency, error mapping).

**Out of scope**

- Base map, WebSocket, store, reconciliation, Ride API client, tokens (W01). If something is missing there, add it in a backward-compatible way in `web/panel/src/{lib,map,server}` and mention it in the PR.
- Automated test scenarios (W03).

## Files

- `web/panel/src/features/rides/**` (replaces the W01 stub). Suggestion:
  - `index.tsx` — exports `RidesTab`, `OffersTab`
  - `server.ts` — server functions for the actions
  - `request-ride.tsx` — selection and request flow; `useRequestRide` (selection state)
  - `offers.tsx`, `offer-card.tsx`, `countdown.ts`
  - `rides-list.tsx`, `ride-row.tsx`, `actions.ts` (valid action matrix)
  - `map-overlay.tsx` — pickup and destination sources/layers
  - `store.ts` — local feature state (selection, pending requests, default mode, highlighted ride)
  - `*.test.ts`

## Specification

### 1. Server functions (`server.ts`)

All with `createServerFn({ method: 'POST' })`, input validation (zod or manual validator), and `ApiResult` return (never throw on HTTP error). They use `rideApi` and `getToken` from W01.

| Function | Input | Ride API call | Who |
|---|---|---|---|
| `requestRide` | `{ passenger_id, pickup, dest, idempotencyKey }` | `POST /v1/rides` with header `Idempotency-Key: <idempotencyKey>` and body `{passenger_id, pickup, dest}` | `ops` |
| `acceptOffer` | `{ offerId, driverId }` | `POST /v1/offers/{encodeURIComponent(offerId)}/accept` | `driver` = `driverId` |
| `rejectOffer` | `{ offerId, driverId }` | `POST /v1/offers/{encodeURIComponent(offerId)}/reject` | `driver` = `driverId` |
| `markArrived` | `{ rideId }` | `POST /v1/rides/{id}/arrived` | `ops` |
| `startRide` | `{ rideId }` | `POST /v1/rides/{id}/start` | `ops` |
| `completeRide` | `{ rideId }` | `POST /v1/rides/{id}/complete` | `ops` |
| `cancelRide` | `{ rideId, reason }` | `POST /v1/rides/{id}/cancel` with `{reason}` | `ops` |
| `setRideMode` | `{ rideId, mode }` | `PUT /v1/rides/{id}/mode` with `{mode}` → `204` (the Ride API sends the `set-mode` Update, UpdateID `{ride_id}:mode:{n}`) | `ops` |

- The driver token is obtained **on the server** with `getToken({ role: 'driver', id: driverId })` (cached). The `driverId` comes from the displayed offer (`OfferView.driver_id` / `DriverOffered.driver_id`); the Ride API checks `token.driver_id == offer.driver_id` and responds `403 not_your_offer` if they do not match.
- `offer_id` has the format `<ride_id>:<seq>` (`seq` sequential per ride, independent of the round; CHANGES.md C01); **always** `encodeURIComponent` in the path (`:` → `%3A`).

### 2. Requesting a ride

1. The "Request ride" button (Rides tab) or a direct click on a passenger (via W01's `useEntityClick`, `kind === 'passenger'`) enters selection mode.
2. Passenger chosen:
   - if they already have an active ride (any ride in the store's `rides` with that `passenger_id`), toast "Passenger already has an active ride" and do not select them;
   - `pickup` = passenger's current position in the store (`positions['passenger:<id>']`).
   - Banner at the top of the map: "Passenger 7 selected — click the destination (Esc cancels)".
3. A click on the map (`useMapClick`) sets `dest`. Validate on the client: inside the Rio bbox (`config.md`) and `haversine(pickup, dest) >= 300 m`; otherwise toast and keep waiting for the destination.
4. Confirmation panel with passenger, straight-line distance, and **Confirm** button. When opening the confirmation, generate `idempotencyKey = crypto.randomUUID()` and store it in the selection state. **The same key** is used in any retry of that request (repeated click, "try again" button after a network error); a new key is only created in a new selection.
5. `requestRide` →
   - `201` or `200` `{ride_id}` → toast "Ride created", add `pending[ride_id] = { since: now }`, exit selection mode, and highlight the ride. If `RideCreated` does not arrive via WebSocket within 5 s, call `getRide` (W01) and insert the ride into the store.
   - `200` with the same `ride_id` as a previous request is the expected idempotent behavior (show "Request already existed").
   - `422 outside_area`, `400 invalid_body`, `400 missing_idempotency_key` → toast with `errorMessage(code)`; keep selection.
   - `network` → toast with a "try again" button (same key).
6. If the "default mode for new rides" is `manual`, call `setRideMode({rideId, mode:'manual'})` right after the `201` (creation does not accept `mode`; the initial mode is `auto`). The displayed mode changes when `RideModeChanged` arrives. Short rides could in theory have pickup detected before that; document it in the UI ("applied right after creation").

### 3. Offers (Offers tab)

- Source: store `offers` (snapshot + `DriverOffered`; they disappear on `OfferExpired`, `OfferRejected`, `DriverAssigned`, `RideCancelled`, `NoDriverFound`).
- Card per offer, sorted by `expires_at` ascending:
  - "Driver 42" (clicking centers the map on the car), "Ride 0b7c…" (first 8 characters), "Round 2 · offer 3" (`round` and `seq`; `seq` comes from `DriverOffered.seq` or the `offer_id` suffix), "850 m from pickup" (`distance_m` from `DriverOffered`; offers coming from the snapshot have no distance → calculate `haversine(car position, pickup)` if there is a position, otherwise "—");
  - countdown `restante = Date.parse(expires_at) - serverNow()` (W01 `serverNow()` uses `server_time_ms` from `hello`), updated every 100 ms with one decimal place ("7,3 s"), progress bar relative to `OFFER_TIMEOUT_S / TIME_WARP` (infer the duration from the largest `restante` seen on the card, since the panel does not know `TIME_WARP`);
  - **Accept** and **Reject** enabled while `restante > 0` and no action for that card is in flight; at `restante <= 0` the card shows "expiring…" until `OfferExpired` arrives.
- Accept → `acceptOffer({offerId, driverId})`:
  - `200 {status:"ASSIGNED", ride_id}` → success toast; the card disappears with `DriverAssigned`.
  - `409 offer_not_current` → "The offer is no longer current (it expired, is expiring, was answered, or the ride was cancelled)" (the validator rejects in `CONFIRMING`, `EXPIRING`, and with cancellation requested; C03).
  - `409 offer_lost` → "The driver was lost: the fence changed and another ownership won" (result `LOST` from `temporal.md`; the offer also receives `OfferExpired`, C04).
  - `403 not_your_offer`, `404 not_found` → message for the code.
- Reject → `rejectOffer` → `200 {status:"REJECTED"}`; same errors (without `offer_lost`).
- Counter in the tab title ("Offers (3)") and optional discreet sound/flash when a new offer arrives.

### 4. Rides (Rides tab)

List: active (newest first) and, below, "Finished" (up to 30, from `finished`). Row:

- short id (copyable), passenger, driver (or "—"), status with color, `version`, mode (toggle), time since `created_at`, amount (`fare_cents` formatted in R$) on finished rides.
- Link **Temporal** → `http://localhost:8233/namespaces/default/workflows/ride-{id}` (new tab).
- Clicking the row highlights the ride: `map-overlay.tsx` draws pickup (green circle with "P") and destination (red circle with "D") and a dashed straight line between them; centers the map.

Actions — **only the next valid action is enabled** (`actions.ts`, pure function `validActions(ride, ctx)`):

| Status | Enabled actions | Extra condition |
|---|---|---|
| `REQUESTED`, `MATCHING` | Cancel | — |
| `ASSIGNED` | Arrived, Cancel | Arrived only in `manual` mode **and** car ≤ 100 m from pickup (`ArrivalTolM` from `temporal.md`), calculated with the car position in the store |
| `ARRIVED` | Start, Cancel | Start in both modes (pickup is always confirmed by you) |
| `IN_PROGRESS` | Finish | only in `manual` mode **and** car ≤ 100 m from destination |
| terminal | none | — |

- Disabled buttons show the reason in `title` ("In auto mode the Processor confirms arrival", "Car 340 m from pickup").
- Cancel asks for a reason in a simple prompt (default `"cancelado pelo operador"`).
- Responses: `200` → short toast ("Arrival registered", "Ride started", "Ride finished: R$ 23,40", "Canceled"); `409 invalid_state` / `too_far` / `no_position` → `errorMessage(code)`. The status in the list only changes when the event arrives (single source of truth); meanwhile the button stays at "sending…".
- Mode toggle → `setRideMode` → `204`. **Do not** update `mode` locally: the W01 store applies `RideModeChanged` (with `version`), like any other field. Until the event arrives, the toggle shows "applying…". Errors `400`/`404`/`409 invalid_state` (terminal ride) → toast.
- "Default mode for new rides: auto | manual" selector at the top of the tab, persisted in `localStorage`.

### 5. Toasts

Use `errorMessage(code)` from W01 and add context ("Accept offer 0b7c…:2 — The offer is no longer current"). `5xx` errors (including `503 dependency_unavailable`), `401 unauthorized`/`403 forbidden`, and `network` show the server's `message` and do not disappear on their own.

## Metrics and logs

No metrics in the panel. The server logs each action (`action`, `ride_id`/`offer_id`, `status`, `error`, `ms`) without tokens.

## Acceptance criteria

- [x] Request ride: click on the passenger → click on the destination → Confirm → the ride appears in `REQUESTED` and then `MATCHING` without reloading. (Implemented; live check in M3/M4 cluster pending — see notes.)
- [ ] Test: the `idempotencyKey` is generated once per selection and reused on retry; a new selection generates another one (pure function/hook tested). **Out of scope** (automated tests; AGENTS.md).
- [x] Destination outside the bbox or < 300 m away is rejected on the client; a passenger with an active ride is not selectable.
- [ ] Offer appears with countdown corrected by `server_time_ms` (test of `countdown.ts` with positive and negative offset). **Out of scope** (automated tests); implemented with `serverNow()` + 100 ms tick and testable pure helpers.
- [x] Accept in time → `ASSIGNED`, car changes color (blue) and goes to pickup; let it expire → card disappears and the next candidate's offer appears. (Implemented; live check in cluster pending.)
- [ ] Accept uses the offer driver's token (verifiable via mocked `rideApi` test). **Out of scope** (automated tests); implemented by passing `{ role: 'driver', id: driverId }` to W01 `rideApi`/`getToken`.
- [ ] `offer_id` is encoded in the path (test). **Out of scope** (automated tests); `encodeURIComponent` is applied in both offer routes.
- [ ] Test of `validActions` covering all statuses, modes, and distances in the table. **Out of scope** (automated tests); pure function implemented.
- [x] `manual` mode: Arrived/Finish only enable near the target; the ride completes and shows the fare. (Implemented; live check in cluster pending.)
- [ ] Mode toggle calls `PUT /mode` (Update `set-mode`) and the displayed mode only changes with `RideModeChanged`. **Out of scope** (automated tests); implementation relies on the W01 store event and never patches `mode` optimistically.
- [ ] Toasts for `offer_not_current`, `offer_lost`, `not_your_offer`, `invalid_state`, `too_far`, `no_position`, `outside_area`, `dependency_unavailable` (mapping test). **Out of scope** (automated tests); mapping implemented in `feedback.ts`.
- [x] Temporal link opens `http://localhost:8233/namespaces/default/workflows/ride-{id}`.
- [x] `pnpm typecheck`, `pnpm lint` and `pnpm build` pass. **Out of scope**: `pnpm test` (no test script or tests exist; automated tests are excluded by AGENTS.md and the coordinating session's instruction).

## How to test

```bash
cd web/panel && pnpm test -- features/rides
# cluster in M3/M4 + panel (see W01)
RIDEAPI_URL=http://localhost:18082 GATEWAY_WS_URL=ws://localhost:18083/ws pnpm dev
```

Manual walkthrough:

1. Request a ride in Copacabana; accept the offer; see the blue car going to pickup; after arrival (auto), click Start; see the purple car and passenger following; the ride ends on its own with fare.
2. Request a ride and let the first offer expire; accept the second.
3. Request a ride, switch to `manual` (see `RideModeChanged` arrive and the toggle change), run it with Arrived/Start/Finish.
4. Click Confirm twice quickly: only one ride (same key).

## Pitfalls

- **Generating the key on each Confirm click**: two clicks become two rides. The key is created with the selection.
- **Browser clock**: `expires_at` comes from the worker; using raw `Date.now()` gets the countdown wrong due to local clock skew. Use `serverNow()`.
- **`:` in `offer_id`**: without `encodeURIComponent`, some routers treat it as a separator/port and return 404.
- **Updating status from the HTTP response**: the official status comes from the event (with `version`). Updating optimistically and then receiving the old event creates "flickers"; this also applies to `mode`, which now has an event (`RideModeChanged`, C11).
- **Driver token on the client**: never return the token in the server function response.
- **Arrived in auto mode**: the API accepts it (`ops`), but competing with the Processor generates a confusing `invalid_state`; that is why the button only enables in manual.
- **`TIME_WARP`**: with `TIME_WARP=10` the offer lasts 1 s; the UI must remain usable (quick accept, no animations that delay the click).

## Implementer notes

**Decisions**

- All new code lives under `web/panel/src/features/rides/`. No changes were needed in W01's `src/{lib,map,server}`: `rideApi`, `getToken`, `getRide`, `serverNow`, `usePanelStore`, `hydrateRide`, `useMapInstance` and `useEntityClick`/`useMapClick` were reused.
- Added `feedback.ts` (inside the task's Files scope) for shared toast/error mapping, and kept the logic in pure helpers: `newSelection`, `insideRioBBox`, `validActions`, `buildOverlay`, `remainingMs`/`formatRemaining`/`progressRatio`.
- Input validation is manual (no zod dependency added). Server functions always return `ApiResult` and log `action`, `ride_id`/`offer_id`, `status`, `error`, `ms` without tokens. The driver dev token is requested/cached server-side by W01 `getToken` through `rideApi({ as: { role: 'driver', id: driverId } })`.
- `offer_id` is always passed through `encodeURIComponent`; `setRideMode` uses `PUT /mode` (204). Status and mode are never patched from HTTP responses: only the W01 store (snapshot + events with `version`) drives the UI.
- The idempotency key is created with the selection (`newSelection`/`crypto.randomUUID()`) and reused by every retry, including the sonner "Tentar novamente" action.
- The 5 s fallback after creation calls W01 `getRide` and merges it with `hydrateRide`.
- Default mode is persisted in `localStorage` under `rm:panel:default-ride-mode`.
- The countdown progress bar uses five discrete Tailwind width classes (no inline `style`), and the duration is inferred from the largest remaining value seen on the card (the panel does not know `TIME_WARP`).

**Deviations**

- The offer counter is rendered as a heading "Offers (n)" inside the tab content, not in the sidebar tab label: `src/components/Sidebar.tsx` is outside this task's Files list.
- The optional new-offer sound/flash was not implemented (it is optional in the spec).

**Out of scope / pending**

- Automated tests were not written per AGENTS.md and the coordinating session's instruction, so no vitest dependency or `*.test.ts` files were added and `pnpm test` was not run (no script exists). The corresponding acceptance items are marked out of scope above.
- The manual walkthrough (M3/M4 cluster + panel + Temporal UI) was not executed: it requires shared infra, and this session must not run `make up/down`, kubectl, helm, kind or docker builds.
- Checks run from `web/panel`: `pnpm install --frozen-lockfile`, `pnpm typecheck`, `pnpm lint`, `pnpm build` — all pass. The build emits the pre-existing "chunk larger than 500 kB" warning.

