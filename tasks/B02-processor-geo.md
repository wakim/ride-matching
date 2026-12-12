---
id: B02
title: "Location Processor: consumption, GEO, last_seen"
track: backend
status: review
assignee: "subagent-B02"
depends_on: [F02]
contracts: [events.md, kafka.md, valkey.md, config.md]
---

## Context

The Location Processor consumes the `locations` topic (produced by Ingest, B01) and maintains in Valkey the geographic index used by matching: `drivers:all` and `passengers:all` (GEO) and `drivers:last_seen` (ZSET). The worker (`FindCandidates`, B05) runs `GEOSEARCH drivers:all` and filters by `last_seen`; the simulator (B12) uses GEO to recover after a restart; the Ride API uses `GEOPOS` in manual mode.

This task delivers the **complete service skeleton** (consumption, commit, GEO, metrics, shutdown) and an **extension point** `TripHandler`, which B03 implements for the trip logic (Lua script, geofence, Updates to Temporal). Until B03 exists, the default handler is a no-op.

Scaling: KEDA by the lag of the `processor` group, maximum 12 replicas (one per partition).

## Objective
`processor` binary that consumes `locations` in the `processor` consumer group (cooperative-sticky, at-least-once, commit after each processed batch), applies `GEOADD`/`ZADD` in a per-partition pipeline and delivers, in order, the **driver** items (`kind = driver`) with `ride_id` to an injectable `TripHandler`.

## Scope

**In scope**

- `cmd/processor/main.go`.
- `internal/location`: consumer, per-partition processing, GEO/last_seen writes, `TripHandler` + `NoopTripHandler` interface, metrics.
- Unit and integration tests (Redpanda + Valkey via testcontainers).

**Out of scope**

- Everything that is trip-related: `apply_trip_position.lua` script, Postgres, Temporal, geofence → B03 (`internal/location/trip*` files).
- `GEOFENCE_*` and `MAX_PLAUSIBLE_SPEED_KMH` variables (read by B03).
- Deploy/KEDA (I06/I08).

## Files

You may create/change:

- `cmd/processor/main.go`
- `internal/location/**` **except** files whose name starts with `trip` (those belong to B03)
- Minimal additions to `go.mod`/`go.sum`.

Suggested layout:

```
internal/location/
  handler.go        // TripHandler interface, NoopTripHandler
  processor.go      // type Processor, New, Run (poll/commit loop)
  partition.go      // processPartition: decode, GEO pipeline, call to TripHandler
  geo.go            // assembly of the GEOADD/ZADD commands (valkey-go)
  decode.go         // decode + minimal validation of LocationItem
  metrics.go        // rm_processor_*
  processor_test.go
  processor_integration_test.go   // //go:build integration
```

> **B03 wiring (`CHANGES.md` C26):** leave in `cmd/processor/main.go` **a single marked line** where the `TripHandler` is built: `tripHandler, err := location.NewNoopTripHandler(tripDeps) // B03:TRIP_HANDLER`. B03 changes **only that line** (it swaps the constructor for one of its own in `internal/location/trip*`, which creates Postgres/Temporal on its own from `tripDeps`). For that, this task delivers in `handler.go`:
>
> ```go
> // TripDeps gathers what a TripHandler may need, assembled by main before the marked line.
> type TripDeps struct {
>     Common     config.Common          // PG_DSN, TEMPORAL_*, etc.
>     Valkey     valkey.Client
>     Admin      *httpx.Admin           // for AddCheck in /readyz
>     Registerer prometheus.Registerer
>     Log        *slog.Logger
> }
> func NewNoopTripHandler(TripDeps) (TripHandler, error) // returns NoopTripHandler{}
> ```
>
> And `Processor.Run`, after the final commit, calls `Close()` on the `TripHandler` if it implements `io.Closer` (so B03 closes Postgres/Temporal without editing `main`). This is the file-ownership exception foreseen in `TODO.md`; do not create anything with the `trip` prefix here.

## Specification

### Configuration

Common: `SERVICE_NAME` (`processor`), `ADMIN_ADDR` (`:9090`), `LOG_LEVEL`, `KAFKA_BROKERS`, `VALKEY_ADDR`, `OTEL_EXPORTER_OTLP_ENDPOINT`. The processor has no public `HTTP_ADDR` (admin only). No new variables.

Internal constants:

| Constant | Value |
|---|---|
| topic | `locations` |
| group | `processor` |
| `maxPollRecords` | `5000` (per `PollRecords`) |
| `retryBackoff` | 200 ms initial, ×2, max. 5 s |
| `processDeadlineOnShutdown` | 15 s |

### `TripHandler` interface (`handler.go`)

```go
package location

// TripHandler receives the items with ride_id from ONE partition, in offset order.
// Called at most once per partition per batch, after the GEO for that batch has been written.
// Implementations must be safe for concurrent calls (different partitions
// are processed in parallel).
// Returning an error means a transient infrastructure failure: the Processor does NOT commit,
// waits retryBackoff and reprocesses the entire partition batch (GEO + TripHandler).
// Problems with a single item (nonexistent trip, Update refused...) must be handled
// inside the handler and must NOT turn into an error.
type TripHandler interface {
    HandleTrip(ctx context.Context, partition int32, items []events.LocationItem) error
}

type NoopTripHandler struct{}

func (NoopTripHandler) HandleTrip(context.Context, int32, []events.LocationItem) error { return nil }
```

Rule for what goes into `items`: every item with `kind = driver` **and** `ride_id != ""`. Passenger positions, even with `ride_id`, feed only GEO (`passengers:all`) and never reach the `TripHandler` (`events.md`, `valkey.md`, C14).

### Processor (`processor.go`)

```go
type Options struct {
    Brokers      []string
    Group        string          // "processor"
    Topic        string          // "locations"
    ResetOffset  kgo.Offset      // default kgo.NewOffset().AtEnd() ("latest the first time"); tests use AtStart()
    Trip         TripHandler     // nil => NoopTripHandler
}

func New(opts Options, vk valkey.Client, m *Metrics, log *slog.Logger) (*Processor, error)
func (p *Processor) Run(ctx context.Context) error   // blocks until ctx is canceled; does the final commit and closes the client
func (p *Processor) Ready() bool                      // for /readyz
```

franz-go client (via the `kafkax` helper if it exists, otherwise `kgo.NewClient` directly):

```go
kgo.SeedBrokers(opts.Brokers...),
kgo.ConsumerGroup("processor"),
kgo.ConsumeTopics("locations"),
kgo.Balancers(kgo.CooperativeStickyBalancer()),
kgo.ConsumeResetOffset(opts.ResetOffset),
kgo.DisableAutoCommit(),
kgo.BlockRebalanceOnPoll(),                // no partition is revoked in the middle of a batch
kgo.OnPartitionsRevoked(p.onRevoked),      // synchronous commit of what has already been processed
kgo.OnPartitionsLost(p.onLost),            // log + metric only; does not commit
```

Main loop (pseudocode):

```text
Run(ctx):
  for:
    fetches = cl.PollRecords(ctx, maxPollRecords)
    if ctx canceled (fetches.IsClientClosed() or ctx.Err()): break
    fetches.EachError(log + rm_processor_fetch_errors_total)      # fetch errors do not stop the loop

    parts = group fetches by partition (fetches.EachPartition), keeping offset order
    g = errgroup                                                   # one goroutine per partition of the batch
    for each part in parts:
        g.Go(processPartitionWithRetry(ctx', part))                # ctx' = batch context (see shutdown)
    g.Wait()

    cl.CommitRecords(ctxCommit, allProcessedRecords...)            # commit of the highest offset+1 of each partition
        commit error: log + rm_processor_commit_errors_total (the batch will be redelivered; it is idempotent)
    update rm_processor_lag_records{partition} = HighWatermark - (lastOffset+1)
    cl.AllowRebalance()                                            # releases a pending rebalance BETWEEN batches
  final commit; cl.AllowRebalance(); cl.Close()                    # Close leaves the group → cooperative rebalance

processPartitionWithRetry(ctx, part):
  for attempt = 0..:
      err = processPartition(ctx, part)
      if err == nil: return nil
      rm_processor_batch_retries_total++ ; ready=false after 3 consecutive failures
      if ctx.Err() != nil: return ctx.Err()      # shutdown: does not commit this partition
      sleep(backoff(attempt))                    # 200ms, 400ms, ... max 5s
  (ready goes back to true on the first success)
```

If `processPartitionWithRetry` returns an error due to shutdown, **do not include** that partition's records in the commit (they will be redelivered to whoever takes over the partition).

### Processing a partition (`partition.go`)

```text
processPartition(ctx, part):
  items = []LocationItem (offset order)
  for rec in part.Records:
      it, err = decode(rec.Value)
      if err: log (rate-limited) with partition/offset; rm_processor_bad_messages_total++; continue
      items.append(it)
  rm_processor_records_total{result="ok"} += len(items)

  # 1. GEO: one pipeline per partition
  lastByEntity = map[entity_id]LocationItem   # the LAST item of the entity in the batch wins (highest offset)
  cmds = []
  drivers   -> 1 GEOADD command drivers:all    lng lat "<id>" ... (multiple members)
  passengers-> 1 GEOADD command passengers:all lng lat "<id>" ...
  drivers   -> 1 ZADD command drivers:last_seen GT <sent_at_ms> "<id>" ...
  resps = vk.DoMulti(ctx, cmds...)
  any resp with error -> return fmt.Errorf("geo pipeline: %w", err)   # batch retry

  # 2. Trip: driver items with ride_id, ALL of them (not just the last), in order (C14)
  trip = filter(items, it.Kind == "driver" && it.RideID != "")
  if len(trip) > 0:
      if err = TripHandler.HandleTrip(ctx, part.Partition, trip); err != nil:
          return fmt.Errorf("trip handler: %w", err)                     # batch retry
  return nil
```

Exact Valkey rules (`valkey.md`):

- `drivers:all` and `passengers:all`: member = **only the number** (`"42"`, not `"driver:42"`). Extract it from `entity_id` with `strings.CutPrefix`. `GEOADD key lng lat member` — note: longitude first.
- `drivers:last_seen`: member = `driver_id` (text), score = `sent_at_ms`. Use `ZADD ... GT` so that an old redelivery does not make the score go back. Passengers **do not** go into `last_seen`.
- No TTL on these keys.
- With valkey-go: `vk.B().Geoadd().Key("drivers:all").LongitudeLatitudeMember().LongitudeLatitudeMember(lng, lat, id)...Build()` and `vk.B().Zadd().Key("drivers:last_seen").Gt().ScoreMember().ScoreMember(float64(sentAt), id)...Build()`. `DoMulti` sends everything in one round-trip.

Minimal decoding (`decode.go`): `json.Unmarshal` into `events.LocationItem`; reject (bad message) if `entity_id` does not have the `driver:`/`passenger:` prefix with an integer, or `kind` does not match. Do not repeat all of Ingest's validation.

### Why per-entity order is preserved, and why the batch is per partition

1. Ingest produces with key `entity_id`; the partitioner sends all records for `driver:42` to the **same** partition, and Kafka guarantees order within a partition.
2. In a group, each partition has **a single** consumer at a time. The Processor processes the records of a partition **sequentially, in offset order**; only different partitions run in parallel. Since different entities never share order, parallelizing by partition is safe and parallelizing within a partition is not.
3. Commit is per partition (offset of the last processed record + 1). Grouping work by partition makes "processed" and "committed" the same unit: on error or revocation, exactly the uncommitted stretch of that partition is reprocessed, without affecting the others.
4. `BlockRebalanceOnPoll` + `AllowRebalance` between batches ensure that a partition does not change owner in the middle of a batch (the new owner does not start before the old one commits). Without this, two pods could apply positions of the same entity at the same time and B03 would count distance out of order.
5. In GEO, only the last item of the entity in the batch matters (state = current position); in the ride, all of them matter (accumulated distance), which is why `TripHandler` receives the complete, ordered list.
6. Redeliveries (at-least-once) are harmless: `GEOADD` is idempotent, `ZADD GT` does not regress, and the B03 script discards `seq <= last_seq`.

### `main.go`

```text
cfg := config.Load()
log, otel, admin (readyz = Valkey PING ok && processor.Ready())
vk := valkeyx.New(ctx, cfg)                 // valkey-go client from F02
tripDeps := location.TripDeps{Common: cfg, Valkey: vk, Admin: admin, Registerer: admin.Registerer, Log: log}
tripHandler, err := location.NewNoopTripHandler(tripDeps) // B03:TRIP_HANDLER  (the only line that B03 changes)
if err != nil { fatal }
p := location.New(location.Options{..., ResetOffset: kgo.NewOffset().AtEnd(), Trip: tripHandler}, vk, metrics, log)
go p.Run(runCtx)
<-SIGTERM
cancel(runCtx); wait for Run to return (it finishes the current batch with the processDeadlineOnShutdown deadline, commits, and closes)
vk.Close(); admin.Shutdown; otel shutdown       # total ≤ 20 s
```

So that the current batch can finish after SIGTERM, use two contexts: `pollCtx` (canceled on SIGTERM, interrupts `PollRecords`) and `workCtx` (canceled only after `processDeadlineOnShutdown`), used in `processPartition` and in the final commit.

## Metrics and logs

Label `service="processor"` on all of them.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `rm_processor_records_total` | counter | `result` = `ok` \| `bad` | records decoded or discarded |
| `rm_processor_bad_messages_total` | counter | — | **required name (`kafka.md`)**: messages that do not decode/validate |
| `rm_processor_batch_duration_seconds` | histogram | — | duration of a batch (poll → commit) |
| `rm_processor_batch_records` | histogram | — | records per batch |
| `rm_processor_partition_duration_seconds` | histogram | — | processing of a partition |
| `rm_processor_batch_retries_total` | counter | — | partition retries due to transient error |
| `rm_processor_lag_records` | gauge | `partition` | `HighWatermark - next offset`, after each batch |
| `rm_processor_commit_errors_total` | counter | — | commit failures |
| `rm_processor_fetch_errors_total` | counter | — | fetch errors |
| `rm_processor_geo_writes_total` | counter | `key` = `drivers:all` \| `passengers:all` \| `drivers:last_seen` | members written |
| `rm_processor_partitions_assigned` | gauge | — | partitions assigned to this pod |
| `rm_processor_rebalances_total` | counter | `event` = `assigned` \| `revoked` \| `lost` | rebalance events |

Logs: `info` on assign/revoke with the partition list; `warn` on retry with `partition`, `attempt`, `error`; rate-limited `warn` (1/s) on bad message with `partition`, `offset`. Nothing per item at `info`.

## Acceptance criteria

- [x] `go build ./cmd/processor` and lint pass; `go test ./internal/location/...` passes without Docker.
- [ ] Unit test: given a batch with several positions for the same entity, the GEO commands use only the last one; members are `"42"` (without prefix); passengers do not generate `ZADD`; `TripHandler` receives **all** driver items with `ride_id` in the original order and **no** passenger item (even with `ride_id`/`phase=trip`), which still goes to `passengers:all`.
- [x] `cmd/processor/main.go` has exactly one line with the marker `// B03:TRIP_HANDLER`, and `TripDeps`/`NewNoopTripHandler` exist; `Run` calls `Close()` on a `TripHandler` that implements `io.Closer` (the fake-handler test was not delivered: no-tests policy).
- [ ] Integration (`//go:build integration`, Redpanda + `valkey/valkey:8.0`; the test creates `locations` with 12 partitions and uses `ResetOffset: AtStart()`): after producing positions for `driver:42` and `passenger:7`, `GEOPOS drivers:all 42` ≈ sent position (tolerance 1e-5), `GEOPOS passengers:all 7` likewise, `ZSCORE drivers:last_seen 42 == sent_at_ms`, `ZSCORE drivers:last_seen 7` absent.
- [ ] Integration: a non-JSON message in the middle of the topic increments `rm_processor_bad_messages_total` and processing continues to the next ones.
- [ ] Integration, at-least-once: a fake `TripHandler` that fails on the first 2 calls → the batch is reprocessed, the handler eventually receives the items, and the offset is only committed after success (verify with `kadm.FetchOffsets` from the `processor` group).
- [ ] Integration, commit: process N records, stop the processor, start another with the same group → the second `TripHandler` receives none of the N records.
- [ ] Integration, order: 50 entities × 20 `seq` with `ride_id`; the fake `TripHandler` records, per entity, that the `seq` arrived strictly increasing.
- [ ] Integration, cooperative-sticky: two `Processor` instances in the same group consume together; all messages are processed and no partition is processed by both at the same time (the fake handler detects concurrent calls for the same partition and fails the test).
- [ ] `ZADD GT`: redelivering a position with a smaller `sent_at_ms` does not decrease the score.
- [ ] SIGTERM/cancel during a batch: the batch finishes, is committed, and `Run` returns in < 20 s.
- [ ] Required metrics appear in `/metrics`; `rm_processor_lag_records` drops to 0 after consuming everything.

## How to test

```bash
go test ./internal/location/...
go test -tags integration ./internal/location/... -run Processor
make lint

# manual with local Redpanda and Valkey:
KAFKA_BROKERS=localhost:9092 VALKEY_ADDR=localhost:6379 OTEL_EXPORTER_OTLP_ENDPOINT= go run ./cmd/processor
# (produce via ingest or rpk) and check:
valkey-cli GEOPOS drivers:all 42
valkey-cli ZRANGE drivers:last_seen 0 -1 WITHSCORES
curl -s localhost:9090/metrics | grep rm_processor_
```

## Pitfalls

- **`latest` in tests.** With `AtEnd()`, messages produced before the group joins are skipped and the test becomes flaky. That is why `ResetOffset` is an option; tests use `AtStart()`, production uses `AtEnd()`.
- **lng/lat order in GEOADD.** Valkey receives longitude first. Reversing it writes invalid points (Rio's latitude becomes longitude) or fails.
- **Prefix in the member.** Member `"driver:42"` breaks `FindCandidates` (B05), which expects `"42"`.
- **Commit before processing** (autocommit enabled) loses positions/geofence on crash. `DisableAutoCommit` is mandatory.
- **Forgetting `AllowRebalance`.** With `BlockRebalanceOnPoll`, rebalance stays blocked until `AllowRebalance()`; forgetting it blocks the entire group when another pod joins (KEDA scaling).
- **Infinite retry without checking `ctx`.** The backoff must exit on shutdown, otherwise the pod does not terminate in 20 s.
- **Parallelizing within the partition** (for example, a worker pool over all items in the batch) breaks the per-entity order that B03 requires.
- **Giant pipeline.** A partition with 5000 items becomes a few commands with many members (one `GEOADD` per key), not 5000 commands. Fine for the project's volume.
- **Logging every bad message** can flood stdout; use rate limiting.

## Implementer notes

**Delivered**

- `internal/location`: `handler.go` (TripHandler, NoopTripHandler, TripDeps, NewNoopTripHandler), `decode.go` (JSON decode + minimal entity_id/kind validation), `geo.go` (last item per entity, one GEOADD per key, one ZADD GT for `drivers:last_seen`, member without prefix, lng before lat), `metrics.go` (`rm_processor_*`), `partition.go` (per-partition decode/GEO/TripHandler, retry with backoff), `processor.go` (franz-go consumer, per-partition parallelism, commit, rebalances, readiness).
- `cmd/processor/main.go`: config, logx, otelx, admin with `/healthz`, `/readyz` (Valkey ping + `Processor.Ready()`) and `/metrics`, valkey client, TripDeps, the marked line, SIGTERM shutdown.

**Decisions**

- B03 wiring: exactly one line with `// B03:TRIP_HANDLER`; `Processor.Run` closes the TripHandler after the final commit when it implements `io.Closer`.
- Shutdown: `Run` derives a work context independent from the poll context. SIGTERM interrupts `PollRecords`; the in-flight batch gets 15 s (`processDeadline`) before the work context is canceled, and each commit is bounded by 5 s, keeping the total drain under the 20 s budget. Partitions that do not finish are not committed and are redelivered.
- Commit bookkeeping: the last processed record and last committed offset are tracked per partition so `OnPartitionsRevoked` can synchronously commit what was processed but not yet committed, and the final commit never rewinds an offset. `OnPartitionsLost` only logs and increments the metric.
- Retries: 200 ms ×2 up to 5 s, exiting on context cancellation; `Ready()` turns false after 3 consecutive failures and true on the first success.
- Per-partition parallelism uses `sync.WaitGroup` with per-partition error isolation instead of `errgroup`, to keep `go.mod` untouched (`golang.org/x/sync` stays indirect).
- `go.mod`/`go.sum` unchanged; no contract changes were needed.

**Tests (not delivered)**

The repository's no-tests policy (AGENTS.md: "Automated tests are out of scope") overrides the test acceptance criteria. Not delivered: item 2 (unit test of the GEO/TripHandler selection), items 4–9 (integration: GEO/last_seen, bad message, at-least-once retry, commit across instances, order, cooperative-sticky), and the behavioral parts of items 10–12 (ZADD GT, SIGTERM during a batch, metrics/lag at runtime). The production code for all of them is implemented, but only build/vet/lint and code review verify it here; Redpanda/Valkey integration checks are not possible in this environment (no Docker, kind cluster off limits).

**Lint note**

`golangci-lint run` on the whole repo reports 3 pre-existing gofmt findings in files this task does not own (`internal/contracts/ride/constants.go`, `internal/platform/httpx/doc.go`, `internal/platform/httpx/httpx.go`). They come from CRLF line endings on this Windows checkout (`core.autocrlf=true`), not from code formatting. `golangci-lint run ./internal/location/... ./cmd/processor/...` is clean.

