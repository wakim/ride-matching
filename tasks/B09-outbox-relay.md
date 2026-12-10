---
id: B09
title: Outbox Relay com advisory lock
track: backend
status: todo
assignee: ""
depends_on: [F02]
contracts: [database.md, events.md, kafka.md, config.md]
---

## Contexto

As activities do `RideWorkflow` (B05, B06) gravam a mudança na corrida **e** o evento na tabela `outbox` na mesma transação (helper `internal/platform/outbox`). Ninguém escreve direto no Kafka: isso evita a escrita dupla Postgres + Kafka (ADR-04). O Relay é quem leva cada linha pendente da `outbox` para o tópico `ride-events`, de onde o Gateway (B10) repassa ao painel e o simulador (B11/B12) descobre para onde dirigir.

Rodam 2 réplicas, mas só uma publica: o líder é quem segura `pg_try_advisory_lock(727274)` numa **conexão dedicada**. Se a conexão cai, a sessão do Postgres morre, o lock é solto e a outra réplica assume. A publicação é at-least-once: o Relay pode cair depois de publicar e antes de marcar `published_at`; nesse caso republica e os consumidores deduplicam por `event_id`.

## Objetivo

Binário `relay` que elege um líder por advisory lock, lê a `outbox` pendente em ordem (`created_at, event_id`), publica em `ride-events` com chave `ride_id` e headers `event_id`, `type` e `traceparent` (copiado de `outbox.traceparent`, `CHANGES.md` C13), com `occurred_at` = `outbox.created_at`, e só marca `published_at` depois do ack.

## Escopo

**Dentro**

- `cmd/relay/main.go`.
- `internal/relay`: eleição de líder, loop de publicação, acesso ao banco, métricas.
- Testes de unidade (montagem do envelope/registro) e integração (Postgres + Redpanda).

**Fora**

- Escrita na outbox (activities, F02 `outbox.Insert`).
- Migrations/schema (I03; nos testes, o teste aplica o DDL da tabela `outbox` de `database.md`).
- Limpeza de linhas antigas publicadas (não pedido).
- Deploy (I06; 2 réplicas fixas).

## Arquivos

Pode criar/alterar:

- `cmd/relay/main.go`
- `internal/relay/**`
- Acréscimos mínimos em `go.mod`/`go.sum`.

Layout sugerido:

```
internal/relay/
  leader.go         // Leader: conexão dedicada, pg_try_advisory_lock, heartbeat
  relay.go          // Relay: loop de publicação enquanto líder
  store.go          // FetchPending, MarkPublished, PendingStats (pool pgx)
  record.go         // linha da outbox -> events.Envelope -> *kgo.Record
  metrics.go
  record_test.go
  relay_integration_test.go     // //go:build integration
```

## Especificação

### Configuração

Comuns: `SERVICE_NAME` (`relay`), `ADMIN_ADDR`, `LOG_LEVEL`, `KAFKA_BROKERS`, `PG_DSN`, `OTEL_EXPORTER_OTLP_ENDPOINT`.
Específicas: `RELAY_BATCH` (default `200`), `RELAY_POLL_MS` (default `100`).

Constantes internas:

| Constante | Valor |
|---|---|
| `advisoryLockKey` | `727274` |
| `leaderInterval` | `2s` (tentativa de lock do seguidor e heartbeat do líder) |
| `heartbeatTimeout` | `1s` |
| `produceTimeout` | `10s` |
| `statsInterval` | `5s` |
| backoff de erro | 100 ms ×2, máx. 5 s |
| tópico | `ride-events` |

### Eleição de líder (`leader.go`)

```go
type Leader struct {
    dsn      string
    key      int64          // 727274
    interval time.Duration  // 2s
    m        *Metrics
    log      *slog.Logger
}

// Run bloqueia até ctx ser cancelado. Sempre que vira líder, chama lead(leadCtx) numa goroutine;
// leadCtx é cancelado no instante em que a liderança é perdida (ou no shutdown).
// Run só volta a tentar o lock depois que lead retornou.
func (l *Leader) Run(ctx context.Context, lead func(leadCtx context.Context)) error
```

Pseudocódigo:

```text
Run(ctx):
  for ctx alive:
    conn, err = pgx.Connect(ctx, dsn)          # conexão DEDICADA (*pgx.Conn), NÃO do pool
    if err: log; sleep(backoff); continue
    leader = false
    ticker = every 2s (primeira tentativa imediata)
    loop:
      select ctx.Done(): goto shutdown
      tick:
        if !leader:
          ok, err = conn.QueryRow(ctx(1s), "SELECT pg_try_advisory_lock($1)", 727274).Scan(&ok)
          if err: goto lost                     # conexão ruim
          if ok: leader = true; gauge rm_relay_is_leader=1; leader_changes{transition="acquired"}++
                 leadCtx, cancelLead = context.WithCancel(ctx); done = go lead(leadCtx)
        else:
          # heartbeat: a sessão ainda existe E ainda segura o lock
          err = conn.QueryRow(ctx(1s),
             "SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype='advisory' AND objid=$1 AND granted AND pid=pg_backend_pid())",
             727274).Scan(&held)
          if err or !held: goto lost
    lost:
      if leader: cancelLead(); <-done; gauge=0; leader_changes{transition="lost"}++; log.Warn
      conn.Close(ctx); sleep(backoff); continue    # nova conexão, volta a ser seguidor
  shutdown:
      if leader: cancelLead(); <-done
                 conn.Exec(ctx(2s), "SELECT pg_advisory_unlock($1)", 727274)   # o outro assume já, sem esperar
                 gauge=0
      conn.Close
```

Regras:

- **Não** chame `pg_try_advisory_lock` de novo enquanto é líder: advisory locks de sessão são reentrantes e o contador cresceria. O heartbeat do líder usa `pg_locks`.
- Use `pgx.Connect` (uma conexão crua) para o lock; um `pgxpool` poderia devolver a conexão ao pool ou trocá-la, e o lock ficaria preso numa conexão que o código não controla.
- Leitura e marcação da outbox usam o **pool** (`internal/platform/pgx`), não a conexão do lock (assim uma query lenta não atrasa o heartbeat).
- Janela de dois publicadores: se o servidor derrubar a sessão do líder sem que ele perceba, o seguidor pode pegar o lock até ~2–3 s antes de o antigo notar no heartbeat. Isso só gera duplicatas (at-least-once), que os consumidores removem por `event_id`. Para reduzir a janela, o loop de publicação confere `leadCtx.Err()` antes de cada produce e antes de cada marcação.
- Opcional: `tcp_keepalives_idle=5` etc. no DSN da conexão dedicada; registre se usar.

### Publicação (`relay.go`)

```go
type Relay struct {
    store    Store          // pool
    producer Producer       // franz-go
    batch    int            // RELAY_BATCH
    pollWait time.Duration  // RELAY_POLL_MS
    afterProduce func() error   // gancho de teste: nil em produção
    m        *Metrics
    log      *slog.Logger
}

func (r *Relay) Lead(leadCtx context.Context)   // passado para Leader.Run; retorna quando leadCtx é cancelado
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

    recs = [toRecord(leadCtx, row) for row in rows]      # mesma ordem
    if leadCtx.Err(): return
    ctx, cancel = WithTimeout(leadCtx, produceTimeout)
    results = producer.ProduceSync(ctx, recs...)
    if results.FirstErr() != nil:
        errors{stage="produce"}++; log.Warn
        # NÃO marca nenhuma linha do lote, nem as que tiveram ack: assim a ordem por ride_id
        # se mantém (republicar é seguro; consumidores deduplicam por event_id).
        sleep(backoff); continue
    rm_relay_published_total += len(recs)
    if afterProduce != nil: if err = afterProduce(); err != nil: return   # simula crash (teste)

    err = store.MarkPublished(ctx, ids)
        UPDATE outbox SET published_at = now() WHERE event_id = ANY($1)
    if err: errors{stage="mark"}++; log.Warn   # linhas serão republicadas (duplicatas)
    if len(rows) < batch: sleep(pollWait)      # lote cheio: segue sem esperar
```

Por que `published_at IS NULL` e não um watermark de id (ADR-04): `created_at` é o `now()` do **início** da transação da activity. Uma transação longa que começou antes pode comitar depois de outras já publicadas; com watermark ela seria pulada para sempre. Com `published_at IS NULL` ela aparece no próximo ciclo. Dentro de uma mesma corrida as activities são sequenciais (um workflow), então a ordem por `ride_id` é a de `created_at`.

### Registro Kafka (`record.go`)

```go
func toRecord(ctx context.Context, row OutboxRow) (*kgo.Record, error) {
    env := events.Envelope{
        EventID:    row.EventID,          // uuid texto
        Type:       row.Type,
        RideID:     row.RideID,
        Version:    row.Version,
        OccurredAt: row.CreatedAt.UTC(),  // = outbox.created_at (C13); RFC 3339 com ms, ex.: 2026-12-10T21:00:00.123Z
        Payload:    row.Payload,          // json.RawMessage do jsonb, sem re-decodificar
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
    // traceparent: o contexto W3C gravado pela activity (outbox.traceparent, C13), copiado tal qual.
    // NULL → sem header. Assim o trace liga activity → Kafka → consumidores.
    if row.Traceparent != nil && *row.Traceparent != "" {
        kafkax.SetHeader(rec, events.HeaderTraceparent, *row.Traceparent)
    }
    return rec, err
}
```

- O span próprio do Relay (`relay.publish`, opcional) pode usar `kafkax.ContextFromTraceparent` (F02) como pai, mas **não** substitui o header: o valor publicado é o da coluna.

- Use o tipo `events.Envelope` da F02 (campos/JSON tags de `events.md`). Se `OccurredAt` for `string` no tipo da F02, formate com `time.RFC3339Nano` truncado a ms.
- `payload` vem do `jsonb`; leia como `[]byte`/`json.RawMessage` e repasse intacto.
- Producer: `acks=all`, idempotente, `linger ≤ 5 ms` (helper `kafkax`). Não paralelize o produce de um lote.

### Métricas de backlog

A cada `statsInterval`, **cada** réplica (líder ou não) roda:

```sql
SELECT count(*), coalesce(extract(epoch FROM now() - min(created_at)), 0)
  FROM outbox WHERE published_at IS NULL;
```

e atualiza `rm_relay_pending_rows` e `rm_relay_oldest_pending_seconds`. Assim o backlog fica visível mesmo sem líder. Dashboards devem usar `max()` entre pods.

### `main.go`

```text
cfg := config.Load()          # + RELAY_BATCH, RELAY_POLL_MS
log, otel, admin (readyz = pool.Ping ok && kafka Ping ok; NÃO depende de ser líder)
pool := pgx.NewPool(ctx, cfg.PGDSN)
cl := kafkax.NewProducerClient(cfg)
relay := relay.New(...); leader := relay.NewLeader(cfg.PGDSN, 727274, 2s, ...)
go stats loop
go leader.Run(runCtx, relay.Lead)
<-SIGTERM
cancel(runCtx)  -> Lead termina o produce/mark em curso (contexto do lote com prazo próprio de 10 s),
                   Leader solta o lock explicitamente
cl.Flush; cl.Close; pool.Close; admin.Shutdown; otel shutdown      # total ≤ 20 s
```

## Métricas e logs

Label `service="relay"`.

| Métrica | Tipo | Labels | Significado |
|---|---|---|---|
| `rm_relay_is_leader` | gauge | — | 1 se este pod segura o advisory lock |
| `rm_relay_leader_changes_total` | counter | `transition` = `acquired` \| `lost` | mudanças de liderança |
| `rm_relay_published_total` | counter | `type` | eventos publicados com ack (conta duplicatas) |
| `rm_relay_errors_total` | counter | `stage` = `fetch` \| `produce` \| `mark` \| `heartbeat` \| `connect` | falhas |
| `rm_relay_pending_rows` | gauge | — | linhas com `published_at IS NULL` |
| `rm_relay_oldest_pending_seconds` | gauge | — | idade da linha pendente mais antiga |
| `rm_relay_batch_size` | histogram | — | linhas por lote publicado |
| `rm_relay_publish_duration_seconds` | histogram | — | produce + mark de um lote |

Logs: `info` ao ganhar/perder liderança (com `pid` do backend Postgres); `warn` em erro de produce/mark/heartbeat; `debug` por lote (`rows`, `duration_ms`). Em `debug`, por evento: `event_id`, `ride_id`, `type`.

## Critérios de aceite

- [ ] `go build ./cmd/relay` e lint passam; `go test ./internal/relay/...` passa sem Docker.
- [ ] Unidade: `toRecord` gera chave `ride_id`, headers `event_id` e `type`, valor que decodifica em `events.Envelope` com `occurred_at` = `created_at` da linha em RFC 3339 UTC e `payload` idêntico ao `jsonb`; com `traceparent` preenchido na linha, o header `traceparent` tem exatamente esse valor; com `traceparent` NULL, não há header.
- [ ] Integração (`postgres:16` + Redpanda; o teste cria a tabela `outbox` (inclusive a coluna `traceparent`) e o índice `outbox_pending` de `database.md` e o tópico `ride-events` com 12 partições): 500 linhas inseridas (10 corridas × 50 versões) são publicadas, todas ficam com `published_at` preenchido, e para cada `ride_id` as `version` chegam em ordem crescente na partição.
- [ ] Integração, linha atrasada: uma linha com `created_at` anterior às já publicadas, inserida depois, também é publicada (prova de que não há watermark).
- [ ] Integração, dois relays: duas instâncias (cada uma com seu `Leader` e conexão dedicada) no mesmo banco; exatamente uma tem `rm_relay_is_leader=1`; sem falhas injetadas, cada `event_id` aparece **uma única vez** no tópico.
- [ ] Integração, failover: `SELECT pg_terminate_backend(pid)` na conexão dedicada do líder (de uma conexão admin do teste) → o líder antigo para de publicar e `rm_relay_is_leader` vai a 0 em ≤ 3 s; o outro assume em ≤ 5 s e publica linhas novas inseridas depois.
- [ ] Integração, shutdown: cancelar o contexto do líder libera o lock (`pg_advisory_unlock`) e o seguidor assume em ≤ `leaderInterval` + 1 s.
- [ ] Integração, crash entre publicar e marcar: com `afterProduce` retornando erro, o lote é publicado mas não marcado; ao subir outro relay, os mesmos `event_id` são publicados de novo (o teste vê 2 registros com o mesmo header `event_id`), e um consumidor de teste que deduplica por `event_id` vê cada evento uma vez.
- [ ] Integração, broker fora: com produce falhando, nenhuma linha é marcada; quando o broker volta, tudo é publicado.
- [ ] O líder nunca chama `pg_try_advisory_lock` mais de uma vez por sessão (verificável: após 10 s como líder, `pg_locks` mostra o lock e um único `pg_advisory_unlock` o libera).
- [ ] Métricas da tabela expostas em `/metrics`.

## Como testar

```bash
go test ./internal/relay/...
go test -tags integration ./internal/relay/...
make lint

# manual: dois relays locais
PG_DSN=postgres://rm:rm@localhost:5432/rm?sslmode=disable KAFKA_BROKERS=localhost:9092 ADMIN_ADDR=:9091 go run ./cmd/relay &
PG_DSN=... KAFKA_BROKERS=... ADMIN_ADDR=:9092 go run ./cmd/relay &
curl -s localhost:9091/metrics | grep rm_relay_is_leader
psql "$PG_DSN" -c "SELECT pid FROM pg_locks WHERE locktype='advisory' AND objid=727274"
psql "$PG_DSN" -c "SELECT pg_terminate_backend(<pid>)"     # o outro deve assumir
rpk topic consume ride-events -n 5 --print-headers
```

## Armadilhas

- **Lock no pool.** `pool.Exec("SELECT pg_try_advisory_lock…")` prende o lock numa conexão qualquer do pool; o heartbeat pode rodar em outra e o lock nunca é solto. Use `*pgx.Conn` dedicada.
- **Reentrância.** Chamar `pg_try_advisory_lock` a cada 2 s sendo líder empilha o lock; um único `pg_advisory_unlock` não solta. Heartbeat via `pg_locks`.
- **Marcar parcialmente após erro de produce.** Marcar só os que tiveram ack pode publicar `version` 3 antes da 2; consumidores ignoram `version ≤ última vista` e perderiam a 2. Em erro, não marque nada.
- **Watermark por id/`created_at`.** Pula transações que comitam fora de ordem. Sempre `published_at IS NULL`.
- **`created_at` como `time.Time` local.** Converta para UTC antes de serializar `occurred_at`.
- **Gerar um traceparent novo** no Relay quebra a ligação com a activity; o header vem da coluna `outbox.traceparent` (C13).
- **Re-decodificar `payload`** em `map[string]any` muda a ordem/forma dos campos e números; repasse o `jsonb` bruto.
- **Continuar publicando após perder a liderança.** Sempre derive o contexto do lote de `leadCtx` e confira `leadCtx.Err()` antes do produce e do mark.
- **Shutdown sem unlock.** Sem `pg_advisory_unlock`, o seguidor só assume quando o Postgres perceber o fim da sessão; explicite o unlock e feche a conexão.
- **Testes com `auto_create_topics`.** Crie `ride-events` com 12 partições no teste; o cluster não auto-cria.

## Notas do implementador

