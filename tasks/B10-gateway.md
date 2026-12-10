---
id: B10
title: Realtime Gateway (WebSocket)
track: backend
status: todo
assignee: ""
depends_on: [F02]
contracts: [http-api.md, events.md, kafka.md, config.md]
---

## Contexto

O painel (W01/W02) mostra carros andando e o ciclo das corridas ao vivo por um WebSocket em `GET /ws`. O Gateway é esse servidor: cada pod consome **todo** o tópico `locations` e **todo** o `ride-events` com um consumer group próprio (`gateway-<POD_NAME>`, ADR-07), guarda em memória a última posição de cada entidade e, a cada `GATEWAY_PUSH_MS`, manda a cada cliente só as entidades do seu viewport que mudaram. Eventos de corrida vão para todos os clientes, sem filtro, deduplicados por `event_id`.

O Gateway roda como **StatefulSet** com 2 réplicas fixas (`gateway-0`, `gateway-1`), para que o group `gateway-<POD_NAME>` seja o mesmo depois de um restart e não se acumulem groups órfãos (`config.md`, `kafka.md`, `CHANGES.md` C20); um operador. Perder posições é aceitável (a próxima chega em 2 s); perder eventos de corrida não é desejável, mas o painel se recupera pelo snapshot ao reconectar (`http-api.md`, ordem de reconexão).

## Objetivo

Binário `gateway` com `GET /ws` implementando o protocolo de `http-api.md` (`hello`, `viewport`, `positions`, `ride_event`, `ping`/`pong`), consumo Kafka por pod começando em `latest`, filtro de viewport, envio periódico incremental com `removed` para entidades paradas (C21), checagem de origem por `GATEWAY_ALLOWED_ORIGINS` (C20), broadcast deduplicado de eventos e tratamento de cliente lento.

## Escopo

**Dentro**

- `cmd/gateway/main.go`.
- `internal/gateway`: consumidor, estado de posições, dedup de eventos, hub de clientes, protocolo, cliente lento, métricas.
- DLQ de `ride-events` para mensagens que não decodificam (`kafka.md`).
- Testes de unidade e integração (Redpanda + cliente WebSocket real).

**Fora**

- Painel (W01).
- Autenticação (sem auth em dev).
- Pub/sub entre pods (ADR-07: cada pod lê tudo).
- Deploy: StatefulSet, `POD_NAME` via Downward API e env no chart (I06).

## Arquivos

Pode criar/alterar:

- `cmd/gateway/main.go`
- `internal/gateway/**`
- Acréscimos mínimos em `go.mod`/`go.sum`.

Layout sugerido:

```
internal/gateway/
  protocol.go       // tipos das mensagens (cliente->servidor e servidor->cliente)
  positions.go      // Store: última posição por entidade, conjunto "sujo", expiração
  viewport.go       // BBox, Contains, parse/validação
  dedup.go          // embrulho fino de kafkax.Deduper (F02): LRU de event_id + última version por ride_id
  consumer.go       // cliente franz-go: locations + ride-events, DLQ
  hub.go            // registro de clientes, broadcast de ride_event, ticker de positions
  client.go         // conexão: read loop, write loop, filas, cliente lento
  server.go         // handler /ws (Accept, origin)
  metrics.go
  *_test.go
  gateway_integration_test.go   // //go:build integration
```

## Especificação

### Configuração

Comuns: `SERVICE_NAME` (`gateway`), `HTTP_ADDR` (`:8080`), `ADMIN_ADDR`, `LOG_LEVEL`, `KAFKA_BROKERS`, `DEV_MODE`, `OTEL_EXPORTER_OTLP_ENDPOINT`, `POD_NAME` (comum a todos os pods, Downward API; `config.Common.PodName`, com fallback `os.Hostname()` da F01).
Específicas (`config.md`):

| Variável | Default | Uso |
|---|---|---|
| `GATEWAY_PUSH_MS` | `1000` | intervalo de envio de posições |
| `GATEWAY_ALLOWED_ORIGINS` | `*` com `DEV_MODE=true`, senão vazio | origens aceitas no WebSocket, separadas por vírgula (C20) |
| `GATEWAY_STALE_S` | `30` | entidade sem posição há mais que isso vira `removed` (C21) |

Constantes internas:

| Constante | Valor | Uso |
|---|---|---|
| group | `"gateway-" + POD_NAME` | consumer group por pod |
| `dedupSize` | `10000` | LRU de `event_id` (`kafka.md`; `kafkax.NewDeduper(10000)`) |
| `rideVersionSize` | `10000` | LRU de última `version` por `ride_id` |
| `rideQueueCap` | `256` | fila de `ride_event` por cliente |
| `writeTimeout` | `5s` | escrita de uma mensagem no socket |
| `readLimit` | `8 KiB` | tamanho máximo de mensagem do cliente |
| `keepalive` | `30s` | ping de protocolo WebSocket (`conn.Ping`) |

### Consumo Kafka (`consumer.go`)

```go
kgo.SeedBrokers(...),
kgo.ConsumerGroup("gateway-" + podName),
kgo.ConsumeTopics("locations", "ride-events"),
kgo.ConsumeResetOffset(kgo.NewOffset().AtEnd()),   // latest
// autocommit (padrão do franz-go): perder posições é aceitável (kafka.md)
```

Loop:

```text
for:
  fetches = cl.PollFetches(ctx)
  if closed: return
  fetches.EachRecord(rec):
    switch rec.Topic:
      "locations":
         it, err = json.Unmarshal(LocationItem)
         if err: rm_gateway_bad_messages_total{topic="locations"}++; continue   # só loga, sem DLQ
         store.Upsert(it, now)
      "ride-events":
         env, err = json.Unmarshal(Envelope)   # guarde também os bytes brutos do envelope
         if err: dlq(rec, err); continue
         if dedup.Seen(env.EventID) : rm_gateway_ride_events_total{result="duplicate"}++; continue
         if env.Version <= versions.Last(env.RideID): rm_gateway_ride_events_total{result="stale"}++; continue
         dedup.Add(env.EventID); versions.Set(env.RideID, env.Version)
         hub.BroadcastRideEvent(rawEnvelope)
         rm_gateway_ride_events_total{result="forwarded"}++
```

- Dedup por `event_id` + `version ≤ última vista` são exigidos para todo consumidor de `ride-events` (`kafka.md`); use o `kafkax.Deduper` da F02 (separando `duplicate` de `stale` na métrica, se o `Deduper` expuser o motivo; senão conte ambos como `duplicate`). Use o header `event_id` se o corpo não decodificar o campo, mas prefira o do envelope.
- DLQ: produza em `ride-events.dlq` com a mesma chave e valor, headers originais + `error` (mensagem do erro). Produce assíncrono com log em falha (não bloqueie o consumo). Cada pod manda a sua cópia; isso é aceitável.
- Uma goroutine única de consumo; `Store` e `dedup` são acessados por ela e pelo ticker, então protegidos por mutex.

### Estado de posições (`positions.go`)

```go
type Position struct {
    ID       string   // entity_id, ex.: "driver:42"
    Lat, Lng float64
    Heading  float64
    SpeedKmh float64
    RideID   string   // omitido no JSON se vazio
    Phase    string   // omitido no JSON se vazio
    seq      int64
    seenAt   time.Time
    version  uint64   // contador global de mudança (tick em que mudou)
}

type Store struct {
    mu       sync.RWMutex
    byID     map[string]*Position
    dirty    map[string]struct{}   // mudaram desde o último tick
}
func (s *Store) Upsert(it events.LocationItem, now time.Time)    // ignora se it.Seq <= seq atual (reentrega)
func (s *Store) TakeDirty() map[string]Position                 // copia e zera o conjunto sujo
func (s *Store) InBBox(b BBox) []Position                        // para envio completo
func (s *Store) Expire(now time.Time) []Position                 // remove seenAt < now-GATEWAY_STALE_S e devolve as removidas (última posição)
```

### Viewport (`viewport.go`)

`bbox: [minLng, minLat, maxLng, maxLat]` (ordem do contrato). Válido se tem 4 números finitos, `minLng < maxLng`, `minLat < maxLat`, longitudes em [-180,180] e latitudes em [-90,90]. Inválido → ignorar a mensagem, `rm_gateway_client_messages_total{t="viewport",result="invalid"}++`, log `debug`. `Contains(lat,lng)` com bordas inclusivas. Não trate antimeridiano.

### Protocolo (`protocol.go`)

Cliente → servidor (campo `t`):

| `t` | Campos | Efeito |
|---|---|---|
| `viewport` | `bbox` | substitui o viewport do cliente e marca `needFull = true` |
| `ping` | — | enfileira `{"t":"pong"}` |
| outro | — | ignorado (`result="unknown"`) |

Servidor → cliente:

```json
{"t":"hello","pod":"gateway-0","server_time_ms":1765400000000}
{"t":"positions","ts_ms":1765400001000,"full":false,
 "items":[{"id":"driver:42","lat":-22.97,"lng":-43.18,"heading":174,"speed_kmh":38.5,"ride_id":"0b7c…","phase":"trip"}],
 "removed":["passenger:7"]}
{"t":"ride_event","event":{ ...Envelope exatamente como veio do Kafka... }}
{"t":"pong"}
```

- `items[].id` e `removed[]` são o `entity_id` completo (`driver:42` / `passenger:7`) (C21).
- `removed` lista as entidades sem posição há mais de `GATEWAY_STALE_S` (30 s); sempre presente, `[]` quando vazio. Use o tipo `api.PositionsMessage` da F02.
- `ride_id`/`phase` com `omitempty`; nenhum campo sai `null` (C12).
- `ride_event.event` é o envelope bruto (`json.RawMessage`); serialize a mensagem uma vez e reutilize os bytes para todos os clientes.

### Cliente e hub (`client.go`, `hub.go`)

```go
type Client struct {
    conn      *websocket.Conn
    mu        sync.Mutex
    viewport  *BBox          // nil até o primeiro viewport: não recebe positions
    needFull  bool
    rideQ     chan []byte    // cap rideQueueCap: ride_event, hello, pong
    posSlot   chan []byte    // cap 1: no máximo UMA mensagem positions pendente
    closeOnce sync.Once
}
```

Conexão (`server.go`):

```text
ServeWS(w, r):
  opts = websocket.AcceptOptions{}
  origins = GATEWAY_ALLOWED_ORIGINS (default "*" se DEV_MODE, senão "")   # C20
  if origins == "*": opts.InsecureSkipVerify = true # qualquer origem
  elif origins != "": opts.OriginPatterns = split(origins, ",")   # hosts aceitos, ex.: localhost:3000
  # vazio: checagem padrão do coder/websocket (Origin == Host)
  conn, err = websocket.Accept(w, r, &opts); if err: return
  conn.SetReadLimit(readLimit)
  c = newClient(conn); hub.Register(c); gauge rm_gateway_connections++
  c.rideQ <- hello{pod, server_time_ms: now}
  go c.writeLoop(ctx); go c.keepalive(ctx)          # conn.Ping a cada 30 s; falhou -> close
  c.readLoop(ctx)                                   # bloqueia até erro/fechamento
  hub.Unregister(c); gauge--; conn.CloseNow()
```

Write loop: prioriza eventos de corrida.

```text
writeLoop:
  for:
    select ctx.Done(): return
    msg = <-rideQ:            write(msg, writeTimeout)
    default:
       select msg = <-rideQ: write   |   msg = <-posSlot: write   |   ctx.Done()
    erro de escrita -> conn.CloseNow(), return
    timeout de escrita -> slow_client_closes{reason="write_timeout"}++; close(StatusPolicyViolation), return
```

Ticker de posições (no hub, a cada `GATEWAY_PUSH_MS`):

```text
tick(now):
  gone = store.Expire(now)                                              # sem posição há > GATEWAY_STALE_S
  dirty = store.TakeDirty()
  for c in clients:
     if c.viewport == nil: continue
     if c.needFull: items = store.InBBox(*c.viewport); removed = []; full = true   # mesmo vazio: envia full com items=[]
     else: items = [p in dirty if c.viewport.Contains(p)]
           removed = [p.ID for p in gone if c.viewport.Contains(p)]     # última posição conhecida no viewport
           full = false
           if len(items) == 0 and len(removed) == 0: continue
     msg = marshal(positions{ts_ms: now, full, items, removed})
     select c.posSlot <- msg:  c.needFull = false (se era full)
     default:                                         # cliente ainda não drenou a anterior
         rm_gateway_dropped_total{kind="positions"}++
         c.needFull = true                            # próxima vez manda tudo do viewport para recuperar
                                                      # (o full substitui o estado do painel, então removed perdidos não importam)
```

Broadcast de evento de corrida:

```text
BroadcastRideEvent(raw):
  msg = marshal({t:"ride_event", event: raw})  # uma vez
  for c in clients:
     select c.rideQ <- msg: ok
     default:                                   # fila cheia de eventos: cliente lento demais
        rm_gateway_slow_client_closes_total++
        c.close(websocket.StatusTryAgainLater, "slow client")   # 1013; o painel reconecta e refaz o snapshot
```

Regras do cliente lento:

1. Posições são descartáveis: nunca há mais de uma `positions` pendente por cliente; se a anterior não saiu, descarta-se a nova e o próximo envio é `full`.
2. Eventos de corrida nunca são descartados silenciosamente: se a fila de `ride_event` (cap 256) encher, a conexão é fechada com 1013. O painel reabre o socket e aplica o snapshot (`http-api.md`).
3. `write` com timeout de 5 s; estourou → fecha a conexão.
4. `pong` e `hello` usam `rideQ` (ordem preservada com os eventos).

### `main.go`

```text
cfg := config.Load()       # comuns (DEV_MODE, POD_NAME) + GATEWAY_PUSH_MS, GATEWAY_ALLOWED_ORIGINS, GATEWAY_STALE_S
log, otel
cl := kafkax client (consumer group "gateway-"+pod, + producer para DLQ)
hub := gateway.NewHub(store, pushEvery, metrics, log); go hub.Run(ctx)   # ticker
go consumer.Run(ctx)
mux.Handle("GET /ws", gateway.NewServer(hub, devMode, pod, ...))
admin readyz: cliente Kafka com partições atribuídas / Ping ok
<-SIGTERM:
  readyz -> 503
  parar de aceitar (srv.Shutdown não fecha WebSockets hijacked!)
  hub.CloseAll(websocket.StatusGoingAway, "shutdown")    # 1001
  parar consumidor; cl.Close()   # autocommit final
  admin.Shutdown; otel shutdown   # total ≤ 20 s
```

## Métricas e logs

Label `service="gateway"`.

| Métrica | Tipo | Labels | Significado |
|---|---|---|---|
| `rm_gateway_connections` | gauge | — | WebSockets abertos |
| `rm_gateway_connections_total` | counter | — | conexões aceitas |
| `rm_gateway_messages_sent_total` | counter | `t` = `hello` \| `positions` \| `ride_event` \| `pong` | mensagens escritas |
| `rm_gateway_client_messages_total` | counter | `t`, `result` = `ok` \| `invalid` \| `unknown` | mensagens recebidas |
| `rm_gateway_dropped_total` | counter | `kind` = `positions` | envios descartados por cliente lento |
| `rm_gateway_slow_client_closes_total` | counter | `reason` = `ride_queue_full` \| `write_timeout` | conexões fechadas por lentidão |
| `rm_gateway_ride_events_total` | counter | `result` = `forwarded` \| `duplicate` \| `stale` \| `dlq` | eventos de `ride-events` |
| `rm_gateway_location_records_total` | counter | — | posições consumidas |
| `rm_gateway_bad_messages_total` | counter | `topic` | mensagens que não decodificam |
| `rm_gateway_entities` | gauge | — | entidades no `Store` |
| `rm_gateway_push_duration_seconds` | histogram | — | duração de um tick de envio |
| `rm_gateway_push_items` | histogram | — | itens por mensagem `positions` |

Logs: `info` em conexão/desconexão (`remote_addr`, motivo, duração); `warn` em fechamento por lentidão e envio para DLQ; `debug` para viewport inválido. Nada por posição.

## Critérios de aceite

- [ ] `go build ./cmd/gateway` e lint passam; `go test ./internal/gateway/...` passa sem Docker.
- [ ] Unidade `Store`: `Upsert` com `seq` menor ou igual não altera a posição nem marca sujo; `TakeDirty` zera o conjunto; `Expire` remove e devolve entidades sem posição há > `GATEWAY_STALE_S` (30 s).
- [ ] Unidade ticker, `removed` (C21): entidade no viewport que para de mandar posição aparece em `removed` (com o `entity_id` completo) no primeiro tick depois de 30 s, uma única vez; entidade parada fora do viewport não aparece; `removed` é `[]` (nunca `null`) quando vazio e em envios `full`.
- [ ] Unidade `viewport`: parse e validação (inválidos ignorados), `Contains` com bordas.
- [ ] Unidade dedup: mesmo `event_id` 2× → 1 broadcast; `version` menor ou igual à última da corrida → descartado; LRU limita a 10 000.
- [ ] Unidade ticker (com clock/tick manual, sem Kafka): cliente sem viewport não recebe `positions`; após `viewport`, o próximo envio tem `full=true` e todas as entidades dentro da bbox (e só elas); envios seguintes trazem só as que mudaram dentro da bbox; tick sem mudanças não envia nada.
- [ ] Unidade cliente lento (conexão falsa que bloqueia a escrita): `positions` acumuladas → descartadas com `rm_gateway_dropped_total{kind="positions"}` e o próximo envio após desbloquear é `full=true`; fila de `ride_event` cheia → conexão fechada com status 1013 e `rm_gateway_slow_client_closes_total` incrementado; eventos nunca são descartados sem fechar.
- [ ] Integração (`//go:build integration`, Redpanda; o teste cria `locations`, `ride-events` e `ride-events.dlq`; servidor via `httptest` + cliente `github.com/coder/websocket`): ao conectar chega `hello` com `pod` e `server_time_ms`; `ping` → `pong`.
- [ ] Integração: com o gateway já consumindo (latest), produzir posições dentro e fora do viewport → o cliente recebe só as de dentro, com `id` = `entity_id`, em ≤ 2 × `GATEWAY_PUSH_MS` (use `GATEWAY_PUSH_MS=200` no teste).
- [ ] Integração: um `ride-events` produzido chega como `ride_event` a **dois** clientes conectados, com o envelope idêntico ao produzido; o mesmo registro produzido duas vezes (mesmo `event_id`) chega uma vez.
- [ ] Integração: mensagem inválida em `ride-events` vai para `ride-events.dlq` com header `error`; o consumo continua.
- [ ] Integração (C20): com `DEV_MODE=false` e `GATEWAY_ALLOWED_ORIGINS` vazio, handshake com `Origin: http://evil.example` é recusado (403); com `GATEWAY_ALLOWED_ORIGINS=localhost:3000`, `Origin: http://localhost:3000` é aceito e `http://evil.example` recusado; com `DEV_MODE=true` sem a variável (default `*`), qualquer origem é aceita.
- [ ] O consumer group usado é `gateway-<POD_NAME>` (verificar com `kadm.ListGroups` no teste) e começa em `latest` (mensagens anteriores ao start não chegam ao cliente); reiniciar com o mesmo `POD_NAME` reaproveita o group (nenhum group novo aparece).
- [ ] SIGTERM fecha os WebSockets com 1001 e o processo sai em ≤ 20 s.
- [ ] Métricas da tabela expostas em `/metrics`.

## Como testar

```bash
go test ./internal/gateway/...
go test -tags integration ./internal/gateway/...
make lint

# manual:
KAFKA_BROKERS=localhost:9092 DEV_MODE=true DEV_JWT_SECRET=dev POD_NAME=gateway-0 OTEL_EXPORTER_OTLP_ENDPOINT= go run ./cmd/gateway
websocat ws://localhost:8080/ws
> {"t":"viewport","bbox":[-43.80,-23.08,-43.09,-22.74]}
> {"t":"ping"}
curl -s localhost:9090/metrics | grep rm_gateway_
```

## Armadilhas

- **Ordem do bbox.** `[minLng, minLat, maxLng, maxLat]` — longitude primeiro, como no MapLibre. Trocar faz o filtro devolver vazio.
- **Uma goroutine escrevendo por conexão.** `coder/websocket` não permite escritas concorrentes seguras na mesma mensagem; tudo passa pelo `writeLoop`.
- **Bloquear o consumidor Kafka num cliente lento.** O broadcast nunca pode bloquear: use `select` com `default`.
- **Serializar por cliente o mesmo evento.** Faça `json.Marshal` uma vez por evento/tick-cliente; com centenas de entidades isso importa.
- **`srv.Shutdown` não fecha conexões hijacked.** Feche os WebSockets explicitamente pelo hub.
- **`latest` + group por pod.** Em testes, espere o group ter partições atribuídas antes de produzir, senão as mensagens são puladas (é o comportamento correto, mas deixa o teste intermitente). Use um callback `OnPartitionsAssigned` ou poll de `kadm.DescribeGroups`.
- **Mapa de versões crescendo sem limite.** Use LRU também para `ride_id → version`.
- **`POD_NAME` aleatório.** Com Deployment (nome de pod com hash) cada restart criaria um group novo; por isso StatefulSet (C20). Em teste local, fixe `POD_NAME`.
- **`removed` vs. expiração no painel.** O painel apaga marcadores pelo `removed`; não dependa de o cliente expirar por conta própria.
- **`needFull` com viewport vazio.** Envie `full=true, items=[]` para o painel limpar marcadores fora da área.
- **Leitura de `ping` de protocolo vs. JSON `ping`.** O `conn.Ping` (keepalive) é frame de controle; o `{"t":"ping"}` do contrato é mensagem de dados e responde `{"t":"pong"}`. São coisas diferentes; implemente as duas.
- **`CloseRead`.** Não use `conn.CloseRead` (o cliente manda `viewport`/`ping`); o read loop próprio é que processa frames de controle e mantém o `Ping` funcionando.

## Notas do implementador

