---
id: E04
title: Redpanda Schema Registry for the domain topics
track: extras
status: review
assignee: subagent-E04
depends_on: []
contracts: [kafka.md, events.md]
---

## Context

`kafka.md` says today: JSON UTF-8, no schema registry. Redpanda ships a Schema Registry, disabled in `deploy/infra/redpanda/values.yaml`. Payload changes are only caught at runtime, if at all.

## Objective

Turn the registry on, version the JSON Schemas of both domain topics in the repo, and validate payloads on produce and consume with a compatibility check.

## Scope

In:
- `schemaRegistry.enabled: true` in the Redpanda values.
- `schemas/locations-value.json` and `schemas/ride-events-value.json` (JSON Schema 2020-12) mirroring `events.md` exactly.
- Registration at boot with compatibility `BACKWARD` (subjects `<topic>-value`).
- Validation before produce (ingest, relay, simulator) and after decode (processor, gateway, simulator): invalid `ride-events` go to the DLQ with an `error` header; invalid `locations` are counted and dropped, as `kafka.md` already defines for undecodable records.
- Metrics and docs.

Out:
- Changing the wire format (stays JSON).
- Avro/Protobuf.

## Files

- `deploy/infra/redpanda/values.yaml`
- `schemas/**`
- `internal/contracts/**`
- `internal/platform/kafkax/**`
- `cmd/ingest/**`, `cmd/relay/**`, `cmd/processor/**`, `cmd/gateway/**`, `cmd/simulator/**` (wiring only)
- `docs/contracts/kafka.md`, `docs/contracts/events.md`
- `go.mod`, `go.sum`

## Specification

- URL from env `SCHEMA_REGISTRY_URL` (default `http://redpanda.rm-infra.svc:8081`); empty disables validation (documented default: enabled).
- A `kafkax.Schema` type: load the local schema at boot, `POST /subjects/<topic>-value/versions` (idempotent: a 409 means the schema already exists) and fetch the latest id.
- Validate with a Go JSON Schema library (`santhosh-tekuri/jsonschema/v6` or equivalent) compiled once at boot.
- Keep the contracts as the source of truth: the JSON Schema files must match `events.md` field by field; note in `kafka.md` that both must change together.
- Metrics: `rm_kafka_schema_invalid_total{service,topic}` and `rm_kafka_schema_registered{subject}`.

## Acceptance criteria

- [ ] Registry enabled and reachable from the cluster.
- [ ] Both schemas registered at boot and visible in Redpanda Console.
- [x] Producing an invalid payload is rejected before hitting Kafka.
- [x] An invalid consumed record follows the existing bad-message path.
- [x] `kafka.md`/`events.md` updated.
- [x] `go build ./...` and `golangci-lint run` pass.

## How to test

Cluster up; `curl http://localhost:<forward>/subjects`; produce one valid and one invalid record; check metrics and the DLQ.

## Pitfalls

- Do not change the JSON encoding or field names.
- Keep registration idempotent: services restart often.

## Implementer notes

**Status: implemented, code-verified; the two cluster acceptance items were not run** (no cluster test in this session, and the shared kind cluster must not be changed while other tasks run in parallel).

Decisions:

- `schemas/` is a Go package (`embed.go`) that embeds both JSON files: the service image is distroless with only the binary, so the schemas must be compiled into it. The JSON files remain the single source; nothing is duplicated.
- `kafkax.Schema` compiles one subject schema (santhosh-tekuri/jsonschema/v6 v6.0.3) and `kafkax.Registry` holds both, registers them at boot and validates records. `SCHEMA_REGISTRY_URL` is read in each `cmd/*/main.go` with `config.NewReader` (constant `kafkax.DefaultSchemaRegistryURL`); it is documented in `kafka.md` because `config.md` is not in this task's Files.
- Registration is idempotent and retried 5 times (2 s apart) at boot: `POST /subjects/<subject>/versions` (409 = already exists), `GET /subjects/<subject>/versions/latest` for the id and `PUT /config/<subject>` with `BACKWARD`. A registry that stays unreachable fails the boot instead of silently skipping validation. An empty URL disables validation but still compiles the local schemas, so a broken schema file fails fast.
- Produce side: `ingest` drops invalid locations before producing; `relay` sends invalid ride-events to the DLQ and reports success so the outbox row is marked (otherwise it would retry forever); `simulator` validates its location batch before sending it to Ingest.
- Consume side: validation runs right after the JSON decode in `processor`, `gateway` and `simulator`, reusing the existing bad-message paths (processor/gateway counters, DLQ for ride-events).
- Metrics are declared with `{topic}` and `{subject}`; the admin registerer adds `service`, so the series are exactly `rm_kafka_schema_invalid_total{service,topic}` and `rm_kafka_schema_registered{service,subject}`.
- `deploy/infra/redpanda/values.yaml` only flips `listeners.schemaRegistry.enabled`. The Console schema-registry section could not be checked offline; if Console does not auto-detect it, its `schemaRegistry` config still has to be pointed at `http://redpanda.rm-infra.svc:8081`.

Deviations:

- The Files list only allows `cmd/*` but the Scope requires validation inside the consumer loops, which live in `internal/location`, `internal/gateway` and `internal/simulator`. Those packages received the minimal changes (one validation call and one injected `*kafkax.Registry` each); the `cmd/*` files only build the Registry and pass it. `internal/contracts/events/kafka.go` gained the subject helpers.
- No automated tests were written (out of scope). A throwaway program (not committed) ran the real `kafkax.Registry` against a fake Schema Registry HTTP server: boot registration succeeded, all 13 event payloads marshaled by `internal/contracts/events` validated, and invalid locations/envelopes were rejected.

Open items for review: run the cluster checks of "How to test" (`curl /subjects`, Redpanda Console, one valid and one invalid record, metrics and DLQ) and confirm that Redpanda's Schema Registry accepts the 2020-12 schemas.
