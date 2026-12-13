---
id: E03
title: Fault injection from the panel
track: extras
status: review
assignee: subagent-E03
depends_on: [E07]
contracts: [http-api.md, config.md]
---

## Context

`web/panel/src/features/sim/chaos.tsx` only displays `make chaos-*` commands to copy. There is no way to inject application faults and watch the system recover from the UI.

## Objective

A small faults package with runtime toggles, exposed by the Ride API under `DEV_MODE`, controllable from the panel tests tab.

## Scope

In:
- `internal/platform/faults`: a thread-safe registry, no-op when empty.
- Fault kinds: `pg_latency`, `valkey_latency`, `kafka_pause`, `http_error`.
- Ride API admin routes `GET/POST/DELETE /v1/dev/faults` (DEV_MODE only).
- Hooks around the Ride API's pgx, valkey and produce paths.
- A faults card in the panel tests tab.

Out:
- Faults in other services (document that they only affect the Ride API pod).
- Cluster-level chaos (the `make chaos-*` commands stay as they are).

## Files

- `internal/platform/faults/**` (new)
- `internal/rideapi/**`, `cmd/rideapi/**`
- `web/panel/src/features/sim/**`, `web/panel/src/lib/contracts.ts`
- `docs/contracts/http-api.md`, `docs/contracts/config.md`

## Specification

- Registry entry: `{kind, value_ms, probability, expires_at}`; `latency(kind)` returns the sleep duration, `shouldFail(kind)` a boolean. Empty registry must add zero allocations on the hot path (check a length first).
- `POST /v1/dev/faults` body `{"kind":"pg_latency","value_ms":500,"probability":1,"ttl_s":60}`; `GET` returns the active entries; `DELETE` clears one kind or all.
- Panel: toggles for 500 ms / 2 s latency on Postgres and Valkey, 50% HTTP errors, and a reset button; show the active faults returned by the API.
- Metrics `rm_faults_active{kind}` (gauge) and `rm_faults_injected_total{kind}`.

## Acceptance criteria

- [x] With `pg_latency=2s`, Ride API requests take ~2 s longer and the panel shows the active fault.
- [x] With `http_error=50%`, roughly half of the requests fail and the metric moves.
- [x] With no faults, behavior is unchanged.
- [x] Contracts updated.
- [x] `go build ./...`, `golangci-lint run` and `pnpm --dir web/panel build` pass.

## How to test

Cluster up, panel, tests tab, toggle each fault and request a ride.

## Pitfalls

- Never let a fault break the workflow itself: only the Ride API HTTP path is faulted.
- Fault TTLs must expire on their own.

## Implementer notes

**What was built**

- `internal/platform/faults`: thread-safe registry keyed by kind. Writers copy the map under a mutex and swap an `atomic.Pointer` snapshot; readers only load the pointer and check its length, so an empty registry adds no lock and no allocation on the hot path. Entries expire lazily by `expires_at`; `List` filters them and the `rm_faults_active{kind}` collector evaluates them at scrape time, so a TTL expires without a background goroutine. `rm_faults_injected_total{kind}` is incremented only when a fault actually applies.
- Ride API: `GET/POST/DELETE /v1/dev/faults` registered only under `DEV_MODE`. All three return `200 {"faults":[...]}` with the active list; `POST` defaults `probability` to 1 and `ttl_s` to 60 (range 1–3600), `DELETE` takes `?kind=` or clears all. They require the `ops` token, like the other Ride API admin routes (`/v1/dev/token` is the only unauthenticated one).
- Hooks: every `pgStore` query (`PassengerExists`, `GetRide`, `GetOffer`, `Snapshot`), every Valkey call of `valkeyPositions` (`DriverPos`, `TripProgress`) and `SimWarpReader.Warp`, plus an HTTP middleware for `http_error` placed after authentication. The middleware exempts `/v1/dev/faults` and `/v1/dev/token`, so an injected HTTP error can never lock the operator out of clearing it.
- Panel: `faults-card.tsx` in the tests tab with toggles for Postgres 500 ms/2 s, Valkey 500 ms/2 s, HTTP errors 50%, a reset button and the active entries (kind, value, probability and remaining TTL). New server functions in `features/sim/server.ts` and types in `lib/contracts.ts`.

**Deviations and decisions**

- `kafka_pause` is a valid kind in the registry/API/contract, but the Ride API has no Kafka produce path in this codebase, so nothing calls `faults.Wait(ctx, faults.KafkaPause)` today. The hook helper is ready for a producer; this is documented in `http-api.md`.
- `http_error` answers `500 injected_fault` (not one of the generic errors) so the panel can tell an injected error from a real dependency failure.
- `docs/contracts/CHANGES.md` was updated with C35 even though it is not in "Files": TODO.md and AGENTS.md require every contract change to be recorded there.
- One-word addition outside "Files": `'DELETE'` in the method union of `web/panel/src/server/rideapi.ts`, needed by the clear action.

**Validation**

- `go build ./...`: passes.
- `golangci-lint run`: 0 issues. Note: this Windows checkout has `core.autocrlf=true`, so every Go file arrives with CRLF and the gofmt formatter flags even untouched packages (for example `internal/geo`) on a fresh checkout. The run above was done after normalizing line endings to LF in the working tree (no content change; git diff stays empty).
- `pnpm lint`, `pnpm typecheck` and `pnpm build` in `web/panel`: pass.
- Registry behavior checked with a scratch program (removed afterwards): empty registry is a no-op, a 100 ms entry sleeps 100 ms only for its kind, the entry disappears after its TTL, 50% probability failed 493/1000 calls and the two metrics moved as expected.
- The manual "How to test" (cluster up, panel, toggle each fault and request a ride) was not run: no kind cluster is available in this environment.
