# Contract: Kafka

Broker: Redpanda (Kafka API). Go client: `franz-go`. Encoding: JSON UTF-8, validated against the Redpanda Schema Registry ([Schemas](#schemas)).

## Topics

| Topic | Partitions | Key | Retention | Producer | Consumers |
|---|---|---|---|---|---|
| `locations` | 12 | `entity_id` (`driver:42`, `passenger:7`) | 1 h | ingest | processor (group `processor`), gateway (group `gateway-<POD_NAME>`) |
| `ride-events` | 12 | `ride_id` (text UUID) | 7 days | relay | gateway (group `gateway-<POD_NAME>`), simulator (no group, see below) |
| `ride-events.dlq` | 1 | `ride_id` | 7 days | any consumer of `ride-events` | manual inspection |

Creation: Helm Job/hook with `rpk topic create` (task I02). No service creates topics automatically (`auto_create_topics_enabled=false`).

## Schemas

Redpanda Schema Registry (Confluent-compatible API, port 8081) validates the JSON values of both domain topics.

| Subject | Schema file | Topic |
|---|---|---|
| `locations-value` | `schemas/locations-value.json` | `locations` |
| `ride-events-value` | `schemas/ride-events-value.json` | `ride-events` |

- Both files are JSON Schema 2020-12 and mirror `events.md` field by field. **The schema files and `events.md` must change together**; the contracts remain the source of truth.
- `SCHEMA_REGISTRY_URL` (default `http://redpanda.rm-infra.svc:8081`) points at the registry. An empty value disables validation; the documented default is enabled.
- At boot every producer/consumer service compiles the embedded schemas and registers both subjects with compatibility `BACKWARD`: `POST /subjects/<subject>/versions` (idempotent: a 409 means the schema already exists) followed by `GET /subjects/<subject>/versions/latest` for the id. Restarts re-register the same content.
- Before producing, `ingest`, `relay` and `simulator` validate the record. An invalid `locations` record is counted and dropped; an invalid `ride-events` record is sent to `ride-events.dlq` with an `error` header.
- After decoding, `processor`, `gateway` and `simulator` validate the record. An invalid `ride-events` record follows the bad-message path (DLQ with an `error` header); an invalid `locations` record is counted and dropped, exactly like a record that does not decode.
- Metrics: `rm_kafka_schema_invalid_total{service,topic}` and `rm_kafka_schema_registered{subject}` (the `service` label is added by the admin registry).

## Headers

| Header | In | Value |
|---|---|---|
| `event_id` | ride-events | Event UUID (same as in the envelope) |
| `type` | ride-events | event type (`DriverOffered`, …) |
| `traceparent` | both | W3C context, when present |
| `replayed_at` | ride-events (replay) | RFC 3339 UTC time of the replay, added by `cmd/dlq` |

## Production

- Producer with `acks=all`, idempotent (franz-go default), `linger` ≤ 5 ms.
- Ingest uses **synchronous** produce per batch: it only responds 2xx after all records in the batch have been acked.
- Relay publishes and only sets `published_at` after the ack.

## Consumption

| Consumer | Mode | Start | Commit |
|---|---|---|---|
| processor | group `processor`, cooperative-sticky | `latest` on first run | after processing each batch (at-least-once) |
| gateway (StatefulSet) | group `gateway-<POD_NAME>` (one per stable pod, reads all partitions) | `latest` | autocommit (losing positions is acceptable) |
| simulator | no group; `ConsumePartitions` on all 12 partitions of `ride-events` | end of topic at start | no commit (state comes from the snapshot on restart) |

Rules:

- Every consumer of `ride-events` deduplicates by `event_id` (an in-memory LRU of 10,000 ids is enough) and ignores events with `version` ≤ the last seen for that `ride_id`.
- Message that does not decode or does not match the value schema: consumers of `ride-events` send to `ride-events.dlq` with header `error`; the processor only logs and increments `rm_processor_bad_messages_total` (no DLQ for `locations`).
- KEDA: `maxReplicaCount` of any consumer in a shared group = 12.

## DLQ inspection and replay

`ride-events.dlq` is inspected and replayed with `cmd/dlq`. Kafka is not reachable from the host (the broker advertises its internal address), so the make targets run the tool as a one-off pod in the cluster: `make dlq-list` and `make dlq-replay` (`LIMIT` caps the records, `DRY_RUN=1` only prints what would be sent).

- `--list --limit N`: prints up to N records from the beginning of the DLQ (`offset`, key, `error` header, `type` header) and the summary `listed n`.
- `--replay --limit N [--dry-run]`: produces the same records back to `ride-events` with the original key and headers, dropping `error` and adding `replayed_at`. It prints `replayed n, failed m`.
- Both modes emit a JSON log line with `count` and `topic`.
- The DLQ is not drained: replay is read-only over `ride-events.dlq`. Repeating the same replay is safe because every consumer of `ride-events` deduplicates by `event_id` (and ignores `version` ≤ the last seen for the ride).
