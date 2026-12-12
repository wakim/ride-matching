---
id: B01
title: Location Ingest
track: backend
status: review
assignee: "subagent-B01"
depends_on: [F02]
contracts: [events.md, http-api.md, kafka.md, config.md]
---

## Context

The simulator (B11) sends, on every tick, **a batch** with the position of all cars and passengers in the pod to `POST /v1/locations` and only sends the next batch after the response. Ingest is the entry point of the GPS flow (`docs/architecture.md`, flow 1): it validates each item, produces to the `locations` topic with key `entity_id`, and only responds after the Kafka ack. It is this synchronous response, combined with the fact that each entity belongs to a single simulator pod, that guarantees **per-entity ordering** within the partition; the Processor (B02/B03) and the Gateway (B10) depend on this.

The service is stateless and scales via HPA (CPU). It does not touch Valkey, Postgres, or Temporal.

## Objective

`ingest` binary that exposes `POST /v1/locations`, validates the items according to `events.md`, produces the valid ones to `locations` synchronously per batch (with `traceparent` in the headers), and responds `200 {"accepted": n, "rejected": [...]}`, `400 invalid_body`, `413 batch_too_large` / `413 body_too_large`, or `503 kafka_unavailable` (`http-api.md`, `CHANGES.md` C18).

## Scope

**In scope**

- `cmd/ingest/main.go`: config, logs, OTel, admin server, public HTTP server, Kafka client, graceful shutdown.
- `internal/ingest`: HTTP handler, validation, assembly of the Kafka records, metrics.
- Unit tests (validation, handler with a fake producer) and integration tests (Redpanda via testcontainers).

**Out of scope**

- Topic creation (I02; in tests, the test itself creates them).
- Deploy, Helm values, Tilt (I06).
- Any deduplication by `seq` (it belongs to the Processor; Ingest forwards duplicates without issue).
- Authentication (internal network, no auth).

## Files

May create/change:

- `cmd/ingest/main.go`
- `internal/ingest/**` (suggestion below)
- Minimal additions to `go.mod`/`go.sum`, if necessary.

Suggested layout:

```
internal/ingest/
  handler.go          // http.Handler for POST /v1/locations
  validate.go         // wraps events.LocationItem.Validate (F02) and returns the code
  records.go          // LocationItem -> *kgo.Record (key, value, headers)
  producer.go         // Producer interface + implementation on top of kafkax/franz-go
  metrics.go          // registration of the rm_ingest_* metrics
  validate_test.go
  handler_test.go
  ingest_integration_test.go   // //go:build integration
```

## Specification

### Configuration (`internal/platform/config`)

Common: `SERVICE_NAME` (default `ingest`), `HTTP_ADDR` (`:8080`), `ADMIN_ADDR` (`:9090`), `LOG_LEVEL`, `KAFKA_BROKERS`, `OTEL_EXPORTER_OTLP_ENDPOINT`.
Specific: `INGEST_MAX_BATCH` (default `5000`).

Do not create new variables. Internal constants (not configurable):

| Constant | Value | Use |
|---|---|---|
| `maxBodyBytes` | `8 MiB` (`api.IngestMaxBodyBytes` from F02; `http-api.md`, C18) | `http.MaxBytesReader` |
| `produceTimeout` | `5s` | deadline for the synchronous produce of a batch |
| topic | `locations` | use the constant from `internal/contracts/events` (or `kafkax`) defined by F02, never the loose string spread around |

### Route

`POST /v1/locations`, `Content-Type: application/json`, body `{"items": [LocationItem]}` (Go type from F02 in `internal/contracts/api`, e.g.: `api.LocationBatch{Items []events.LocationItem}`; if the name is different, use whatever exists). Any other method on the route → `405` with `{"error":"method_not_allowed","message":"..."}`.

Handler flow (pseudocode):

```text
handle(w, r):
    start = now
    r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
    var batch LocationBatch
    err = json.NewDecoder(r.Body).Decode(&batch)
    if err is *http.MaxBytesError:          -> 413 {"error":"body_too_large"}
    if err != nil or batch.Items == nil:    -> 400 {"error":"invalid_body"}
    if len(batch.Items) > INGEST_MAX_BATCH: -> 413 {"error":"batch_too_large"}

    accepted = []*kgo.Record ; rejected = []Rejection{}
    for i, it in batch.Items:
        if reason, ok = Validate(it); !ok:
            rejected = append(rejected, {index: i, reason})
            continue
        accepted = append(accepted, toRecord(r.Context(), it))   // preserves the order of the batch

    if len(accepted) > 0:
        ctx, cancel = context.WithTimeout(r.Context(), produceTimeout)
        err = producer.ProduceBatch(ctx, accepted)    // synchronous: returns after the ack of ALL
        if err != nil:
            log.Warn(...); metrics
            -> 503 {"error":"kafka_unavailable","message": err.Error()}
    -> 200 {"accepted": len(accepted), "rejected": rejected}    // rejected is never null: [] when empty
```

Details:

- Empty batch (`{"items": []}`) → `200 {"accepted":0,"rejected":[]}` without calling Kafka.
- `{"items": null}` or missing field → `400 invalid_body`.
- An item with the wrong type (e.g.: `"lat": "x"`) makes the entire JSON fail → `400 invalid_body` (contract: "if the JSON does not decode").
- Unknown fields are ignored (do not use `DisallowUnknownFields`).
- Errors always in the format `{"error": "<codigo>", "message": "<texto>"}` (`http-api.md`).
- On `503`, the client repeats the entire batch. Items that did get an ack will be produced again; this is safe because the Processor discards repeated `seq`. **Do not** try to "produce only what was missing".

### Validation (`Validate(it events.LocationItem) (reason string, ok bool)`)

Rules and codes from `events.md` (closed list, `CHANGES.md` C18). The implementation is `events.LocationItem.Validate()` from F02 (pure function); `internal/ingest` only converts the `*events.ValidationError` into `reason`. Do not reimplement the rules or invent codes. The first rule that fails defines the `reason`:

| Order | Rule | `reason` |
|---|---|---|
| 1 | `entity_id` matches `^(driver\|passenger):[1-9][0-9]{0,9}$` | `invalid_entity_id` |
| 2 | `kind` ∈ {`driver`, `passenger`} and equal to the prefix of `entity_id` | `kind_mismatch` |
| 3 | `seq > 0` | `invalid_seq` |
| 4 | `lat`/`lng` finite and within the Rio bbox (`geo.RioBBox`: `-43.80 ≤ lng ≤ -43.09`, `-23.08 ≤ lat ≤ -22.74`, `config.md`) | `outside_area` |
| 5 | `speed_kmh ≥ 0` and finite | `invalid_speed` |
| 6 | `0 ≤ heading ≤ 360` | `invalid_heading` |
| 7 | `phase` empty or ∈ {`pickup`,`trip`}; `phase` present requires `ride_id` | `invalid_phase` |
| 8 | `ride_id` present requires `phase` | `ride_id_without_phase` |

These 8 codes are the closed list used in the metrics (label `reason`) and in the response. The contract has no code for `sim_ts_ms`/`sent_at_ms`, so they are not validated here.

### Kafka record (`toRecord`)

```go
func toRecord(ctx context.Context, it events.LocationItem) *kgo.Record {
    value, _ := json.Marshal(it)            // re-serializes the validated item (canonical form)
    rec := &kgo.Record{Topic: "locations", Key: []byte(it.EntityID), Value: value}
    // traceparent: inject the W3C context of the HTTP request span
    otel.GetTextMapPropagator().Inject(ctx, kafkax.HeaderCarrier(rec)) // use the F02 helper if it exists
    return rec
}
```

- Key = `entity_id` (e.g.: `driver:42`). This defines the partition (franz-go hash) and therefore per-entity ordering.
- `traceparent` header whenever there is an active span (F01's `httpx` should wrap the handler with OTel HTTP instrumentation; confirm and, if there is none, create the span in `handler.go` with `otel.Tracer("ingest").Start`).
- Do not add `event_id`/`type` headers (they belong to `ride-events`).

### Producer (`producer.go`)

```go
type Producer interface {
    // ProduceBatch produces all records and only returns after the ack of all of them.
    // Returns an error if ANY record fails.
    ProduceBatch(ctx context.Context, recs []*kgo.Record) error
}

type kafkaProducer struct{ cl *kgo.Client }

func (p *kafkaProducer) ProduceBatch(ctx context.Context, recs []*kgo.Record) error {
    return p.cl.ProduceSync(ctx, recs...).FirstErr()
}
```

- Client created with the helper from `internal/platform/kafkax` (F02): `acks=all`, idempotent, `linger ≤ 5 ms` (`kafka.md#production`). If the helper accepts options, do not change these defaults.
- `ProduceSync` preserves the order of records with the same key within the batch (idempotent producer with compatible `max in-flight`). Do not parallelize the produce of a batch into goroutines.
- Concurrent requests (multiple simulator pods) can produce at the same time: the franz-go client is safe for concurrent use.

### `main.go`

```text
cfg := config.Load()                       // common + INGEST_MAX_BATCH
log := logx.New(cfg)                       // slog JSON, service=ingest
shutdownOTel := otelx.Setup(ctx, cfg)
cl := kafkax.NewProducerClient(cfg)        // actual name of the F02 helper
admin := httpx.NewAdminServer(cfg.AdminAddr, readiness: cl.Ping(ctx) com timeout 1s)
mux := http.NewServeMux(); mux.Handle("POST /v1/locations", ingest.NewHandler(...))
srv := httpx.NewServer(cfg.HTTPAddr, mux)  // with OTel instrumentation
start srv, admin
<-SIGTERM/SIGINT
shutdown (max. 20 s total):
    1. readyz passa a 503 (stop receiving new traffic)
    2. srv.Shutdown(ctx 15s)  // waits for in-flight batches to finish producing
    3. cl.Flush(ctx); cl.Close()
    4. admin.Shutdown; shutdownOTel
```

Public HTTP server timeouts: `ReadHeaderTimeout 5s`, `ReadTimeout 10s`, `WriteTimeout 15s` (greater than `produceTimeout`).

## Metrics and logs

All with label `service="ingest"` (applied by `otelx`/common registry).

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `rm_ingest_items_total` | counter | `result` = `accepted` \| `rejected` | items per result (`accepted` only counts after ack) |
| `rm_ingest_rejected_total` | counter | `reason` (closed list above) | rejections by reason |
| `rm_ingest_batches_total` | counter | `code` = `200` \| `400` \| `413` \| `503` | batches by HTTP status |
| `rm_ingest_batch_size` | histogram | — | items per batch (buckets 1, 10, 50, 100, 250, 500, 1000, 2500, 5000) |
| `rm_ingest_produce_duration_seconds` | histogram | `result` = `ok` \| `error` | duration of `ProduceBatch` |
| `rm_ingest_request_duration_seconds` | histogram | `code` | total handler duration |

Logs (JSON, `slog`):

- `warn` on `503` with `error`, `items`, `trace_id`.
- `debug` per batch with `accepted`, `rejected`, `duration_ms` (do not log per item at `info`; the volume is high).
- `info` on start (addresses, brokers, `INGEST_MAX_BATCH`) and on shutdown.

## Acceptance criteria

- [x] `go build ./cmd/ingest` and `golangci-lint` pass.
- [ ] `Validate` has a table test covering each of the 8 `reason` values from `events.md` (at least one valid and one invalid case per rule, including bbox edges, `heading` 0 and 360, `phase` without `ride_id` → `invalid_phase`, `ride_id` without `phase` → `ride_id_without_phase`); no other code appears in the response.
- [ ] Handler unit test with a fake `Producer`: mixed batch (valid and invalid) → `200` with correct `accepted` and `rejected` with the original `index` values and `reason`; empty batch → `200 {"accepted":0,"rejected":[]}` without calling the producer; invalid JSON → `400 invalid_body`; missing `items` → `400`; more than `INGEST_MAX_BATCH` items → `413 batch_too_large`; body over 8 MiB → `413 body_too_large`; producer with error → `503 kafka_unavailable` in the contract's error format.
- [ ] The fake producer receives the records in the same order as the batch, with `Key == entity_id` and a value decodable as `LocationItem` identical to what was sent.
- [ ] Integration test (`//go:build integration`, Redpanda `docker.redpanda.com/redpandadata/redpanda:v24.2.7`): the test creates `locations` with 12 partitions; sends a batch of 300 items (100 entities × 3 `seq`) via `httptest` with the real handler; consumes the topic and checks: 300 records, key = `entity_id`, `traceparent` header present (with a test `TracerProvider` configured), and for each entity the `seq` values appear in increasing order in its partition.
- [ ] Failure integration test: with the broker stopped (or the client pointing to a closed port) the handler responds `503 kafka_unavailable` within `produceTimeout` + 1 s.
- [x] The `200` response is only written after `ProduceBatch` returns (implemented with a single synchronous `ProduceSync` per batch; the blocking fake-producer test was not delivered).
- [x] Metrics `rm_ingest_items_total{result}`, `rm_ingest_rejected_total{reason}`, `rm_ingest_batches_total{code}` appear in the admin `/metrics` and are incremented correctly (verified manually against `/metrics`; the `prometheus/testutil` test was not delivered).
- [x] `/readyz` returns 503 when Kafka is unreachable and 200 when reachable (503 verified manually with a closed broker port; the reachable case could not be exercised without a broker in this environment).
- [ ] `SIGTERM` with an in-flight batch: the batch finishes (or responds 503) before the process exits; exits in ≤ 20 s.

## How to test

```bash
go test ./internal/ingest/...                       # unit
go test -tags integration ./internal/ingest/...     # integration (Docker)
make lint

# manual, with local Redpanda at localhost:9092 and topic created:
KAFKA_BROKERS=localhost:9092 OTEL_EXPORTER_OTLP_ENDPOINT= go run ./cmd/ingest
curl -s localhost:8080/v1/locations -H 'content-type: application/json' -d '{"items":[
 {"entity_id":"driver:42","kind":"driver","seq":1,"lat":-22.97,"lng":-43.18,"speed_kmh":30,"heading":90,"sim_ts_ms":1765400000000,"sent_at_ms":1765400000000},
 {"entity_id":"driver:43","kind":"passenger","seq":1,"lat":-22.97,"lng":-43.18,"speed_kmh":0,"heading":0,"sim_ts_ms":1,"sent_at_ms":1}]}'
# → {"accepted":1,"rejected":[{"index":1,"reason":"kind_mismatch"}]}
curl -s localhost:9090/metrics | grep rm_ingest_
```

## Pitfalls

- **Responding before the ack.** Using async `Produce` with a callback and responding before breaks the per-entity ordering guarantee (the simulator would send the next batch with the previous one still in flight). Use `ProduceSync` and respond afterwards.
- **`rejected: null`.** Initialize with an empty slice; the simulator and k6 (Q02) expect an array.
- **Indexes.** `index` is the position in the **original** batch, not in the accepted list.
- **Parallelizing the batch produce** (goroutines per item) shuffles the per-key order. One `ProduceSync` per batch.
- **Using `r.Context()` without a timeout** leaves the request stuck if the broker disappears; use `produceTimeout`.
- **Topic auto-creation.** In the cluster it is disabled; in tests create `locations` with `kadm` before producing, otherwise the produce fails or creates it with 1 partition and the per-partition ordering test loses its meaning.
- **Float validation.** `encoding/json` does not decode `NaN`, but use `math.IsNaN/IsInf` anyway (items constructed in tests).
- **Body limit.** `MaxBytesReader` only triggers during reading; handle `*http.MaxBytesError` with `errors.As` before the generic `invalid_body` case.
- **`accepted` metric before the ack.** Increment `rm_ingest_items_total{result="accepted"}` only after a successful produce; on 503 the valid items do not count as accepted.

## Implementer notes

### Decisions

- `internal/ingest` follows the suggested layout: `handler.go` (route and flow), `validate.go` (wrapper over `events.LocationItem.Validate`), `records.go` (delegates to `kafkax.LocationRecord`, which sets the topic, the key `entity_id` and the `traceparent` header), `producer.go` (`Producer` interface + `KafkaProducer` on `ProduceSync`) and `metrics.go` (registration of the six `rm_ingest_*` metrics).
- `cmd/ingest/main.go` loads the common config with `config.Load("ingest")` and `INGEST_MAX_BATCH` with `config.NewReader()`. The public server uses `httpx.Middleware` (OTel span + W3C propagation + `rm_http_*` metrics) and the admin server has a Kafka readiness check (`kafkax.Ping`, 1 s timeout) that also fails while shutting down.
- Shutdown order follows the task: `/readyz` flips to 503, the public server drains (15 s), Kafka `Flush`+`Close`, admin server, OTel. Total budget 20 s.
- `httpx` has no `NewServer` helper (F01 ships `Middleware` and `Run`), so `main.go` builds the `http.Server` itself with the required timeouts (5/10/15 s). No change to `internal/platform` was needed.
- Metrics are registered on `admin.Registerer`, so every series carries `service="ingest"`. `rm_ingest_batches_total` only records the four statuses of the contract (200/400/413/503); the route's 405 is not a batch and only appears in `rm_ingest_request_duration_seconds`.
- Any non-POST method gets `405` with `method_not_allowed` in the standard error format: the handler is registered on `/v1/locations` without a method and checks it itself.

### Deviations

- No automated tests were written: the repository's no-tests policy overrides the test items of the acceptance criteria. The test-only criteria not delivered: `Validate` table test, handler unit test with a fake producer, record order/key/value test, Redpanda integration test, failure integration test, blocking-producer test, metrics test with `prometheus/testutil` and the SIGTERM in-flight test.
- `go.mod`/`go.sum` were not changed; every dependency was already present.

### What was verified

- `go build ./...`, `go vet ./...` and `golangci-lint run` (root config) pass with 0 issues.
- Manual run of the binary with `KAFKA_BROKERS=127.0.0.1:1`: empty batch → `200 {"accepted":0,"rejected":[]}` without Kafka; `items: null`/missing → `400 invalid_body`; wrong JSON type → `400`; `INGEST_MAX_BATCH` exceeded → `413 batch_too_large`; 9 MiB body → `413 body_too_large`; mixed batch with the broker down → `503 kafka_unavailable` after ~5 s (`produceTimeout`); GET → `405 method_not_allowed`; `/readyz` → 503 with Kafka down and `/healthz` → 200; the six `rm_ingest_*` metrics appear in `/metrics` with `service="ingest"` and are incremented (rejected by reason, batches by code, produce duration by result).
- Not verifiable in this environment (no Docker, no broker, Windows): `/readyz` 200 with Kafka reachable, the ack path, per-entity ordering on the topic and SIGTERM shutdown. The kind cluster was not touched.

### Open items

- `httpx` could gain a `NewServer` helper in a future foundation task to avoid repeating the server construction in every service.


