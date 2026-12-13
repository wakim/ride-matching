---
id: E06
title: Demonstrable idempotency in the panel
track: extras
status: review
assignee: subagent-E06
depends_on: [E01]
contracts: [http-api.md]
---

## Context

The request dialog keeps an `Idempotency-Key` across retries and the Ride API answers `201` on create and `200` with the same `ride_id` on replay, but the panel hides the difference, so the guarantee is invisible.

## Objective

Let the operator resend the same request with the same key and see that it is deduplicated into the same ride.

## Scope

In:
- Panel server function returning `{status, ride_id}`.
- A "Resend with the same key" control after a request, showing `created` vs `deduplicated (same ride)`.

Out:
- Any change to the dedupe logic in the API (it already works).

## Files

- `web/panel/src/features/rides/request-ride.tsx`
- `web/panel/src/features/rides/server.ts`
- `web/panel/src/features/rides/store.ts`
- `internal/rideapi/rides.go` (only if the status is not surfaced today)
- `docs/contracts/http-api.md` (only a clarifying line if needed)

## Specification

- The key stays the one already stored for the selection (do not rotate it on resend).
- Surface the HTTP status: `201` = created, `200` = deduplicated. Show the ride id in both cases and make clear it is the same ride.
- A second control rotates the key ("New request"), which is the current behavior after success.
- Keep it compact: one line under the submit button.

## Acceptance criteria

- [x] Submitting twice with the same key returns the same ride id and is labeled deduplicated.
- [x] "New request" rotates the key and creates a different ride.
- [x] No API behavior change.
- [x] `pnpm --dir web/panel build` passes.

## How to test

Cluster up, panel, request a ride, resend, compare the ride ids in the panel and in Postgres.

## Pitfalls

- Do not send the key in the body: it is a header.

## Implementer notes

### Panel

- `requestRide` (server function) now returns `{status, ride_id}`; `status` is the Ride API HTTP status (201/200).
- After a successful submit the selection is kept (instead of cleared) so its `Idempotency-Key` can be resent. A compact line under the submit button shows the status as `created` (201) or `deduplicated (same ride)` (200) plus the ride id, with `Resend with the same key` and `New request`.
- `New request` rotates the key in place (`crypto.randomUUID()`) and clears the result line, so the rotation is visible in the `key …` badge and the next submit creates a different ride. Confirm is disabled while a result is shown to avoid two identical resend controls.
- Pending/snapshot fallback and the manual-mode switch only run on 201: on a replay the ride already exists.

### API: the status was not surfaced

- Live check against the cluster: replaying the same key returned `201` twice, not `200`. Root cause: `internal/rideapi/temporal.go` builds `StartWorkflowOptions` without `WorkflowExecutionErrorWhenAlreadyStarted`, so SDK v1.53.0 swallows `WorkflowExecutionAlreadyStarted` and `StartRide` can never report `alreadyStarted`. `rides.go` already mapped `alreadyStarted` to `200`, so it was left untouched.
- One-line fix in `internal/rideapi/temporal.go`, outside this task's Files list (the task allows a status fix; the missing line lives there). Verified with a local `rideapi` from this worktree against the cluster's Temporal/Postgres/Valkey: first request `201`, second `200`, same `ride_id`. The ride was cancelled afterwards.
- The `ridematching/rideapi:dev` image running in the kind cluster predates the fix, so until it is rebuilt/redeployed the panel still receives 201 on replay.

### Not verified

- The browser click-through (request, resend, New request): no browser in this session. `pnpm typecheck`, `pnpm lint`, `pnpm build` and `go build ./...` pass.
- No contract change was needed: `http-api.md` already documents `200` on replay.