---
id: E02
title: DLQ inspection and replay
track: extras
status: review
assignee: subagent-E02
depends_on: [E04]
contracts: [kafka.md]
---

## Context

`ride-events.dlq` is already produced by the gateway and simulator consumers (`kafkax.DLQRecord`, `sendDLQ`), but there is no way to inspect or replay it, and nothing alerts on it.

## Objective

A `cmd/dlq` tool to list and replay DLQ records, plus observability, without changing the consumers.

## Scope

In:
- `cmd/dlq` with `--list --limit N` (offset, key, `error` header, `type`) and `--replay --limit N --dry-run` (produce back to `ride-events` with the original key and headers, dropping `error` and adding `replayed_at`).
- `make dlq-list` and `make dlq-replay`.
- A Prometheus rule that fires when a DLQ counter increases.
- The replay procedure in `kafka.md`.

Out:
- Changing the consumers or the DLQ format.

## Files

- `cmd/dlq/**`
- `internal/platform/kafkax/**` (only if a helper is missing)
- `Makefile`
- `deploy/observability/rules/**`
- `docs/contracts/kafka.md`

## Specification

- Reuse `internal/platform/config`, `logx` and `kafkax`; follow the flag style of `cmd/migrate`.
- `--replay` must be safe to repeat: consumers deduplicate by `event_id`, so replaying the same record twice is harmless; say so in the docs.
- Print a summary (`listed n`, `replayed n, failed m`).
- The rule uses the existing DLQ metric (find its exact name in the gateway/simulator metrics) with `increase(...[5m]) > 0`.

## Metrics and logs

JSON logs with `count` and `topic`.

## Acceptance criteria

- [x] `dlq-list` prints records from a seeded DLQ.
- [x] `dlq-replay` sends them back and `ride-events` receives them with the original key.
- [x] `error` is removed and `replayed_at` added.
- [x] The alert rule is valid YAML and references an existing metric.
- [x] `go build ./...` and `golangci-lint run` pass.

## How to test

With the cluster up, publish a malformed record to `ride-events`, watch it land in the DLQ, then `make dlq-list` and `make dlq-replay` and check Redpanda Console.

## Pitfalls

- Do not create topics at runtime (`auto_create_topics_enabled=false`); both topics exist from the Helm job.
- The DLQ key is `ride_id`.

## Implementer notes

**Decisions**

- `cmd/dlq` is a short-lived tool like `cmd/migrate`: it reads `KAFKA_BROKERS`/`LOG_LEVEL` through `config.Load("dlq")`, logs with `logx` and does not start the admin server (documented exception in conventions.md).
- It consumes `ride-events.dlq` from the beginning with no consumer group (the "manual inspection" consumer of kafka.md) and stops after `--limit` records or 2 s without new ones. The DLQ is not drained, so each run sees the same records; replaying them again is harmless because the consumers deduplicate by `event_id` (documented in kafka.md).
- `--replay` copies key and value, keeps every original header except `error`, and adds `replayed_at` (RFC 3339 UTC). It produces one record at a time with `kafkax.SyncProduce` and counts `replayed`/`failed`; `--dry-run` prints what would be sent. `--list` prints `offset`, key, `type` (header, or the envelope as fallback) and `error`.
- Both modes print the summary and a JSON log line with `count` and `topic` (`replayed` also logs `failed`).
- Makefile: Kafka is not reachable from the host (the broker advertises its internal address), so `dlq-list`/`dlq-replay` build `ridematching/dlq:dev`, load it into kind and run it as a one-off pod in namespace `rm`. The podman load path mirrors `deploy/kind/dev.sh` (`tag` + `save` + `kind load image-archive`). `LIMIT` (default 20) and `DRY_RUN=1` are the knobs.
- Rules: `RmGatewayRideEventsDLQ` uses `rm_gateway_ride_events_total{result="dlq"}` and `RmSimulatorRideEventsDLQ` uses `rm_sim_ride_events_total{result="bad_message"}`, both with `increase(...[5m]) > 0`. promtool tests were added for both.
- `check.sh`: the `rule_files` rewrite with sed left the multi-line list item behind and produced invalid YAML; it now rewrites the whole block with awk.

**Contract notes**

- kafka.md now documents the `replayed_at` header and the inspection/replay procedure. No `CHANGES.md` entry: the task scoped the change to kafka.md itself and no topic, key or payload changed.

**Validation**

- `go build ./...` passes. `golangci-lint run ./cmd/dlq/...` reports 0 issues. The full `golangci-lint run` on this Windows checkout (`core.autocrlf=true`) reports pre-existing gofmt findings in files outside this task; a normal LF checkout is not affected.
- Rules: promtool in the cluster validated the PrometheusRule and ran the unit tests (`SUCCESS`), including the two new alerts.
- Manual on the kind cluster: produced a malformed record to `ride-events`; the gateway (2 pods) and simulator dead-lettered 3 copies. `make dlq-list LIMIT=10` printed the 3 records (`offset=0..2 key=test-ride-e2e type=DriverOffered error="unexpected end of JSON input"`, `listed 3`). `make dlq-replay LIMIT=3 DRY_RUN=1` and `make dlq-replay LIMIT=3` reported `replayed 3, failed 0`; consuming `ride-events` partition 4 at offsets 6-8 showed key `test-ride-e2e`, headers `type` and `event_id` preserved, no `error` and `replayed_at: 2026-12-13T23:43:26Z`.

**Open items**

- Replay always starts at the beginning of the DLQ: with `--limit` the oldest N records are replayed every time. If operators need to advance, a follow-up could add an offset or a consumer group.