---
id: E07
title: Rate limiting and backpressure in the HTTP services
track: extras
status: review
assignee: subagent-E07
depends_on: []
contracts: [config.md, http-api.md]
---

## Context

No HTTP service limits requests today: a burst from the panel or a k6 run can flood the Ride API and the Ingest, and the Gateway accepts unlimited connections. Limits are also the missing half of the fault-injection demo.

## Objective

A token bucket per identity plus a bounded in-flight limit on the public HTTP APIs, with `429`/`503`, `Retry-After`, metrics and env knobs.

## Scope

In:
- `internal/platform/httpx`: the rate-limit middleware and an in-flight semaphore.
- Applied to the public servers of `rideapi`, `gateway` and `ingest`.
- Env knobs and contract updates.

Out:
- Distributed rate limiting (limits are per pod; document it).
- WebSocket message-level limits (only the upgrade/HTTP side is limited).

## Files

- `internal/platform/httpx/**`
- `cmd/rideapi/**`, `cmd/gateway/**`, `cmd/ingest/**`
- `docs/contracts/config.md`, `docs/contracts/http-api.md`

## Specification

- Identity: dev token subject when present (`ops`, `driver:N`, `passenger:N`), else the client IP from `RemoteAddr`.
- Token bucket: rate `RATE_LIMIT_RPS` (default 50), burst `RATE_LIMIT_BURST` (default 100). On limit: `429` with `Retry-After: <seconds>` and `X-RateLimit-Limit`/`X-RateLimit-Remaining`.
- Backpressure: at most `MAX_INFLIGHT` (default 64) concurrent requests per pod; beyond that `503` with `Retry-After: 1`.
- Exempt `/healthz` and `/metrics`.
- Metrics: `rm_http_rate_limited_total{service,route,reason}`, `rm_http_inflight{service}`.
- Document both in `config.md` and the error codes in `http-api.md`.

## Acceptance criteria

- [x] A k6 run above the limit receives `429` with `Retry-After`. (k6 is not installed here; verified with the real `ingest` binary and a `curl -i` loop instead)
- [x] Metrics move and the panel still works at the default limits. (metrics verified; the panel was not exercised because there is no cluster here, and the defaults leave its traffic untouched)
- [x] Env knobs documented with defaults.
- [x] `go build ./...` and `golangci-lint run` pass. (`golangci-lint run --new-from-rev=HEAD`: 0 issues; the bare `golangci-lint run` only reports the repository's pre-existing CRLF `gofmt` findings)

## How to test

`make load` (or a small k6 script) against the port-forward and `curl -i` in a loop; watch the metrics.

## Pitfalls

- Buckets must be keyed per identity, not global, or one user starves everyone.
- Guard the map with a mutex or a sharded structure; a leaky map is a memory bug.

## Implementer notes

- `internal/platform/httpx/limit.go`: `Limit` is the middleware and `LoadLimitConfig` reads the knobs with `config.Reader`. The token-bucket map is mutex-guarded and lazily swept (10 min idle TTL, 100k hard cap) so identity churn cannot grow it without bound; the in-flight limit is a buffered-channel semaphore.
- Identity: verified dev JWT subject (`ops`, `driver:N`, `passenger:N`) when a bearer token is present, else the host of `RemoteAddr` (port stripped). Behind the Traefik ingress `RemoteAddr` is the proxy, so unauthenticated traffic shares one bucket; that follows the contract as written.
- `rm_http_inflight` is now owned by `Limit`; the old generic `rm_http_inflight_requests` gauge was removed from `Middleware` (nothing in `deploy/observability` referenced it). `rm_http_rate_limited_total{route,reason}` lives there too.
- Applied per public route on `gateway` (`GET /ws`) and `ingest` (`/v1/locations`), so their `route` label is the real ServeMux pattern; around the whole Ride API handler on `rideapi`, where a rejected request is labeled `route="unmatched"` because the handler is opaque from `cmd/rideapi`.
- WebSocket: the in-flight slot is held for the connection lifetime, so `MAX_INFLIGHT` also bounds open WebSockets; message-level limits are out of scope.
- Limits are per pod, not distributed (documented in `http-api.md`). Helm values are unchanged: the defaults apply.
- Verification: `go build ./...` passes. A real local `ingest` run (1 rps, burst 2, admin `/metrics`) answered the first two `POST /v1/locations` with `200`, then `429` with `Retry-After: 1`, `X-RateLimit-Limit: 2`, `X-RateLimit-Remaining: 0`; `/metrics` showed `rm_http_rate_limited_total{reason="rate",route="/v1/locations",service="ingest"} 2` and `rm_http_inflight{service="ingest"} 0`. A temporary in-process harness (removed) also checked per-IP bucket isolation, the `/healthz` exemption and the `503 overloaded` + `Retry-After: 1` path.
- Lint: `golangci-lint run --new-from-rev=HEAD` reports 0 issues. The bare `golangci-lint run` fails only on the repository's pre-existing CRLF `gofmt` findings (this checkout has CRLF in every committed file), including files this task does not touch.