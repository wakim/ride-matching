---
id: B02
title: "Location Processor: consumo, GEO, last_seen"
track: backend
status: todo
assignee: ""
depends_on: [F02]
contracts: [events.md, kafka.md, valkey.md, config.md]
---

## Contexto

O Location Processor consome o tópico `locations` (produzido pelo Ingest, B01) e mantém no Valkey o índice geográfico usado pelo matching: `drivers:all` e `passengers:all` (GEO) e `drivers:last_seen` (ZSET). O worker (`FindCandidates`, B05) faz `GEOSEARCH drivers:all` e filtra por `last_seen`; o simulador (B12) usa o GEO para se recuperar após restart; a Ride API usa `GEOPOS` no modo manual.

Esta tarefa entrega o **esqueleto completo do serviço** (consumo, commit, GEO, métricas, shutdown) e um **ponto de extensão** `TripHandler`, que a B03 implementa para a lógica de corrida (script Lua, geofence, Updates ao Temporal). Até a B03 existir, o handler padrão é no-op.

Escala: KEDA pelo lag do group `processor`, máximo 12 réplicas (uma por partição).

## Objetivo

Binário `processor` que consome `locations` no consumer group `processor` (cooperative-sticky, at-least-once, commit após cada lote processado), aplica `GEOADD`/`ZADD` em pipeline por partição e entrega, na ordem, os itens de **motorista** (`kind = driver`) com `ride_id` a um `TripHandler` injetável.

## Escopo

**Dentro**

- `cmd/processor/main.go`.
- `internal/location`: consumidor, processamento por partição, escrita GEO/last_seen, interface `TripHandler` + `NoopTripHandler`, métricas.
- Testes de unidade e integração (Redpanda + Valkey via testcontainers).

**Fora**

- Tudo que é corrida: script `apply_trip_position.lua`, Postgres, Temporal, geofence → B03 (arquivos `internal/location/trip*`).
- Variáveis `GEOFENCE_*` e `MAX_PLAUSIBLE_SPEED_KMH` (lidas pela B03).
- Deploy/KEDA (I06/I08).

## Arquivos

Pode criar/alterar:

- `cmd/processor/main.go`
- `internal/location/**` **exceto** arquivos cujo nome começa com `trip` (esses são da B03)
- Acréscimos mínimos em `go.mod`/`go.sum`.

Layout sugerido:

```
internal/location/
  handler.go        // interface TripHandler, NoopTripHandler
  processor.go      // type Processor, New, Run (loop de poll/commit)
  partition.go      // processPartition: decode, GEO pipeline, chamada ao TripHandler
  geo.go            // montagem dos comandos GEOADD/ZADD (valkey-go)
  decode.go         // decode + validação mínima de LocationItem
  metrics.go        // rm_processor_*
  processor_test.go
  processor_integration_test.go   // //go:build integration
```

> **Wiring da B03 (`CHANGES.md` C26):** deixe em `cmd/processor/main.go` **uma única linha marcada** onde o `TripHandler` é construído: `tripHandler, err := location.NewNoopTripHandler(tripDeps) // B03:TRIP_HANDLER`. A B03 altera **só essa linha** (troca o construtor por um dela em `internal/location/trip*`, que cria Postgres/Temporal por conta própria a partir de `tripDeps`). Para isso, esta tarefa entrega em `handler.go`:
>
> ```go
> // TripDeps reúne o que um TripHandler pode precisar, montado pelo main antes da linha marcada.
> type TripDeps struct {
>     Common     config.Common          // PG_DSN, TEMPORAL_*, etc.
>     Valkey     valkey.Client
>     Admin      *httpx.Admin           // para AddCheck no /readyz
>     Registerer prometheus.Registerer
>     Log        *slog.Logger
> }
> func NewNoopTripHandler(TripDeps) (TripHandler, error) // devolve NoopTripHandler{}
> ```
>
> E o `Processor.Run`, depois do commit final, chama `Close()` do `TripHandler` se ele implementar `io.Closer` (assim a B03 fecha Postgres/Temporal sem editar o `main`). Essa é a exceção de propriedade de arquivo prevista no `TODO.md`; não crie nada com prefixo `trip` aqui.

## Especificação

### Configuração

Comuns: `SERVICE_NAME` (`processor`), `ADMIN_ADDR` (`:9090`), `LOG_LEVEL`, `KAFKA_BROKERS`, `VALKEY_ADDR`, `OTEL_EXPORTER_OTLP_ENDPOINT`. O processor não tem `HTTP_ADDR` público (só admin). Nenhuma variável nova.

Constantes internas:

| Constante | Valor |
|---|---|
| tópico | `locations` |
| group | `processor` |
| `maxPollRecords` | `5000` (por `PollRecords`) |
| `retryBackoff` | 200 ms inicial, ×2, máx. 5 s |
| `processDeadlineOnShutdown` | 15 s |

### Interface `TripHandler` (`handler.go`)

```go
package location

// TripHandler recebe os itens com ride_id de UMA partição, na ordem do offset.
// Chamado no máximo uma vez por partição por lote, depois que o GEO desse lote foi gravado.
// Implementações devem ser seguras para chamadas concorrentes (partições diferentes
// são processadas em paralelo).
// Retornar erro significa falha transitória de infraestrutura: o Processor NÃO faz commit,
// espera retryBackoff e reprocessa o lote inteiro da partição (GEO + TripHandler).
// Problemas de um item (corrida inexistente, Update recusado...) devem ser tratados
// dentro do handler e NÃO devem virar erro.
type TripHandler interface {
    HandleTrip(ctx context.Context, partition int32, items []events.LocationItem) error
}

type NoopTripHandler struct{}

func (NoopTripHandler) HandleTrip(context.Context, int32, []events.LocationItem) error { return nil }
```

Regra de quem entra em `items`: todo item com `kind = driver` **e** `ride_id != ""`. Posições de passageiro, mesmo com `ride_id`, alimentam só o GEO (`passengers:all`) e nunca chegam ao `TripHandler` (`events.md`, `valkey.md`, C14).

### Processor (`processor.go`)

```go
type Options struct {
    Brokers      []string
    Group        string          // "processor"
    Topic        string          // "locations"
    ResetOffset  kgo.Offset      // default kgo.NewOffset().AtEnd() ("latest na primeira vez"); testes usam AtStart()
    Trip         TripHandler     // nil => NoopTripHandler
}

func New(opts Options, vk valkey.Client, m *Metrics, log *slog.Logger) (*Processor, error)
func (p *Processor) Run(ctx context.Context) error   // bloqueia até ctx cancelado; faz commit final e fecha o cliente
func (p *Processor) Ready() bool                      // para /readyz
```

Cliente franz-go (via helper de `kafkax` se existir, senão `kgo.NewClient` direto):

```go
kgo.SeedBrokers(opts.Brokers...),
kgo.ConsumerGroup("processor"),
kgo.ConsumeTopics("locations"),
kgo.Balancers(kgo.CooperativeStickyBalancer()),
kgo.ConsumeResetOffset(opts.ResetOffset),
kgo.DisableAutoCommit(),
kgo.BlockRebalanceOnPoll(),                // nenhuma partição é revogada no meio de um lote
kgo.OnPartitionsRevoked(p.onRevoked),      // commit síncrono do que já foi processado
kgo.OnPartitionsLost(p.onLost),            // só log + métrica; não comita
```

Loop principal (pseudocódigo):

```text
Run(ctx):
  for:
    fetches = cl.PollRecords(ctx, maxPollRecords)
    if ctx cancelado (fetches.IsClientClosed() ou ctx.Err()): break
    fetches.EachError(log + rm_processor_fetch_errors_total)      # erros de fetch não param o loop

    parts = agrupar fetches por partição (fetches.EachPartition), mantendo a ordem de offset
    g = errgroup                                                   # uma goroutine por partição do lote
    for each part in parts:
        g.Go(processPartitionWithRetry(ctx', part))                # ctx' = contexto do lote (ver shutdown)
    g.Wait()

    cl.CommitRecords(ctxCommit, todosOsRegistrosProcessados...)    # commit do maior offset+1 de cada partição
        erro de commit: log + rm_processor_commit_errors_total (o lote será reentregue; é idempotente)
    atualizar rm_processor_lag_records{partition} = HighWatermark - (últimoOffset+1)
    cl.AllowRebalance()                                            # libera rebalance pendente ENTRE lotes
  commit final; cl.AllowRebalance(); cl.Close()                    # Close sai do group → rebalance cooperativo

processPartitionWithRetry(ctx, part):
  for attempt = 0..:
      err = processPartition(ctx, part)
      if err == nil: return nil
      rm_processor_batch_retries_total++ ; ready=false após 3 falhas seguidas
      if ctx.Err() != nil: return ctx.Err()      # shutdown: não comita essa partição
      sleep(backoff(attempt))                    # 200ms, 400ms, ... máx 5s
  (ready volta a true no primeiro sucesso)
```

Se `processPartitionWithRetry` retornar erro por shutdown, **não inclua** os registros daquela partição no commit (eles serão reentregues a quem assumir a partição).

### Processamento de uma partição (`partition.go`)

```text
processPartition(ctx, part):
  items = []LocationItem (ordem de offset)
  for rec in part.Records:
      it, err = decode(rec.Value)
      if err: log (rate-limited) com partition/offset; rm_processor_bad_messages_total++; continue
      items.append(it)
  rm_processor_records_total{result="ok"} += len(items)

  # 1. GEO: um pipeline por partição
  lastByEntity = map[entity_id]LocationItem   # vence o ÚLTIMO item da entidade no lote (maior offset)
  cmds = []
  drivers   -> 1 comando GEOADD drivers:all    lng lat "<id>" ... (vários membros)
  passengers-> 1 comando GEOADD passengers:all lng lat "<id>" ...
  drivers   -> 1 comando ZADD drivers:last_seen GT <sent_at_ms> "<id>" ...
  resps = vk.DoMulti(ctx, cmds...)
  qualquer resp com erro -> return fmt.Errorf("geo pipeline: %w", err)   # retry do lote

  # 2. Corrida: itens de motorista com ride_id, TODOS (não só o último), na ordem (C14)
  trip = filter(items, it.Kind == "driver" && it.RideID != "")
  if len(trip) > 0:
      if err = TripHandler.HandleTrip(ctx, part.Partition, trip); err != nil:
          return fmt.Errorf("trip handler: %w", err)                     # retry do lote
  return nil
```

Regras exatas do Valkey (`valkey.md`):

- `drivers:all` e `passengers:all`: membro = **só o número** (`"42"`, não `"driver:42"`). Extraia de `entity_id` com `strings.CutPrefix`. `GEOADD key lng lat member` — atenção: longitude primeiro.
- `drivers:last_seen`: membro = `driver_id` (texto), score = `sent_at_ms`. Use `ZADD ... GT` para que uma reentrega antiga não faça o score voltar. Passageiros **não** entram em `last_seen`.
- Sem TTL nessas chaves.
- Com valkey-go: `vk.B().Geoadd().Key("drivers:all").LongitudeLatitudeMember().LongitudeLatitudeMember(lng, lat, id)...Build()` e `vk.B().Zadd().Key("drivers:last_seen").Gt().ScoreMember().ScoreMember(float64(sentAt), id)...Build()`. `DoMulti` manda tudo num round-trip.

Decodificação mínima (`decode.go`): `json.Unmarshal` em `events.LocationItem`; rejeite (bad message) se `entity_id` não tiver prefixo `driver:`/`passenger:` com inteiro, ou `kind` não bater. Não repita toda a validação do Ingest.

### Por que a ordem por entidade é preservada, e por que o lote é por partição

1. O Ingest produz com chave `entity_id`; o particionador manda todos os registros de `driver:42` para a **mesma** partição, e o Kafka garante ordem dentro de uma partição.
2. Num group, cada partição tem **um único** consumidor por vez. O Processor processa os registros de uma partição **sequencialmente, em ordem de offset**; só partições diferentes rodam em paralelo. Como entidades diferentes nunca compartilham ordem, paralelizar por partição é seguro e paralelizar dentro da partição não é.
3. O commit é por partição (offset do último registro processado + 1). Agrupar o trabalho por partição faz com que "processado" e "comitado" tenham a mesma unidade: em caso de erro ou revogação, reprocessa-se exatamente o trecho não comitado daquela partição, sem afetar as outras.
4. `BlockRebalanceOnPoll` + `AllowRebalance` entre lotes garantem que uma partição não muda de dono no meio de um lote (o novo dono não começa antes do commit do antigo). Sem isso, dois pods poderiam aplicar posições da mesma entidade ao mesmo tempo e a B03 contaria distância fora de ordem.
5. No GEO, só o último item da entidade no lote importa (estado = posição atual); na corrida, todos importam (distância acumulada), por isso o `TripHandler` recebe a lista completa e ordenada.
6. Reentregas (at-least-once) são inofensivas: `GEOADD` é idempotente, `ZADD GT` não regride e o script da B03 descarta `seq <= last_seq`.

### `main.go`

```text
cfg := config.Load()
log, otel, admin (readyz = Valkey PING ok && processor.Ready())
vk := valkeyx.New(ctx, cfg)                 // cliente valkey-go da F02
tripDeps := location.TripDeps{Common: cfg, Valkey: vk, Admin: admin, Registerer: admin.Registerer, Log: log}
tripHandler, err := location.NewNoopTripHandler(tripDeps) // B03:TRIP_HANDLER  (única linha que a B03 altera)
if err != nil { fatal }
p := location.New(location.Options{..., ResetOffset: kgo.NewOffset().AtEnd(), Trip: tripHandler}, vk, metrics, log)
go p.Run(runCtx)
<-SIGTERM
cancel(runCtx); esperar Run retornar (ele termina o lote atual com prazo processDeadlineOnShutdown, comita e fecha)
vk.Close(); admin.Shutdown; otel shutdown       # total ≤ 20 s
```

Para que o lote atual possa terminar após o SIGTERM, use dois contextos: `pollCtx` (cancelado no SIGTERM, interrompe `PollRecords`) e `workCtx` (cancelado só após `processDeadlineOnShutdown`), usado em `processPartition` e no commit final.

## Métricas e logs

Label `service="processor"` em todas.

| Métrica | Tipo | Labels | Significado |
|---|---|---|---|
| `rm_processor_records_total` | counter | `result` = `ok` \| `bad` | registros decodificados ou descartados |
| `rm_processor_bad_messages_total` | counter | — | **nome obrigatório (`kafka.md`)**: mensagens que não decodificam/validam |
| `rm_processor_batch_duration_seconds` | histogram | — | duração de um lote (poll → commit) |
| `rm_processor_batch_records` | histogram | — | registros por lote |
| `rm_processor_partition_duration_seconds` | histogram | — | processamento de uma partição |
| `rm_processor_batch_retries_total` | counter | — | retries de partição por erro transitório |
| `rm_processor_lag_records` | gauge | `partition` | `HighWatermark - próximo offset`, após cada lote |
| `rm_processor_commit_errors_total` | counter | — | falhas de commit |
| `rm_processor_fetch_errors_total` | counter | — | erros de fetch |
| `rm_processor_geo_writes_total` | counter | `key` = `drivers:all` \| `passengers:all` \| `drivers:last_seen` | membros escritos |
| `rm_processor_partitions_assigned` | gauge | — | partições atribuídas a este pod |
| `rm_processor_rebalances_total` | counter | `event` = `assigned` \| `revoked` \| `lost` | eventos de rebalance |

Logs: `info` em assign/revoke com a lista de partições; `warn` em retry com `partition`, `attempt`, `error`; `warn` rate-limited (1/s) em bad message com `partition`, `offset`. Nada por item em `info`.

## Critérios de aceite

- [ ] `go build ./cmd/processor` e lint passam; `go test ./internal/location/...` passa sem Docker.
- [ ] Teste de unidade: dado um lote com várias posições da mesma entidade, os comandos GEO usam só a última; membros são `"42"` (sem prefixo); passageiros não geram `ZADD`; `TripHandler` recebe **todos** os itens de motorista com `ride_id` na ordem original e **nenhum** item de passageiro (mesmo com `ride_id`/`phase=trip`), que mesmo assim vai para `passengers:all`.
- [ ] `cmd/processor/main.go` tem exatamente uma linha com o marcador `// B03:TRIP_HANDLER`, e `TripDeps`/`NewNoopTripHandler` existem; `Run` chama `Close()` de um `TripHandler` que implemente `io.Closer` (teste com fake).
- [ ] Integração (`//go:build integration`, Redpanda + `valkey/valkey:8.0`; o teste cria `locations` com 12 partições e usa `ResetOffset: AtStart()`): após produzir posições de `driver:42` e `passenger:7`, `GEOPOS drivers:all 42` ≈ posição enviada (tolerância 1e-5), `GEOPOS passengers:all 7` idem, `ZSCORE drivers:last_seen 42 == sent_at_ms`, `ZSCORE drivers:last_seen 7` ausente.
- [ ] Integração: uma mensagem não-JSON no meio do tópico incrementa `rm_processor_bad_messages_total` e o processamento segue para as próximas.
- [ ] Integração, at-least-once: `TripHandler` falso que falha nas 2 primeiras chamadas → o lote é reprocessado, o handler acaba recebendo os itens, e o offset só é comitado depois do sucesso (verificar com `kadm.FetchOffsets` do group `processor`).
- [ ] Integração, commit: processar N registros, parar o processor, subir outro com o mesmo group → o `TripHandler` do segundo não recebe nenhum dos N registros.
- [ ] Integração, ordem: 50 entidades × 20 `seq` com `ride_id`; o `TripHandler` falso registra, por entidade, que os `seq` chegaram estritamente crescentes.
- [ ] Integração, cooperative-sticky: dois `Processor` no mesmo group consomem juntos; todas as mensagens são processadas e nenhuma partição é processada pelos dois ao mesmo tempo (o handler falso detecta chamadas concorrentes para a mesma partição e falha o teste).
- [ ] `ZADD GT`: reentregar uma posição com `sent_at_ms` menor não diminui o score.
- [ ] SIGTERM/cancel durante um lote: o lote termina, é comitado e `Run` retorna em < 20 s.
- [ ] Métricas obrigatórias aparecem em `/metrics`; `rm_processor_lag_records` cai para 0 após consumir tudo.

## Como testar

```bash
go test ./internal/location/...
go test -tags integration ./internal/location/... -run Processor
make lint

# manual com Redpanda e Valkey locais:
KAFKA_BROKERS=localhost:9092 VALKEY_ADDR=localhost:6379 OTEL_EXPORTER_OTLP_ENDPOINT= go run ./cmd/processor
# (produza via ingest ou rpk) e confira:
valkey-cli GEOPOS drivers:all 42
valkey-cli ZRANGE drivers:last_seen 0 -1 WITHSCORES
curl -s localhost:9090/metrics | grep rm_processor_
```

## Armadilhas

- **`latest` em testes.** Com `AtEnd()`, mensagens produzidas antes do group entrar são puladas e o teste fica intermitente. Por isso `ResetOffset` é opção; testes usam `AtStart()`, produção usa `AtEnd()`.
- **Ordem lng/lat no GEOADD.** Valkey recebe longitude primeiro. Inverter grava pontos inválidos (latitude do Rio vira longitude) ou falha.
- **Prefixo no membro.** Membro `"driver:42"` quebra `FindCandidates` (B05), que espera `"42"`.
- **Commit antes de processar** (autocommit ligado) perde posições/geofence em crash. `DisableAutoCommit` é obrigatório.
- **Esquecer `AllowRebalance`.** Com `BlockRebalanceOnPoll`, o rebalance fica travado até `AllowRebalance()`; esquecer trava o group inteiro quando entra outro pod (KEDA escalando).
- **Retry infinito sem olhar `ctx`.** O backoff deve sair no shutdown, senão o pod não termina em 20 s.
- **Paralelizar dentro da partição** (por exemplo, um worker pool sobre todos os itens do lote) quebra a ordem por entidade que a B03 exige.
- **Pipeline gigante.** Uma partição com 5000 itens vira poucos comandos com muitos membros (um `GEOADD` por chave), não 5000 comandos. Ok para o volume do projeto.
- **Logar cada mensagem ruim** pode inundar o stdout; use rate limit.

## Notas do implementador

