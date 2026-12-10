---
id: B01
title: Location Ingest
track: backend
status: todo
assignee: ""
depends_on: [F02]
contracts: [events.md, http-api.md, kafka.md, config.md]
---

## Contexto

O simulador (B11) manda, a cada tick, **um lote** com a posição de todos os carros e passageiros do pod para `POST /v1/locations` e só manda o próximo lote depois da resposta. O Ingest é a porta de entrada do fluxo GPS (`docs/architecture.md`, fluxo 1): valida cada item, produz no tópico `locations` com chave `entity_id` e só responde depois do ack do Kafka. É essa resposta síncrona, somada ao fato de cada entidade pertencer a um único pod do simulador, que garante a **ordem por entidade** dentro da partição; o Processor (B02/B03) e o Gateway (B10) dependem disso.

O serviço é stateless e escala por HPA (CPU). Ele não toca Valkey, Postgres nem Temporal.

## Objetivo

Binário `ingest` que expõe `POST /v1/locations`, valida os itens de acordo com `events.md`, produz os válidos em `locations` de forma síncrona por lote (com `traceparent` nos headers) e responde `200 {"accepted": n, "rejected": [...]}`, `400 invalid_body`, `413 batch_too_large` / `413 body_too_large` ou `503 kafka_unavailable` (`http-api.md`, `CHANGES.md` C18).

## Escopo

**Dentro**

- `cmd/ingest/main.go`: config, logs, OTel, servidor admin, servidor HTTP público, cliente Kafka, shutdown gracioso.
- `internal/ingest`: handler HTTP, validação, montagem dos registros Kafka, métricas.
- Testes de unidade (validação, handler com produtor falso) e de integração (Redpanda via testcontainers).

**Fora**

- Criação de tópicos (I02; nos testes, o próprio teste cria).
- Deploy, values do Helm, Tilt (I06).
- Qualquer deduplicação por `seq` (é do Processor; o Ingest repassa duplicatas sem problema).
- Autenticação (rede interna, sem auth).

## Arquivos

Pode criar/alterar:

- `cmd/ingest/main.go`
- `internal/ingest/**` (sugestão abaixo)
- Acréscimos mínimos em `go.mod`/`go.sum`, se necessário.

Layout sugerido:

```
internal/ingest/
  handler.go          // http.Handler de POST /v1/locations
  validate.go         // embrulha events.LocationItem.Validate (F02) e devolve o código
  records.go          // LocationItem -> *kgo.Record (chave, valor, headers)
  producer.go         // interface Producer + implementação sobre kafkax/franz-go
  metrics.go          // registro das métricas rm_ingest_*
  validate_test.go
  handler_test.go
  ingest_integration_test.go   // //go:build integration
```

## Especificação

### Configuração (`internal/platform/config`)

Comuns: `SERVICE_NAME` (default `ingest`), `HTTP_ADDR` (`:8080`), `ADMIN_ADDR` (`:9090`), `LOG_LEVEL`, `KAFKA_BROKERS`, `OTEL_EXPORTER_OTLP_ENDPOINT`.
Específica: `INGEST_MAX_BATCH` (default `5000`).

Não crie variáveis novas. Constantes internas (não configuráveis):

| Constante | Valor | Uso |
|---|---|---|
| `maxBodyBytes` | `8 MiB` (`api.IngestMaxBodyBytes` da F02; `http-api.md`, C18) | `http.MaxBytesReader` |
| `produceTimeout` | `5s` | prazo do produce síncrono de um lote |
| tópico | `locations` | use a constante de `internal/contracts/events` (ou `kafkax`) definida pela F02, nunca a string solta espalhada |

### Rota

`POST /v1/locations`, `Content-Type: application/json`, corpo `{"items": [LocationItem]}` (tipo Go da F02 em `internal/contracts/api`, ex.: `api.LocationBatch{Items []events.LocationItem}`; se o nome for outro, use o que existir). Qualquer outro método na rota → `405` com `{"error":"method_not_allowed","message":"..."}`.

Fluxo do handler (pseudocódigo):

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
        accepted = append(accepted, toRecord(r.Context(), it))   // preserva a ordem do lote

    if len(accepted) > 0:
        ctx, cancel = context.WithTimeout(r.Context(), produceTimeout)
        err = producer.ProduceBatch(ctx, accepted)    // síncrono: retorna depois do ack de TODOS
        if err != nil:
            log.Warn(...); métricas
            -> 503 {"error":"kafka_unavailable","message": err.Error()}
    -> 200 {"accepted": len(accepted), "rejected": rejected}    // rejected nunca é null: [] quando vazio
```

Detalhes:

- Lote vazio (`{"items": []}`) → `200 {"accepted":0,"rejected":[]}` sem chamar o Kafka.
- `{"items": null}` ou campo ausente → `400 invalid_body`.
- Um item com tipo errado (ex.: `"lat": "x"`) faz o JSON inteiro falhar → `400 invalid_body` (contrato: "se o JSON não decodifica").
- Campos desconhecidos são ignorados (não use `DisallowUnknownFields`).
- Erros sempre no formato `{"error": "<codigo>", "message": "<texto>"}` (`http-api.md`).
- Em `503`, o cliente repete o lote inteiro. Itens que chegaram a ter ack serão produzidos de novo; isso é seguro porque o Processor descarta `seq` repetido. **Não** tente "produzir só o que faltou".

### Validação (`Validate(it events.LocationItem) (reason string, ok bool)`)

Regras e códigos de `events.md` (lista fechada, `CHANGES.md` C18). A implementação é `events.LocationItem.Validate()` da F02 (função pura); `internal/ingest` só converte o `*events.ValidationError` em `reason`. Não reimplemente as regras nem invente códigos. A primeira regra que falhar define o `reason`:

| Ordem | Regra | `reason` |
|---|---|---|
| 1 | `entity_id` casa `^(driver\|passenger):[1-9][0-9]{0,9}$` | `invalid_entity_id` |
| 2 | `kind` ∈ {`driver`, `passenger`} e igual ao prefixo de `entity_id` | `kind_mismatch` |
| 3 | `seq > 0` | `invalid_seq` |
| 4 | `lat`/`lng` finitos e dentro da bbox do Rio (`geo.RioBBox`: `-43.80 ≤ lng ≤ -43.09`, `-23.08 ≤ lat ≤ -22.74`, `config.md`) | `outside_area` |
| 5 | `speed_kmh ≥ 0` e finito | `invalid_speed` |
| 6 | `0 ≤ heading ≤ 360` | `invalid_heading` |
| 7 | `phase` vazia ou ∈ {`pickup`,`trip`}; `phase` presente exige `ride_id` | `invalid_phase` |
| 8 | `ride_id` presente exige `phase` | `ride_id_without_phase` |

Esses 8 códigos são a lista fechada usada nas métricas (label `reason`) e na resposta. O contrato não tem código para `sim_ts_ms`/`sent_at_ms`, então eles não são validados aqui.

### Registro Kafka (`toRecord`)

```go
func toRecord(ctx context.Context, it events.LocationItem) *kgo.Record {
    value, _ := json.Marshal(it)            // re-serializa o item validado (forma canônica)
    rec := &kgo.Record{Topic: "locations", Key: []byte(it.EntityID), Value: value}
    // traceparent: injete o contexto W3C do span da requisição HTTP
    otel.GetTextMapPropagator().Inject(ctx, kafkax.HeaderCarrier(rec)) // use o helper da F02 se existir
    return rec
}
```

- Chave = `entity_id` (ex.: `driver:42`). Isso define a partição (hash do franz-go) e portanto a ordem por entidade.
- Header `traceparent` sempre que houver span ativo (o `httpx` da F01 deve envolver o handler com instrumentação OTel HTTP; confirme e, se não houver, crie o span em `handler.go` com `otel.Tracer("ingest").Start`).
- Não adicione headers `event_id`/`type` (são de `ride-events`).

### Produtor (`producer.go`)

```go
type Producer interface {
    // ProduceBatch produz todos os registros e só retorna depois do ack de todos.
    // Retorna erro se QUALQUER registro falhar.
    ProduceBatch(ctx context.Context, recs []*kgo.Record) error
}

type kafkaProducer struct{ cl *kgo.Client }

func (p *kafkaProducer) ProduceBatch(ctx context.Context, recs []*kgo.Record) error {
    return p.cl.ProduceSync(ctx, recs...).FirstErr()
}
```

- Cliente criado com o helper de `internal/platform/kafkax` (F02): `acks=all`, idempotente, `linger ≤ 5 ms` (`kafka.md#produção`). Se o helper aceitar opções, não mude esses defaults.
- `ProduceSync` preserva a ordem dos registros de mesma chave dentro do lote (producer idempotente com `max in-flight` compatível). Não paralelize o produce de um lote em goroutines.
- Requisições concorrentes (vários pods do simulador) podem produzir ao mesmo tempo: o cliente franz-go é seguro para uso concorrente.

### `main.go`

```text
cfg := config.Load()                       // comuns + INGEST_MAX_BATCH
log := logx.New(cfg)                       // slog JSON, service=ingest
shutdownOTel := otelx.Setup(ctx, cfg)
cl := kafkax.NewProducerClient(cfg)        // nome real do helper da F02
admin := httpx.NewAdminServer(cfg.AdminAddr, readiness: cl.Ping(ctx) com timeout 1s)
mux := http.NewServeMux(); mux.Handle("POST /v1/locations", ingest.NewHandler(...))
srv := httpx.NewServer(cfg.HTTPAddr, mux)  // com instrumentação OTel
start srv, admin
<-SIGTERM/SIGINT
shutdown (máx. 20 s no total):
    1. readyz passa a 503 (pare de receber tráfego novo)
    2. srv.Shutdown(ctx 15s)  // espera lotes em voo terminarem o produce
    3. cl.Flush(ctx); cl.Close()
    4. admin.Shutdown; shutdownOTel
```

Timeouts do servidor HTTP público: `ReadHeaderTimeout 5s`, `ReadTimeout 10s`, `WriteTimeout 15s` (maior que `produceTimeout`).

## Métricas e logs

Todas com label `service="ingest"` (aplicado pelo `otelx`/registry comum).

| Métrica | Tipo | Labels | Significado |
|---|---|---|---|
| `rm_ingest_items_total` | counter | `result` = `accepted` \| `rejected` | itens por resultado (`accepted` só conta após ack) |
| `rm_ingest_rejected_total` | counter | `reason` (lista fechada acima) | recusas por motivo |
| `rm_ingest_batches_total` | counter | `code` = `200` \| `400` \| `413` \| `503` | lotes por status HTTP |
| `rm_ingest_batch_size` | histogram | — | itens por lote (buckets 1, 10, 50, 100, 250, 500, 1000, 2500, 5000) |
| `rm_ingest_produce_duration_seconds` | histogram | `result` = `ok` \| `error` | duração do `ProduceBatch` |
| `rm_ingest_request_duration_seconds` | histogram | `code` | duração total do handler |

Logs (JSON, `slog`):

- `warn` em `503` com `error`, `items`, `trace_id`.
- `debug` por lote com `accepted`, `rejected`, `duration_ms` (não logue por item em `info`; o volume é alto).
- `info` no start (endereços, brokers, `INGEST_MAX_BATCH`) e no shutdown.

## Critérios de aceite

- [ ] `go build ./cmd/ingest` e `golangci-lint` passam.
- [ ] `Validate` tem teste de tabela cobrindo cada um dos 8 `reason` de `events.md` (pelo menos um caso válido e um inválido por regra, incluindo bordas da bbox, `heading` 0 e 360, `phase` sem `ride_id` → `invalid_phase`, `ride_id` sem `phase` → `ride_id_without_phase`); nenhum outro código aparece na resposta.
- [ ] Teste de unidade do handler com `Producer` falso: lote misto (válidos e inválidos) → `200` com `accepted` correto e `rejected` com os `index` originais e `reason`; lote vazio → `200 {"accepted":0,"rejected":[]}` sem chamar o produtor; JSON inválido → `400 invalid_body`; `items` ausente → `400`; mais de `INGEST_MAX_BATCH` itens → `413 batch_too_large`; corpo acima de 8 MiB → `413 body_too_large`; produtor com erro → `503 kafka_unavailable` no formato de erro do contrato.
- [ ] O produtor falso recebe os registros na mesma ordem do lote, com `Key == entity_id` e valor decodificável como `LocationItem` idêntico ao enviado.
- [ ] Teste de integração (`//go:build integration`, Redpanda `docker.redpanda.com/redpandadata/redpanda:v24.2.7`): o teste cria `locations` com 12 partições; envia lote de 300 itens (100 entidades × 3 `seq`) via `httptest` com o handler real; consome o tópico e confere: 300 registros, chave = `entity_id`, header `traceparent` presente (com um `TracerProvider` de teste configurado), e para cada entidade os `seq` aparecem em ordem crescente na sua partição.
- [ ] Teste de integração de falha: com o broker parado (ou cliente apontando para porta fechada) o handler responde `503 kafka_unavailable` em até `produceTimeout` + 1 s.
- [ ] A resposta `200` só é escrita depois do retorno de `ProduceBatch` (garantido pelo teste do produtor falso que bloqueia até um canal ser liberado: a resposta não chega antes).
- [ ] Métricas `rm_ingest_items_total{result}`, `rm_ingest_rejected_total{reason}`, `rm_ingest_batches_total{code}` aparecem em `/metrics` do admin e são incrementadas corretamente (teste com `prometheus/testutil`).
- [ ] `/readyz` retorna 503 quando o Kafka está inacessível e 200 quando acessível.
- [ ] `SIGTERM` com lote em voo: o lote termina (ou responde 503) antes do processo sair; sai em ≤ 20 s.

## Como testar

```bash
go test ./internal/ingest/...                       # unidade
go test -tags integration ./internal/ingest/...     # integração (Docker)
make lint

# manual, com Redpanda local em localhost:9092 e tópico criado:
KAFKA_BROKERS=localhost:9092 OTEL_EXPORTER_OTLP_ENDPOINT= go run ./cmd/ingest
curl -s localhost:8080/v1/locations -H 'content-type: application/json' -d '{"items":[
 {"entity_id":"driver:42","kind":"driver","seq":1,"lat":-22.97,"lng":-43.18,"speed_kmh":30,"heading":90,"sim_ts_ms":1765400000000,"sent_at_ms":1765400000000},
 {"entity_id":"driver:43","kind":"passenger","seq":1,"lat":-22.97,"lng":-43.18,"speed_kmh":0,"heading":0,"sim_ts_ms":1,"sent_at_ms":1}]}'
# → {"accepted":1,"rejected":[{"index":1,"reason":"kind_mismatch"}]}
curl -s localhost:9090/metrics | grep rm_ingest_
```

## Armadilhas

- **Responder antes do ack.** Usar `Produce` assíncrono com callback e responder antes quebra a garantia de ordem por entidade (o simulador mandaria o próximo lote com o anterior ainda em voo). Use `ProduceSync` e responda depois.
- **`rejected: null`.** Inicialize com slice vazio; o simulador e o k6 (Q02) esperam array.
- **Índices.** `index` é a posição no lote **original**, não na lista de aceitos.
- **Paralelizar o produce do lote** (goroutines por item) embaralha a ordem por chave. Um `ProduceSync` por lote.
- **Usar o `r.Context()` sem timeout** deixa a requisição presa se o broker sumir; use `produceTimeout`.
- **Auto-criação de tópico.** No cluster ela é desligada; nos testes crie `locations` com `kadm` antes de produzir, senão o produce falha ou cria com 1 partição e o teste de ordem por partição perde sentido.
- **Validação de float.** `encoding/json` não decodifica `NaN`, mas use `math.IsNaN/IsInf` mesmo assim (itens construídos em teste).
- **Limite de corpo.** `MaxBytesReader` só dispara durante a leitura; trate `*http.MaxBytesError` com `errors.As` antes do caso genérico `invalid_body`.
- **Métrica `accepted` antes do ack.** Incremente `rm_ingest_items_total{result="accepted"}` só depois do produce bem-sucedido; em 503 os itens válidos não contam como aceitos.

## Notas do implementador

