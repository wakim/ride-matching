# Contract: Kafka

Broker: Redpanda (Kafka API). Go client: `franz-go`. Encoding: JSON UTF-8 (no schema registry).

## Topics

| Topic | Partitions | Key | Retention | Producer | Consumers |
|---|---|---|---|---|---|
| `locations` | 12 | `entity_id` (`driver:42`, `passenger:7`) | 1 h | ingest | processor (group `processor`), gateway (group `gateway-<POD_NAME>`) |
| `ride-events` | 12 | `ride_id` (text UUID) | 7 days | relay | gateway (group `gateway-<POD_NAME>`), simulator (no group, see below) |
| `ride-events.dlq` | 1 | `ride_id` | 7 days | any consumer of `ride-events` | manual inspection |

Creation: Helm Job/hook with `rpk topic create` (task I02). No service creates topics automatically (`auto_create_topics_enabled=false`).

## Headers

| Header | In | Value |
|---|---|---|
| `event_id` | ride-events | Event UUID (same as in the envelope) |
| `type` | ride-events | event type (`DriverOffered`, …) |
| `traceparent` | both | W3C context, when present |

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
- Message that does not decode: consumers of `ride-events` send to `ride-events.dlq` with header `error`; the processor only logs and increments `rm_processor_bad_messages_total` (no DLQ for `locations`).
- KEDA: `maxReplicaCount` of any consumer in a shared group = 12.
