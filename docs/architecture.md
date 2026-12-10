# Arquitetura

Versão em texto do [diagrama interativo](arquitetura.html). Os formatos exatos (payloads, chaves, tabelas) estão em [contracts/](contracts/); este documento explica o desenho e os porquês.

## Visão geral

```
                         ┌──────────────────────── Cluster Kubernetes (kind) ────────────────────────┐
 Simulador GPS ──GPS──► Location Ingest ──► [locations] ──► Location Processor ──► Valkey (GEO, trips)
 (StatefulSet)  ◄─rota─ OSRM (Rio)              │                   │ arrived/complete (Update)
      ▲                                         │                   ▼
      │ lê ride-events                          │              Temporal ◄──poll── Ride Worker ──► Postgres
      │                                         │                   ▲               │ lock           │ outbox
 Painel ──pedido/aceite──► Ride API ──start/Updates──┘               │           Valkey          Outbox Relay
 (navegador) ◄──WS── Realtime Gateway ◄── [locations] + [ride-events] ◄──────────────────────────────┘
```

Regra que organiza tudo:

- **Comandos** (pedir corrida, aceitar, chegar, iniciar, finalizar, cancelar) vão **direto ao Temporal** pela Ride API ou pelo Location Processor. Precisam de resposta síncrona e de validação contra o estado atual da corrida.
- **Fatos** (posição recebida, oferta feita, motorista atribuído…) vão pelo **Kafka**. Têm volume alto ou vários consumidores.
- **Postgres decide**, **Valkey acelera**, **Temporal lembra**.

## Componentes

| Serviço | Tipo k8s | Responsabilidade | Escala |
|---|---|---|---|
| `simulator` | StatefulSet | Move carros e passageiros pelas ruas do Rio, envia posições ao Ingest, segue `ride-events` para saber para onde dirigir | réplicas (sharding `driver_id % N`) |
| `osrm` | Deployment + Job | Rotas e "nearest" sobre o grafo OSM do Rio | fixa |
| `ingest` | Deployment | Recebe lotes de posições, valida, produz em `locations` | HPA (CPU) |
| `processor` | Deployment | Consome `locations`: GEO de motoristas/passageiros, `last_seen`, distância e geofence das corridas; envia Updates `arrived`/`complete` | KEDA (lag), máx. 12 |
| `rideapi` | Deployment | API HTTP do painel: inicia workflows, envia Updates, snapshots de leitura, tokens de dev | HPA (CPU) |
| `worker` | Deployment | Worker Temporal: `RideWorkflow` e activities (Valkey, Postgres, outbox) | KEDA (backlog da task queue) |
| `relay` | Deployment (2 réplicas) | Lê a outbox e publica em `ride-events`; um só líder via advisory lock do Postgres | fixa |
| `gateway` | StatefulSet (2 réplicas) | WebSocket para o painel; cada pod consome `locations` e `ride-events` com consumer group próprio | fixa |
| `panel` | Deployment | TanStack Start: mapa, ofertas, corridas, controles do simulador | fixa |
| Infra | Helm | Redpanda, Valkey, Postgres, Temporal, KEDA, kube-prometheus-stack, Tempo, OTel Collector | — |

## Fluxos

### 1. Posição GPS

1. A cada tick (2 s reais), cada pod do simulador envia **um lote** com a posição de todos os seus carros e passageiros para `POST /v1/locations` e espera a resposta antes do próximo lote. Cada item leva `seq` (crescente por entidade), `sim_ts_ms`, `speed_kmh` e, se o carro estiver em corrida, `ride_id` e `phase`.
2. O Ingest valida e produz cada item em `locations` com chave `entity_id` (`driver:42`, `passenger:7`), e só responde depois do ack do Kafka. Como os lotes são sequenciais por pod e cada entidade pertence a um só pod, a ordem por entidade é preservada.
3. O Location Processor (consumer group `processor`):
   - `GEOADD drivers:all` ou `passengers:all` e `ZADD drivers:last_seen`;
   - se o item é de motorista e tem `ride_id`, roda o script Lua `apply_trip_position` (descarta `seq` antigo, soma distância na fase `trip`, conta leituras na geofence) e, ao confirmar a geofence, envia o Update `arrived` ou `complete` ao workflow (modo `auto`).
4. Cada pod do Gateway consome `locations` com consumer group próprio, mantém a última posição por entidade e envia ao painel, no máximo 1 vez por segundo, só o que está no viewport.

### 2. Pedido de corrida e matching

1. No painel você escolhe um passageiro e um destino; o painel chama `POST /v1/rides` com `Idempotency-Key`.
2. A Ride API deriva `ride_id = UUIDv5(namespace, Idempotency-Key)` e inicia `RideWorkflow` com `WorkflowID = ride-{ride_id}` e `WorkflowIDReusePolicy = REJECT_DUPLICATE`. `AlreadyStarted` é sucesso (retry). Responde `201 {ride_id}`.
3. O workflow roda `CreateRide` (upsert da corrida + `RideCreated` na outbox) e entra no loop de rodadas:
   - `FindCandidates`: `GEOSEARCH drivers:all` no raio da rodada, filtra por `status = AVAILABLE` no Postgres e `last_seen` recente, exclui já tentados;
   - `ReserveDriver` para o primeiro candidato: lock no Valkey (otimização) + `UPDATE … fence = fence + 1 … RETURNING fence` no Postgres (decisão) + oferta + `DriverOffered` na outbox, numa transação;
   - espera até 10 s por um Update `answer-offer`; sem resposta, `ExpireOffer`; recusa, `RejectOffer`; tenta o próximo.
4. Rodada sem candidatos espera 3 s / `TIME_WARP`. Após `max_rounds` rodadas sem sucesso: `MarkNoDriver`.

### 3. Aceite (você no papel do motorista)

1. O painel mostra a oferta (vinda de `DriverOffered` pelo Gateway) com contagem até `expires_at`.
2. Aceitar chama `POST /v1/offers/{offer_id}/accept` com token de dev daquele motorista. A Ride API confere `token.driver_id == offer.driver_id` e envia o Update `answer-offer` com `UpdateID = offer_id`.
3. O validator (sem I/O) exige que a oferta seja a atual e o estado `OFFERING`. O handler muda o estado para `CONFIRMING` **antes** de chamar qualquer activity; o timer da oferta só expira se o estado ainda for `OFFERING`.
4. `ConfirmRide` grava corrida `ASSIGNED` e motorista `ON_TRIP` com `WHERE fence = $t AND offer_ride = $r`, mais `DriverAssigned` na outbox. O Update responde `ASSIGNED`.

### 4. Ciclo da corrida

1. O simulador recebe `DriverAssigned` e leva o carro ao embarque (`phase = pickup`).
2. Geofence (50 m, `speed_kmh < 5` em 2 leituras) → Update `arrived` com a posição; o validator confere a distância (sem I/O).
3. Você clica em Iniciar → Update `start` → `TripStarted`; o simulador leva carro e passageiro ao destino (`phase = trip`) e o Processor soma a distância com `sim_ts_ms`.
4. Geofence no destino → Update `complete {dist_m, dur_s}` → `ReleaseDriver`, `CompleteRide` (tarifa + `TripCompleted`) e, depois da resposta, `ChargePayment` (mock).
5. Modo `manual` (por corrida): o Processor não envia Updates; você clica em Cheguei/Finalizar e a Ride API anexa a última posição (`GEOPOS`) e a distância acumulada (`trip:{ride}`).

### 5. Tempo real

O Relay publica cada evento da outbox em `ride-events` (chave `ride_id`, header `event_id`). Cada pod do Gateway consome com group próprio e repassa ao painel. Ao (re)conectar, o painel abre o WebSocket **antes** de buscar o snapshot (`GET /v1/rides?status=active`) e descarta eventos com `version` menor ou igual à do snapshot.

## Anti double-match

| Camada | Mecanismo | Garante |
|---|---|---|
| Idempotência | `WorkflowID = ride-{ride_id}`, `REJECT_DUPLICATE`, `UpdateID` determinístico | retries não criam corridas nem aceites duplicados |
| Lock no Valkey | `SET lock:driver:{id} {ride_id} NX PX 30000`, release por Lua com dono | evita disputa inútil; **não** é a garantia |
| Fence no Postgres | `UPDATE drivers SET status='OFFERED', fence=fence+1, offer_ride=$r WHERE id=$d AND status='AVAILABLE' RETURNING fence` | só um vence; o token nasce no banco que decide |
| Escritas condicionadas | confirmar, soltar, expirar: `WHERE fence=$t AND offer_ride=$r` | escrita atrasada de outra posse afeta 0 linhas |

## Casos de borda obrigatórios

- Cancelar com aceite em voo: os dois Updates passam pelo mesmo workflow; o primeiro a mudar o estado vence.
- Cancelar em `ASSIGNED`/`ARRIVED`: compensação `ReleaseDriver` + `RideCancelled`.
- Carro sem posição há mais de 30 s: ignorado por `FindCandidates`.
- `ChargePayment` falha: o motorista já foi solto; pagamento em retry, idempotente por `ride_id`.
- Relay cai depois de publicar e antes de marcar: republica; consumidores deduplicam por `event_id`.
- Dois Relays: impossível, só o dono de `pg_try_advisory_lock` numa sessão dedicada publica.
- Valkey reinicia: perde locks, GEO e trips; o fence continua no Postgres; o GEO se refaz em 2 s; trips são recriados na próxima posição (distância parcial perdida é aceitável e registrada em métrica).

## Tempo simulado

`TIME_WARP` (padrão 1) acelera o simulador: cada tick de 2 s reais avança `2 s × TIME_WARP` no relógio simulado. Velocidade e duração da corrida usam `sim_ts_ms`. Timers do Temporal são reais: os timeouts do workflow são divididos por `TIME_WARP` (configurado no input do workflow).
