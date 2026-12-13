---
id: E05
title: Temporal Search Attributes for rides
track: extras
status: review
assignee: subagent-E05
depends_on: []
contracts: [temporal.md, config.md]
---

## Context

Rides are only findable in Temporal by WorkflowID (`ride-{ride_id}`). Search Attributes make them queryable by status, passenger and driver in the Temporal UI and the visibility API.

## Objective

Register and maintain Search Attributes on every `RideWorkflow` and expose a DEV_MODE search endpoint.

## Scope

In:
- Attribute registration (cluster + code).
- Upsert on every state transition.
- `GET /v1/dev/rides/search?query=` in the Ride API.

Out:
- Replacing the Postgres snapshot.
- Panel UI.

## Files

- `internal/platform/temporalx/**`
- `internal/ride/workflow/**`
- `cmd/worker/**`
- `internal/rideapi/**`, `cmd/rideapi/**`
- `deploy/infra/temporal/**`
- `docs/contracts/temporal.md`

## Specification

- Attributes, exactly: `RideStatus` (Keyword), `PassengerID` (Keyword), `DriverID` (Keyword), `RideID` (Keyword).
- Cluster registration: idempotent `temporal operator search-attribute create --name RideStatus --type Keyword ...` from a Helm hook Job; document that the dev server loses them on reset.
- Workflow: set `RideID` and `PassengerID` on start; update `RideStatus` on every state change (`REQUESTED`, `MATCHING` is not a status: use the ride status values of the contract) and `DriverID` when assigned, with `workflow.UpsertTypedSearchAttributes`.
- Ride API: `GET /v1/dev/rides/search?query=RideStatus="ASSIGNED"` (DEV_MODE only) returns `[{workflow_id, run_id, status, attributes}]` using `client.ListWorkflow`.
- Document the attribute names and one example query in `temporal.md`.

## Metrics and logs

`rm_rideapi_search_total{result}`.

## Acceptance criteria

- [ ] Attributes exist in the namespace.
- [ ] A ride is queryable by `RideStatus` and `PassengerID` in the Temporal UI.
- [ ] The dev endpoint returns the same rides.
- [x] `temporal.md` updated.
- [x] `go build ./...` and `golangci-lint run` pass. (`go build ./...` and `go vet` pass; `golangci-lint run --new-from-rev=HEAD ./...` reports 0 issues. The full run still reports pre-existing `gofmt` errors on CRLF Go files that this task does not touch.)

## How to test

Request a ride and run the query in the Temporal UI and via the endpoint.

## Pitfalls

- Search attributes are per namespace and per cluster; the registration must be idempotent.
- `UpsertSearchAttributes` (untyped) is deprecated: use the typed API.

## Implementer notes

**What was done**

- `internal/platform/temporalx/searchattributes.go`: the four attribute names and their typed `Keyword` keys (`RideStatusKey`, `PassengerIDKey`, `DriverIDKey`, `RideIDKey`). `internal/contracts/ride` is not in "Files", so the keys live in the shared platform package.
- `internal/ride/workflow`: `setStartAttrs` writes `RideID`, `PassengerID` and `RideStatus=REQUESTED` before `CreateRide`; `setStatus` mirrors every contract status into `RideStatus`; `setDriverAttr` writes `DriverID` when the offer is confirmed. All through `workflow.UpsertTypedSearchAttributes`.
- `internal/rideapi`: `Temporal.SearchRides` uses `client.ListWorkflow` (100 per page, at most 1000 executions), the `GET /v1/dev/rides/search` route is registered only with `DEV_MODE=true`, and `rm_rideapi_search_total{result}` counts `ok`, `invalid_query` and `error`.
- `deploy/infra/temporal/search-attributes/`: minimal Helm chart with a `pre-install,pre-upgrade` hook Job using `temporalio/admin-tools:1.32.3`. It waits for the frontend, lists the attributes and creates the missing ones, tolerating "already exists". `deploy/kind/dev.sh` installs the release right after `temporal --wait` and uninstalls it in `down`.
- `docs/contracts/temporal.md`: new "Search Attributes" section with the names, types, setter, example query, dev endpoint and metric.

**Decisions**

- Attribute values are Keyword strings: `PassengerID` and `DriverID` are decimal strings, `RideID` is the ride UUID (not the `ride-` workflow id).
- `RideStatus` uses the contract `Status` values, including `MATCHING` (`ReserveDriver` sets `rides.status=MATCHING`). The internal transitional statuses (`ARRIVING`, `STARTING`, `COMPLETING`, cancel in progress) are never exposed.
- The dev endpoint keeps the normal auth middleware, so it needs an `ops` token (like the snapshot route); `POST /v1/dev/token` remains the only unauthenticated route.
- The endpoint returns the workflow execution status (`Running`, `Completed`, ...) in `status`; the ride status is in `attributes.RideStatus`.

**Deviations / open items**

- `http-api.md` was not updated because the task's "Files" lists only `temporal.md`; the endpoint is documented there. If the HTTP contract must list it, it is a one-row addition.
- The cluster checks (attributes in the namespace, query in the UI, endpoint returning the same rides) were not run: this session did not touch the shared kind cluster. Everything is in place for `make up` (or `helm upgrade --install temporal-search-attributes deploy/infra/temporal/search-attributes -n rm-infra`) followed by a ride request.
- Search attributes are per namespace/cluster and a dev-server reset loses them; the hook Job re-registers them on the next deploy. Until then a ride start fails its workflow task with "no mapping defined for search attribute" (documented in `temporal.md` and the Temporal README).