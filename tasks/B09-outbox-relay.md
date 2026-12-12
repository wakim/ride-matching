---
id: B09
title: Outbox Relay with advisory lock
track: backend
status: review
assignee: subagent-B09
depends_on: [F02]
contracts: [database.md, events.md, kafka.md, config.md]
---

## Context

The `RideWorkflow` activities (B05, B06) write the ride change **and** the event to the `outbox` table in the same transaction (helper `internal/platform/outbox`). Nobody writes directly to Kafka: this avoids the dual write to Postgres + Kafka (ADR-04). The Relay is what takes each pending row from the `outbox` to the `ride-events` topic, from where the Gateway (B10) forwards it to the dashboard and the simulator (B11/B12) discovers where to drive.

2 replicas run, but only one publishes: the leader is the one holding `pg_try_advisory_lock(727274)` on a **dedicated connection**. If the connection drops, the Postgres session dies, the lock is released and the other replica takes over. Publishing is at-least-once: the Relay may crash after publishing and before marking `published_at`; in that case it republishes and consumers deduplicate by `event_id`.

## Objective

`relay` binary that elects a leader via advisory lock, reads the pending `outbox` in order (`created_at, event_id`), publishes to `ride-events` with key `ride_id` and headers `event_id`, `type` and `traceparent` (copied from `outbox.traceparent`, `CHANGES.md` C13), with `occurred_at` = `outbox.created_at`, and only marks `published_at` after the ack.

## Scope

**In scope**

- `cmd/relay/main.go`.
- `internal/relay`: leader election, publish loop, database access, metrics.
- Unit tests (envelope/record assembly) and integration tests (Postgres + Redpanda).

**Out of scope**

- Writing to the outbox (activities, F02 `outbox.Insert`).
- Migrations/schema (I03; in tests, the test applies the `outbox` table DDL from `database.md`).
- Cleanup of old published rows (not requested).
- Deploy (I06; 2 fixed replicas).

## Files

May create/modify:

- `cmd/relay/main.go`
- `internal/relay/**`
- Minimal additions to `go.mod`/`go.sum`.

Suggested layout:

```
internal/relay/
  leader.go         // Leader: dedicated connection, pg_try_advisory_lock, heartbeat
  relay.go          // Relay: publish loop while leader
  store.go          // FetchPending, MarkPublished, PendingStats (pgx pool)
  record.go         // outbox row -> events.Envelope -> *kgo.Record
  metrics.go
  record_test.go
  relay_integration_test.go     // //go:build integration
```

## Specification

### Configuration

Common: `SERVICE_NAME` (`relay`), `ADMIN_ADDR`, `LOG_LEVEL`, `KAFKA_BROKERS`, `PG_DSN`, `OTEL_EXPORTER_OTLP_ENDPOINT`.
Specific: `RELAY_BATCH` (default `200`), `RELAY_POLL_MS` (default `100`).

Internal constants:

| Constant | Value |
|---|---|
| `advisoryLockKey` | `727274` |
| `leaderInterval` | `2s` (follower lock attempt and leader heartbeat) |
| `heartbeatTimeout` | `1s` |
| `produceTimeout` | `10s` |
| `statsInterval` | `5s` |
| error backoff | 100 ms ×2, max. 5 s |
| topic | `ride-events` |

### Leader election (`leader.go`)

```go
type Leader struct {
    dsn      string
    key      int64          // 727274
    interval time.Duration  // 2s
    m        *Metrics
    log      *slog.Logger
}

// Run blocks until ctx is canceled. Whenever it becomes leader, it calls lead(leadCtx) in a goroutine;
// leadCtx is canceled the instant leadership is lost (or on shutdown).
// Run only tries the lock again after lead returns.
func (l *Leader) Run(ctx context.Context, lead func(leadCtx context.Context)) error
```

Pseudocode:

```text
Run(ctx):
  for ctx alive:
    conn, err = pgx.Connect(ctx, dsn)          # DEDICATED connection (*pgx.Conn), NOT from the pool
    if err: log; sleep(backoff); continue
    leader = false
    ticker = every 2s (first attempt immediate)
    loop:
      select ctx.Done(): goto shutdown
      tick:
        if !leader:
          ok, err = conn.QueryRow(ctx(1s), "SELECT pg_try_advisory_lock($1)", 727274).Scan(&ok)
          if err: goto lost                     # bad connection
          if ok: leader = true; gauge rm_relay_is_leader=1; leader_changes{transition="acquired"}++
                 leadCtx, cancelLead = context.WithCancel(ctx); done = go lead(leadCtx)
        else:
          # heartbeat: the session still exists AND still holds the lock
          err = conn.QueryRow(ctx(1s),
             "SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype='advisory' AND objid=$1 AND granted AND pid=pg_backend_pid())",
             727274).Scan(&held)
          if err or !held: goto lost
    lost:
      if leader: cancelLead(); <-done; gauge=0; leader_changes{transition="lost"}++; log.Warn
      conn.Close(ctx); sleep(backoff); continue    # new connection, becomes follower again
  shutdown:
      if leader: cancelLead(); <-done
                 conn.Exec(ctx(2s), "SELECT pg_advisory_unlock($1)", 727274)   # the other takes over immediately, without waiting
                 gauge=0
      conn.Close
```

Rules:

- **Do not** call `pg_try_advisory_lock` again while you are leader: session advisory locks are reentrant and the counter would grow. The leader heartbeat uses `pg_locks`.
- Use `pgx.Connect` (a raw connection) for the lock; a `pgxpool` could return the connection to the pool or swap it, and the lock would get stuck on a connection the code does not control.
- Reading and marking the outbox use the **pool** (`internal/platform/pgx`), not the lock connection (so a slow query does not delay the heartbeat).
- Two-publisher window: if the server drops the leader session without it noticing, the follower can acquire the lock up to ~2–3 s before the old leader notices on the heartbeat. This only generates duplicates (at-least-once), which consumers remove by `event_id`. To reduce the window, the publish loop checks `leadCtx.Err()` before each produce and before each marking.
- Optional: `tcp_keepalives_idle=5` etc. in the dedicated connection DSN; record it if you use it.

### Publishing (`relay.go`)

```go
type Relay struct {
    store    Store          // pool
    producer Producer       // franz-go
    batch    int            // RELAY_BATCH
    pollWait time.Duration  // RELAY_POLL_MS
    afterProduce func() error   // test hook: nil in production
    m        *Metrics
    log      *slog.Logger
}

func (r *Relay) Lead(leadCtx context.Context)   // passed to Leader.Run; returns when leadCtx is canceled
```

```text
Lead(leadCtx):
  for leadCtx alive:
    rows, err = store.FetchPending(leadCtx, batch)
        SELECT event_id, ride_id, type, version, payload, traceparent, created_at
          FROM outbox WHERE published_at IS NULL
         ORDER BY created_at, event_id
         LIMIT $batch
    if err: errors{stage="fetch"}++; sleep(backoff); continue
    if len(rows) == 0: sleep(pollWait); continue

    recs = [toRecord(leadCtx, row) for row in rows]      # same order
    if leadCtx.Err(): return
    ctx, cancel = WithTimeout(leadCtx, produceTimeout)
    results = producer.ProduceSync(ctx, recs...)
    if results.FirstErr() != nil:
        errors{stage="produce"}++; log.Warn
        # does NOT mark any row in the batch, not even those that were acked: this way the order by ride_id
        # is maintained (republishing is safe; consumers deduplicate by event_id).
        sleep(backoff); continue
    rm_relay_published_total += len(recs)
    if afterProduce != nil: if err = afterProduce(); err != nil: return   # simulates crash (test)

    err = store.MarkPublished(ctx, ids)
        UPDATE outbox SET published_at = now() WHERE event_id = ANY($1)
    if err: errors{stage="mark"}++; log.Warn   # rows will be republished (duplicates)
    if len(rows) < batch: sleep(pollWait)      # full batch: continue without waiting
```

Why `published_at IS NULL` and not an id watermark (ADR-04): `created_at` is the `now()` of the **start** of the activity transaction. A long transaction that started earlier can commit after others already published; with a watermark it would be skipped forever. With `published_at IS NULL` it shows up in the next cycle. Within the same ride the activities are sequential (one workflow), so the order by `ride_id` is that of `created_at`.

### Kafka record (`record.go`)

```go
func toRecord(ctx context.Context, row OutboxRow) (*kgo.Record, error) {
    env := events.Envelope{
        EventID:    row.EventID,          // text uuid
        Type:       row.Type,
        RideID:     row.RideID,
        Version:    row.Version,
        OccurredAt: row.CreatedAt.UTC(),  // = outbox.created_at (C13); RFC 3339 with ms, e.g.: 2026-12-10T21:00:00.123Z
        Payload:    row.Payload,          // json.RawMessage from jsonb, without re-decoding
    }
    value, err := json.Marshal(env)
    rec := &kgo.Record{
        Topic: "ride-events",
        Key:   []byte(row.RideID),
        Value: value,
        Headers: []kgo.RecordHeader{
            {Key: "event_id", Value: []byte(row.EventID)},
            {Key: "type",     Value: []byte(row.Type)},
        },
    }
    // traceparent: the W3C context recorded by the activity (outbox.traceparent, C13), copied as is.
    // NULL → no header. This way the trace links activity → Kafka → consumers.
    if row.Traceparent != nil && *row.Traceparent != "" {
        kafkax.SetHeader(rec, events.HeaderTraceparent, *row.Traceparent)
    }
    return rec, err
}
```

- The Relay's own span (`relay.publish`, optional) can use `kafkax.ContextFromTraceparent` (F02) as parent, but **does not** replace the header: the published value is the one from the column.

- Use the `events.Envelope` type from F02 (fields/JSON tags from `events.md`). If `OccurredAt` is `string` in the F02 type, format it with `time.RFC3339Nano` truncated to ms.
- `payload` comes from the `jsonb`; read it as `[]byte`/`json.RawMessage` and pass it through intact.
- Producer: `acks=all`, idempotent, `linger ≤ 5 ms` (`kafkax` helper). Do not parallelize the produce of a batch.

### Backlog metrics

Every `statsInterval`, **each** replica (leader or not) runs:

```sql
SELECT count(*), coalesce(extract(epoch FROM now() - min(created_at)), 0)
  FROM outbox WHERE published_at IS NULL;
```

and updates `rm_relay_pending_rows` and `rm_relay_oldest_pending_seconds`. This way the backlog is visible even without a leader. Dashboards should use `max()` across pods.

### `main.go`

```text
cfg := config.Load()          # + RELAY_BATCH, RELAY_POLL_MS
log, otel, admin (readyz = pool.Ping ok && kafka Ping ok; does NOT depend on being leader)
pool := pgx.NewPool(ctx, cfg.PGDSN)
cl := kafkax.NewProducerClient(cfg)
relay := relay.New(...); leader := relay.NewLeader(cfg.PGDSN, 727274, 2s, ...)
go stats loop
go leader.Run(runCtx, relay.Lead)
<-SIGTERM
cancel(runCtx)  -> Lead finishes the in-flight produce/mark (batch context with its own 10 s deadline),
                   Leader releases the lock explicitly
cl.Flush; cl.Close; pool.Close; admin.Shutdown; otel shutdown      # total ≤ 20 s
```

## Metrics and logs

Label `service="relay"`.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `rm_relay_is_leader` | gauge | — | 1 if this pod holds the advisory lock |
| `rm_relay_leader_changes_total` | counter | `transition` = `acquired` \| `lost` | leadership changes |
| `rm_relay_published_total` | counter | `type` | events published with ack (counts duplicates) |
| `rm_relay_errors_total` | counter | `stage` = `fetch` \| `produce` \| `mark` \| `heartbeat` \| `connect` | failures |
| `rm_relay_pending_rows` | gauge | — | rows with `published_at IS NULL` |
| `rm_relay_oldest_pending_seconds` | gauge | — | age of the oldest pending row |
| `rm_relay_batch_size` | histogram | — | rows per published batch |
| `rm_relay_publish_duration_seconds` | histogram | — | produce + mark of a batch |

Logs: `info` when gaining/losing leadership (with the Postgres backend `pid`); `warn` on produce/mark/heartbeat error; `debug` per batch (`rows`, `duration_ms`). In `debug`, per event: `event_id`, `ride_id`, `type`.

## Acceptance criteria

- [x] `go build ./cmd/relay` and lint pass; `go test ./internal/relay/...` passes without Docker. Verificado: `go build ./...`, `go vet ./...`, `go test ./internal/relay/...` (sem arquivos de teste, conforme AGENTS.md) e `golangci-lint run ./cmd/relay/... ./internal/relay/...` (0 issues). O lint global `golangci-lint run ./...` ainda acusa 3 erros gofmt pré-existentes em `cmd/migrate/main.go`, `cmd/processor/main.go` e `cmd/simulator/main.go` (arquivos CRLF, não tocados por B09).
- [ ] Unit: `toRecord` generates key `ride_id`, headers `event_id` and `type`, value that decodes into `events.Envelope` with `occurred_at` = the row's `created_at` in RFC 3339 UTC and `payload` identical to the `jsonb`; with `traceparent` filled in the row, the `traceparent` header has exactly that value; with `traceparent` NULL, there is no header. Implementado em `record.go`; teste automatizado fora de escopo (AGENTS.md / instrução do subagente).
- [ ] Integration (`postgres:16` + Redpanda; the test creates the `outbox` table (including the `traceparent` column) and the `outbox_pending` index from `database.md` and the `ride-events` topic with 12 partitions): 500 inserted rows (10 rides × 50 versions) are published, all of them end up with `published_at` filled, and for each `ride_id` the `version`s arrive in increasing order in the partition. Teste fora de escopo; requer Docker (pendente).
- [ ] Integration, late row: a row with `created_at` earlier than those already published, inserted later, is also published (proof that there is no watermark). Teste fora de escopo; requer Docker (pendente).
- [ ] Integration, two relays: two instances (each with its own `Leader` and dedicated connection) on the same database; exactly one has `rm_relay_is_leader=1`; with no injected failures, each `event_id` appears **exactly once** in the topic. Teste fora de escopo; requer Docker (pendente).
- [ ] Integration, failover: `SELECT pg_terminate_backend(pid)` on the leader's dedicated connection (from a test admin connection) → the old leader stops publishing and `rm_relay_is_leader` goes to 0 in ≤ 3 s; the other takes over in ≤ 5 s and publishes new rows inserted afterwards. Teste fora de escopo; requer Docker (pendente).
- [ ] Integration, shutdown: cancelling the leader's context releases the lock (`pg_advisory_unlock`) and the follower takes over in ≤ `leaderInterval` + 1 s. Teste fora de escopo; requer Docker (pendente).
- [ ] Integration, crash between publishing and marking: with `afterProduce` returning an error, the batch is published but not marked; when another relay starts, the same `event_id`s are published again (the test sees 2 records with the same `event_id` header), and a test consumer that deduplicates by `event_id` sees each event once. Hook `afterProduce` implementado em `relay.Options`; teste fora de escopo; requer Docker (pendente).
- [ ] Integration, broker down: with produce failing, no row is marked; when the broker comes back, everything is published. Teste fora de escopo; requer Docker (pendente).
- [ ] The leader never calls `pg_try_advisory_lock` more than once per session (verifiable: after 10 s as leader, `pg_locks` shows the lock and a single `pg_advisory_unlock` releases it). Implementado (heartbeat via `pg_locks`); verificação em runtime requer Postgres (pendente).
- [ ] Metrics from the table exposed at `/metrics`. Implementado via `admin.Registerer`; verificação em runtime requer serviço rodando (pendente).

Checks manuais de "How to test" que dependem de cluster/containers (dois relays locais, `rpk`, `psql`, `pg_terminate_backend`) não foram executados, conforme a restrição do subagente.

## How to test

```bash
go test ./internal/relay/...
go test -tags integration ./internal/relay/...
make lint

# manual: two local relays
PG_DSN=postgres://rm:rm@localhost:5432/rm?sslmode=disable KAFKA_BROKERS=localhost:9092 ADMIN_ADDR=:9091 go run ./cmd/relay &
PG_DSN=... KAFKA_BROKERS=... ADMIN_ADDR=:9092 go run ./cmd/relay &
curl -s localhost:9091/metrics | grep rm_relay_is_leader
psql "$PG_DSN" -c "SELECT pid FROM pg_locks WHERE locktype='advisory' AND objid=727274"
psql "$PG_DSN" -c "SELECT pg_terminate_backend(<pid>)"     # the other should take over
rpk topic consume ride-events -n 5 --print-headers
```

## Pitfalls

- **Lock on the pool.** `pool.Exec("SELECT pg_try_advisory_lock…")` pins the lock to an arbitrary connection in the pool; the heartbeat may run on another one and the lock is never released. Use a dedicated `*pgx.Conn`.
- **Reentrancy.** Calling `pg_try_advisory_lock` every 2 s while leader stacks the lock; a single `pg_advisory_unlock` does not release it. Heartbeat via `pg_locks`.
- **Marking partially after a produce error.** Marking only those that got an ack can publish `version` 3 before 2; consumers ignore `version ≤ last seen` and would miss 2. On error, do not mark anything.
- **Watermark by id/`created_at`.** Skips transactions that commit out of order. Always `published_at IS NULL`.
- **`created_at` as local `time.Time`.** Convert to UTC before serializing `occurred_at`.
- **Generating a new traceparent** in the Relay breaks the link with the activity; the header comes from the `outbox.traceparent` column (C13).
- **Re-decoding `payload`** into `map[string]any` changes the order/shape of fields and numbers; pass through the raw `jsonb`.
- **Continuing to publish after losing leadership.** Always derive the batch context from `leadCtx` and check `leadCtx.Err()` before produce and mark.
- **Shutdown without unlock.** Without `pg_advisory_unlock`, the follower only takes over when Postgres notices the end of the session; make the unlock explicit and close the connection.
- **Tests with `auto_create_topics`.** Create `ride-events` with 12 partitions in the test; the cluster does not auto-create.

## Implementer notes

- Contratos inalterados. Usamos `events.TopicRideEvents`, `events.HeaderEventID`, `events.HeaderType`, `events.HeaderTraceparent` e `events.Envelope` de `internal/contracts/events` (F02), e `kafkax`, `pgx`, `httpx`, `logx`, `otelx` e `config` de `internal/platform`.
- `occurred_at` vem de `outbox.created_at` convertido para UTC e truncado a ms; `payload` é passado como `json.RawMessage` sem re-decodificação; `traceparent` é copiado da coluna, sem gerar novo contexto no Relay.
- `MarkPublished` envia `[]pgtype.UUID` para `event_id = ANY($1)` (uuid[]) — o plano de codificação de arrays do pgx foi verificado localmente; `FetchPending` lê uuids em `pgtype.UUID` e converte para texto (o pgx não faz scan de uuid diretamente em `*string`). Nenhuma query do contrato foi alterada.
- Producer: `ProduceSync` do franz-go sobre `kafkax.NewClient` (acks=all, idempotente, linger 5 ms); lote não é paralelizado; `cl.Flush` no shutdown. Erro de produce não marca nenhuma linha do lote.
- `AdvisoryLockKey` e `LeaderInterval` foram exportados em `internal/relay` para uso por `cmd/relay/main.go`; os demais tempos/backoffs permanecem internos.
- O hook `afterProduce` de teste está em `relay.Options` (nil em produção), conforme a especificação, embora os testes de integração estejam fora de escopo.
- Backlog (`rm_relay_pending_rows`, `rm_relay_oldest_pending_seconds`) é coletado por todas as réplicas a cada 5 s, independentemente de ser líder.
- Nenhuma alteração em `go.mod`, `go.sum`, `Makefile` ou `deploy/`. Nenhum arquivo de teste foi criado (fora de escopo por AGENTS.md).
- Pendências: validação em runtime das acceptance criteria de integração, failover, lock e `/metrics` em cluster com Postgres + Redpanda; e os 3 erros gofmt pré-existentes citados acima no lint global.
