---
id: B13
title: "Time warp em tempo real: SimConfig.time_warp, relógio monotônico, timers das rides e painel"
track: backend
status: review
assignee: "orchestrator"
depends_on: [B08, B11, W03]
contracts: [config.md, events.md, http-api.md, temporal.md, valkey.md]
---

## Context

`TIME_WARP` already speeds up the whole simulation, but it is env only and requires a restart (C24). The panel already controls the simulator live through `sim:config` (pause, car speed, fleet size), and this task adds `time_warp` to that control plane so the simulation can be accelerated at runtime without a restart, while keeping the simulated clock monotonic and the ride timers consistent (C34).

## Objective

A control in the panel's Simulator tab that changes the simulation speed (presets 1×, 2×, 5×, 10× plus a 1–60 range), applied to every simulator pod within ≤ 1 s; `sim_ts_ms` never goes backwards; new rides use the current warp for their workflow timers.

## Scope

In:

- `SimConfig.time_warp` in the contract, the Go type and the simulator validation/merge.
- Monotonic segment clock in the simulator.
- Ride API reading `sim:config.time_warp` at ride creation (and for the C17 `complete` fallback).
- Panel control and validation.
- Contract and architecture docs.

Out:

- Changing the `Timing` of rides already in flight (it is baked into `RideInput`).
- `TIME_WARP < 1` (slow motion) and non-integer warps.
- Deploy changes: Helm/Tilt keep `TIME_WARP` as the boot default.
- Automated tests (project rule: build, lint and the manual checks below).

## Files

- `docs/contracts/{http-api,config,events,temporal,valkey,CHANGES}.md`, `docs/architecture.md`
- `internal/contracts/api/simulator.go` (shared type; changed once by the orchestrator)
- `internal/simulator/{clock,engine,simconfig,api,doc}.go`
- `internal/rideapi/**`, `cmd/rideapi/main.go`
- `web/panel/src/lib/contracts.ts`, `web/panel/src/features/sim/{sim-config-form.tsx,server.ts}`

## Specification

### Contract (C34)

- `SimConfig` gains `time_warp`: integer in [1, 60], default `TIME_WARP`. Partial `PUT /v1/sim/config` merges it like the other fields; unknown fields are still rejected.
- `sim_ts_ms` stays `SIM_EPOCH_MS + (now_ms − SIM_EPOCH_MS) × TIME_WARP` while the warp does not change. On a runtime change the clock is **re-anchored** at its current value: it never goes backwards and advances at the new warp from then on.
- `sim:config` is now also read by the Ride API.

### Simulator

- Segment clock (in `clock.go`): anchor `(baseSimMs, baseRealMs, warp)`, initialized to `(SIM_EPOCH_MS, SIM_EPOCH_MS, TIME_WARP)`; `Now(realMs) = baseSimMs + (realMs − baseRealMs) × warp`.
- On a tick, when `cfg.TimeWarp` differs from the current warp: first anchor at the current time with the **old** warp, then switch to the new one.
- `dt = simNow − lastSimNow`; cap `3 × SIM_TICK_MS × warp`; the first tick after boot uses the nominal `SIM_TICK_MS × warp /
  1000`. Paused ticks keep updating `lastSimNow`.
- `DefaultSimConfig` uses `c.TimeWarp`; `Validate` rejects values outside [1, 60]; `MergeJSON` accepts `time_warp`; `changedFields` reports it.
- A restart resets the anchor to the env formula and the poller re-applies `sim:config` within 1 s (documented: `sim_ts_ms` can go backwards across a restart, as before).

### Ride API

- New dependency that reads `sim:config` (`valkeyx.KeySimConfig`) and returns `time_warp`, falling back to the boot `TIME_WARP` when the key is missing, invalid or Valkey fails (sampled warning log).
- At ride creation, rescale the boot `Timing` by `bootWarp / currentWarp` for `OfferTimeout`, `ArrivalWait` and `RoundBackoff` (`MaxRounds`, `SearchRadiiM` and `ArrivalTolM` unchanged). Guard `currentWarp >= 1`.
- The C17 `complete` fallback uses the current warp instead of the boot one.
- The worker keeps not reading `TIME_WARP`.

### Panel

- `SimConfig` interface gains `time_warp: number`.
- Validation: integer in [1, 60]. `diff` includes `time_warp`.
- Control in the Simulator card: 1×/2×/5×/10× preset buttons (applied immediately, like the pause button) plus a 1–60 range that goes with **Apply**.
- The note about `TIME_WARP` becomes: the env value is the boot default; the runtime value is controlled here.

## Metrics and logs

- No new metric. The simulator keeps logging applied config changes with `time_warp` in `changedFields`.
- Ride API: at most one warning per 30 s when `sim:config` cannot be read (keep the last known value).

## Acceptance criteria

- [x] `go build ./...` passes; `golangci-lint run` passes (on the CRLF Windows checkout it still flags the pre-existing, untouched `internal/simulator/{api,batch,ingest}.go`; `gofmt` on LF copies of every changed file is clean).
- [x] `pnpm typecheck`, `pnpm lint` and `pnpm build` pass in `web/panel`.
- [ ] `PUT /v1/sim/config {"time_warp": 5}` returns 200 with the merged config and persists it in `sim:config`. (needs the cluster)
- [ ] `time_warp` 0, 61 or 2.5 → `400 invalid_body`. (needs the cluster)
- [ ] All simulator pods apply the new warp within ≤ 1 s, and `sim_ts_ms` never decreases when the warp drops. (needs the cluster)
- [ ] A ride created after the change receives `Timing` divided by the new warp; a ride in flight keeps the old `Timing`. (needs the cluster)
- [ ] The panel shows the current warp, applies presets immediately and validates the range. (UI not opened in a browser; only typecheck/lint/build verified)

## How to test

```
go build ./...
golangci-lint run
cd web/panel && pnpm typecheck && pnpm lint && pnpm build
```

Manual (needs the cluster): `make up`, open the panel, set `time_warp` to 10× and watch the cars accelerate; request a ride and check that the offer window is `OFFER_TIMEOUT_S / 10`; drop back to 1× and confirm the map keeps moving (no backwards jump).

## Pitfalls

- **Backwards clock**: if the warp is switched without anchoring first, `sim_ts_ms` goes back and the Processor discards every reading (`dt ≤ 0`) until it catches up. Always anchor with the old warp before changing it.
- **Double scaling**: the Ride API must read the warp once, the worker must keep not reading `TIME_WARP`.
- **Missing key**: `sim:config` may not exist (simulator not deployed) → boot fallback.
- **Env above the range**: a deploy with `TIME_WARP > 60` now fails the simulator boot with a clear message.
- **JSON integer**: a fractional value must be rejected by `json.Unmarshal` into `int`.

## Implementer notes

**Decisions**

- Contract C34 added: `SimConfig.time_warp` is an integer in [1, 60]; `TIME_WARP` stays the boot default. The simulator now fails boot when the env value is outside [1, 60] (other services still only enforce ≥ 1 at boot).
- The simulator clock is a `SegmentClock` (anchor + warp). `SetWarp` anchors at the current value with the **old** warp before switching, so `sim_ts_ms` is continuous and monotonic in both directions. `dt` is capped with the current warp.
- Legacy `sim:config` values (stored before C34, without `time_warp`) are normalized with `WithWarpDefault` in the API (GET/PUT) and in the poller, so an old value cannot invalidate the whole config.
- The Ride API reads `sim:config` once per ride creation (`SimWarpReader`: last known value on failure, boot fallback, warnings sampled every 30 s) and rescales `OfferTimeout`, `ArrivalWait` and `RoundBackoff` by `bootWarp/currentWarp`; the C17 `complete` fallback uses the current warp. The worker still does not read `TIME_WARP`.
- The panel applies the presets immediately (like Pause) and the 1–60 range with the normal Apply; `server.ts` validates the field server-side.

**Deviations**

- Beyond the original file list: `internal/simulator/api.go` (legacy normalization) and `web/panel/src/features/sim/server.ts` (patch allowlist/validation).

**Open items**

- The cluster checks were not executed in this environment (no cluster running).
- Unrelated panel files already modified in the working tree (`features/rides/*`, `lib/reconcile.ts`, `map/layers.ts`, `routeTree.gen.ts`) were left untouched.
