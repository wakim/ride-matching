---
id: B12
title: "Simulador: seguir corridas e recuperação no restart"
track: backend
status: todo
assignee: ""
depends_on: [B11]
contracts: [events.md, kafka.md, http-api.md, valkey.md, config.md]
---

## Contexto

O motor do simulador (B11) só faz os carros passearem. Para o ciclo completo (M4) o carro precisa **ir ao embarque** quando recebe `DriverAssigned`, **levar o passageiro ao destino** depois de `TripStarted` e **voltar a circular** quando a corrida termina, carimbando cada posição com `ride_id` e `phase` (ADR-05). É isso que permite ao Location Processor (B03) detectar as geofences e enviar `arrived`/`complete` sozinho no modo `auto`.

O simulador lê `ride-events` **sem consumer group**, em todas as 12 partições, a partir do fim do tópico (`kafka.md`). Por isso, ao reiniciar, ele não tem histórico: reconstrói posições com `GEOPOS` e corridas ativas com `GET /v1/rides?status=active` (ADR-09).

A B11 definiu a interface `RideTracker` e o `WorldControl` em `internal/simulator/tracker.go`. Esta tarefa implementa o tracker real.

## Objetivo

Um `RideTracker` que consome `ride-events`, deduplica, aplica a regra de `version`, conduz os carros e passageiros do próprio shard pelas fases `pickup` e `trip`, e que, no boot, recupera posições e corridas ativas antes do primeiro tick.

## Escopo

**Dentro**

- Consumidor franz-go de `ride-events` (todas as partições, sem group, do fim), deduplicação por `event_id` (LRU 10 000), regra de `version` por `ride_id`, DLQ para mensagens que não decodificam.
- Máquina de estados por corrida do lado do simulador (fases `pickup`/`trip`, liberação).
- Passageiro seguindo o carro na fase `trip` (incluindo carro de outro pod) e parado no destino depois.
- Recuperação no restart: `GEOPOS drivers:all` / `passengers:all` para entidades do pod; token `ops` de dev; `GET /v1/rides?status=active`; reconstrução de corridas e fases.
- Troca do `NoopTracker` pelo tracker real em `cmd/simulator/main.go`: **só a linha marcada** `// B12:tracker` deixada pela B11 (exceção de `TODO.md`, CHANGES.md C26).
- Métricas e testes.

**Fora**

- Movimento, rotas, lote, sharding, `SimConfig` (B11). Se faltar algo no `WorldControl`, adicionar em `tracker.go` de forma retrocompatível e citar no PR.
- Responder ofertas (o painel faz isso, W02). O simulador **não** age em nome do motorista.
- Helm/Tilt (I06).

## Arquivos

- `internal/simulator/rides.go` — `RideFollower` (implementa `RideTracker`)
- `internal/simulator/rides_consumer.go` — consumidor Kafka, dedupe, DLQ
- `internal/simulator/rides_recovery.go` — `GEOPOS`, token de dev, snapshot
- `internal/simulator/rides_follow.go` — posições de carros de outros pods para passageiros em `trip`
- `internal/simulator/rides_metrics.go`
- `internal/simulator/rides*_test.go`
- **Exceção de `TODO.md` (C26):** `cmd/simulator/main.go` — **uma única linha**, a marcada com `// B12:tracker`. Toda a construção de dependências (cliente Kafka, HTTP) fica dentro do construtor em `rides.go`. Descrever no PR.
- Acréscimos mínimos em `go.mod`/`go.sum` (ex.: `github.com/hashicorp/golang-lru/v2`, se usado).

## Especificação

### 1. Dependências do `RideFollower`

```go
type RideFollowerDeps struct {
    Kafka     *kgo.Client          // via internal/platform/kafkax
    Valkey    valkey.Client        // via internal/platform/valkeyx
    RideAPI   string               // RIDEAPI_URL
    HTTP      *http.Client         // timeout 5 s, otelhttp
    Clock     simulator.Clock
    Logger    *slog.Logger
}
func NewRideFollower(deps RideFollowerDeps) *RideFollower

// Usado na linha marcada de main.go: monta Kafka (kafkax, producer para a DLQ + consumer sem group)
// e HTTP a partir de cfg. Nunca falha: erro de construção → log e um tracker que só registra
// (o simulador sobe mesmo assim); a conexão Kafka é tentada de novo no Start.
func NewRideFollowerFromConfig(ctx context.Context, cfg Config, vk valkey.Client, clock Clock, log *slog.Logger) RideTracker
```

`Owns*` vem do `WorldControl` (regra de `config.md`, CHANGES.md C22: `driver_id % SIM_REPLICAS == ordinal` e `passenger_id % SIM_REPLICAS == ordinal`, implementada pela B11). Não reimplementar a fórmula.

### 2. Estado interno

```go
type trackedRide struct {
    RideID      string
    Version     int        // última version aplicada
    DriverID    int        // 0 se desconhecido
    PassengerID int        // 0 até TripStarted (DriverAssigned não traz passenger_id)
    Pickup, Dest geo.LatLng
    Phase       string     // "pickup", "trip", "" (terminal)
    Terminal    bool
    TerminalAt  time.Time
    DriverLocal bool       // carro deste pod
    PassLocal   bool       // passageiro deste pod
}
```

- `rides map[string]*trackedRide` só é acessado na goroutine do motor (`Start`, `BeforeTick`, `AfterMove`).
- Corridas terminais ficam no mapa por 10 min (para ainda descartar eventos atrasados pela `version`) e depois são removidas em `BeforeTick`.
- Só corridas que envolvem carro **ou** passageiro do pod são guardadas. Eventos de corridas que não envolvem o pod são descartados depois do dedupe (`result="not_owned"`).

### 3. Consumidor de `ride-events`

1. No `Start`, antes de qualquer outra coisa:
   - descobrir as partições do tópico `ride-events` via metadata (`kadm`), esperando 12 (log `warn` se diferente, mas consumir todas as que existirem);
   - obter os **end offsets** atuais (`kadm.ListEndOffsets`);
   - criar o consumo com `kgo.ConsumePartitions(map["ride-events"]{p: kgo.NewOffset().At(end[p])})`. Sem `ConsumerGroup`, sem commit.
   Assim o ponto de início é fixado **antes** de buscar o snapshot, e nenhum evento entre "início do consumo" e "snapshot" se perde (mesma ideia da ordem de reconexão do painel em `http-api.md`).
2. Uma goroutine faz `PollFetches` em loop:
   - decodifica o `events.Envelope` (`internal/contracts/events`);
   - falha de decodificação → produz o registro original em `ride-events.dlq` (mesma chave, mais header `error` com a mensagem), incrementa `rm_sim_ride_events_total{type="unknown",result="bad_message"}` e segue;
   - **dedupe** por `event_id` (header `event_id` ou campo do envelope) em LRU de 10 000 ids → duplicata: `result="duplicate"`;
   - envia o envelope para uma fila (`chan events.Envelope`, capacidade 10 000; se encher, bloqueia — backpressure é aceitável, o tópico tem 7 dias de retenção).
3. Em `BeforeTick`, drenar a fila **sem bloquear** e aplicar cada envelope (§4). Eventos de partições diferentes podem chegar fora de ordem entre corridas, mas a chave `ride_id` garante ordem por corrida.

### 4. Aplicação de um evento (goroutine do motor)

Antes de qualquer efeito:

- se a corrida está em `rides` e `env.Version <= ride.Version` → ignorar (`result="stale"`);
- decodificar o payload do tipo (struct de `internal/contracts/events`).

| `type` | Condição | Efeito |
|---|---|---|
| `DriverAssigned {offer_id, driver_id, pickup, dest}` | `OwnsDriver(driver_id)` | criar/atualizar `trackedRide{Phase:"pickup"}`; `w.DriveTo(driver_id, ride_id, "pickup", pickup)`. Se o carro já tem `RideID` de **outra** corrida não terminal: log `warn`, `rm_sim_ride_conflicts_total++` e sobrescrever (o Postgres é a verdade; isso indica double-match e deve aparecer no dashboard). |
| `DriverArrived {driver_id, at}` | corrida rastreada | só registra `Version`. O carro já está `Parked` no embarque (ou termina de chegar). Nada muda de fase. |
| `TripStarted {driver_id, passenger_id, dest}` | `OwnsDriver(driver_id)` e/ou `OwnsPassenger(passenger_id)` | registra `PassengerID`, `Dest`, `Phase="trip"`. Se carro local: `w.DriveTo(driver_id, ride_id, "trip", dest)`. Se passageiro local: passa a seguir o carro (§5). |
| `TripCompleted {driver_id, …}` | corrida rastreada | carro local **e** `Driver.RideID == ride_id` → `w.ReleaseDriver(driver_id)`. Passageiro local → `w.ReleasePassenger(pid, posAtual)` (fica parado onde o carro parou, ≈ destino). `Terminal=true`. |
| `RideCancelled {driver_id?, reason}` (`driver_id` omitido quando não havia motorista, C12) | corrida rastreada | idem `TripCompleted` (o cancelamento só é aceito até `ARRIVED`, então normalmente o passageiro não está em `trip`; liberar mesmo assim). |
| `PassengerNoShow {driver_id}` | corrida rastreada | `ReleaseDriver` se carro local e `RideID` bate. `Terminal=true`. |
| demais (`RideCreated`, `DriverOffered`, `OfferExpired`, `OfferRejected`, `NoDriverFound`, `PaymentCaptured`, `RideModeChanged`) | — | só atualizam `Version` se a corrida for rastreada; `result="ignored_type"`. |

Regras:

- **Nunca** liberar um carro cuja `RideID` atual é diferente do `ride_id` do evento (evento atrasado de uma corrida anterior não pode tirar o carro de uma corrida nova).
- Atualizar `ride.Version = env.Version` depois de aplicar.
- `result="applied"` quando houve efeito; `not_owned` quando nem o carro nem o passageiro são do pod.

### 5. Passageiro seguindo o carro (fase `trip`)

- Em `AfterMove` (depois que os carros andaram neste tick), para cada corrida em `trip` com passageiro local:
  - carro também local → `w.FollowPassenger(pid, ride_id, w.Driver(driverID).Pos)`;
  - carro de **outro pod** → usar a última posição conhecida do carro, mantida por uma goroutine que a cada 1 s faz `GEOPOS drivers:all <ids…>` para todos os carros remotos seguidos (um único comando). Sem posição ainda → manter o passageiro onde está, mas já carimbado.
- Com isso o item do passageiro sai com `ride_id` e `phase="trip"` e a mesma coordenada do carro (atraso de até 1 s quando o carro é de outro pod).
- O contrato (`events.md`) só prevê `ride_id` no passageiro em `trip`. Na fase `pickup` o passageiro fica parado e **sem** carimbo.

### 6. Recuperação no restart (`Start`)

Executar nesta ordem; cada passo tem timeout e falha de forma **não fatal** (log `warn`, métrica, segue):

1. Fixar offsets e iniciar o consumidor (§3, passo 1). Timeout 30 s; sem Kafka, seguir sem acompanhar corridas e tentar de novo em background a cada 10 s.
2. Posições: para os ids de carros do pod (todos até `SIM_DRIVERS`, não só os ativos) `GEOPOS drivers:all id…` em blocos de 500; para passageiros `GEOPOS passengers:all id…`. Resultado não nulo → `w.PlaceDriver` / `w.PlacePassenger`. Ausente (ex.: Valkey reiniciou) → o motor sorteia depois.
3. Token `ops`: `POST {RIDEAPI_URL}/v1/dev/token` com `{"role":"ops"}` → `{"token"}`. Guardar só em memória. A Ride API precisa estar com `DEV_MODE=true`; se responder 404/403, pular os passos 4–5.
4. Snapshot: `GET {RIDEAPI_URL}/v1/rides?status=active` com `Authorization: Bearer <token>`. Retry com backoff (1, 2, 4, 8 s) até 30 s no total.
5. Para cada `RideView` do snapshot:
   - registrar `trackedRide{Version: view.version, DriverID, PassengerID, Pickup, Dest}` se o carro ou o passageiro forem do pod (`driver_id` ausente no JSON = sem motorista, C12);
   - `ASSIGNED` ou `ARRIVED` e carro local → `w.DriveTo(driver_id, id, "pickup", pickup)` (o carro, já perto do embarque pelo `GEOPOS`, termina de chegar e estaciona);
   - `IN_PROGRESS` → carro local: `w.DriveTo(driver_id, id, "trip", dest)`; passageiro local: seguir o carro (§5), mesmo que o carro seja de outro pod;
   - `REQUESTED`/`MATCHING` → só registrar (o simulador não age em ofertas; `REQUESTED` dura até a primeira oferta, C10).
6. Métricas: `rm_sim_recovered_rides{phase}` e `rm_sim_recovery_seconds`.

Depois do `Start`, o primeiro `BeforeTick` aplica os eventos guardados na fila; a regra `version <= ride.Version` descarta tudo que o snapshot já refletia.

O `seq` não depende disso: a B11 recomeça do `now_ms`. Como a posição recuperada vem do `GEOPOS`, a distância da viagem continua sem salto.

### 7. Wiring em `main.go`

A B11 deixa a linha:

```go
var tracker simulator.RideTracker = simulator.NoopTracker{} // B12:tracker
```

A B12 troca **apenas** essa linha por:

```go
var tracker simulator.RideTracker = simulator.NewRideFollowerFromConfig(ctx, cfg, vk, clock, log) // B12:tracker
```

O cliente Kafka do simulador precisa de producer (DLQ) e consumer; usar os helpers de `internal/platform/kafkax` dentro de `NewRideFollowerFromConfig`. Se faltar alguma variável em escopo na linha marcada, pedir à B11 (não editar outras linhas).

## Métricas e logs

Label `service="simulator"`.

| Métrica | Tipo | Labels | Significado |
|---|---|---|---|
| `rm_sim_ride_events_total` | counter | `type`, `result` (`applied`, `stale`, `duplicate`, `not_owned`, `ignored_type`, `bad_message`) | eventos de `ride-events` vistos |
| `rm_sim_rides_tracked` | gauge | `phase` (`pickup`, `trip`) | corridas ativas acompanhadas pelo pod |
| `rm_sim_ride_conflicts_total` | counter | — | `DriverAssigned` para carro que já estava em outra corrida ativa (deve ser 0) |
| `rm_sim_recovered_rides` | gauge | `phase` | corridas reconstruídas no último boot |
| `rm_sim_recovery_seconds` | gauge | — | duração da recuperação no boot |
| `rm_sim_follow_lookup_errors_total` | counter | — | falhas de `GEOPOS` para carros remotos |

Logs: cada transição aplicada em `debug` com `ride_id`, `driver_id`, `type`, `version`; liberação e atribuição em `info`; conflitos e falhas de recuperação em `warn`. Nunca logar o token.

## Critérios de aceite

- [ ] Consumo sem group de todas as partições de `ride-events`, iniciando nos end offsets lidos **antes** do snapshot; teste de integração (Redpanda via testcontainers, tópico com 12 partições) prova que eventos produzidos antes do `Start` não são aplicados e os produzidos depois são.
- [ ] Mensagem inválida vai para `ride-events.dlq` com header `error` (teste de integração).
- [ ] Dedupe por `event_id` (o mesmo envelope duas vezes aplica uma vez) e regra de `version` (evento com `version` ≤ última é ignorado) — testes de unidade com `WorldControl` fake.
- [ ] `DriverAssigned` de carro do pod → `DriveTo(..., "pickup", pickup)`; de carro de outro pod → nada.
- [ ] `TripStarted` → carro vai ao destino com `phase="trip"`; passageiro do pod passa a sair no lote com `ride_id`, `phase="trip"` e a posição do carro, tanto com carro local quanto remoto (fonte de posição fake).
- [ ] `TripCompleted`, `RideCancelled` e `PassengerNoShow` liberam o carro só se `RideID` atual bate; evento de corrida antiga não libera carro em corrida nova (teste).
- [ ] Passageiro fica parado no ponto final depois de `TripCompleted`, sem carimbo.
- [ ] Recuperação: com Ride API fake (`httptest`) devolvendo corridas `ASSIGNED`, `ARRIVED` e `IN_PROGRESS` e Valkey com posições, o tracker posiciona as entidades, define fases corretas e descarta eventos da fila com `version` ≤ snapshot.
- [ ] Ride API indisponível ou `DEV_MODE` desligado não impede o simulador de subir (teste com servidor que responde 503 e 404).
- [ ] `cmd/simulator/main.go` usa o `RideFollower`, com diff de exatamente uma linha (a marcada `// B12:tracker`).
- [ ] Teste do motor + tracker com OSRM e Ingest fake: `DriverAssigned` → carro chega ao embarque, reporta `0 km/h` com `phase=pickup` em ≥ 2 lotes seguidos; `TripStarted` → carro e passageiro chegam ao destino com `phase=trip`; `TripCompleted` → ambos sem carimbo.
- [ ] Métricas da tabela registradas.
- [ ] `make lint`, `make test`, `make test-int` passam.

## Como testar

```bash
go test ./internal/simulator/ -run Ride
go test -tags integration ./internal/simulator/ -run Ride

# no cluster (M4): pedir uma corrida pelo painel ou via curl e acompanhar
curl -s localhost:18084/v1/sim/stats            # on_trip > 0 em algum pod
kubectl -n rm logs statefulset/simulator -f | grep ride_id
# matar um pod no meio de uma corrida e ver a corrida terminar
kubectl -n rm delete pod simulator-0
```

## Armadilhas

- **Começar do fim sem fixar offsets**: `AtEnd()` resolve o offset quando a partição é atribuída; se o snapshot for buscado antes disso, um `TripStarted` emitido no intervalo some e o carro nunca leva o passageiro. Use end offsets explícitos lidos antes do snapshot.
- **Aplicar evento fora da goroutine do motor**: o `WorldControl` não é thread-safe. A goroutine do Kafka só enfileira.
- **Passageiro de outro shard**: `passenger_id % N` raramente coincide com `driver_id % N`. Quem envia a posição do passageiro é sempre o pod dono do passageiro; ele precisa de `TripStarted` (que tem `passenger_id`) e da posição do carro (`GEOPOS`). Nunca envie a posição de um passageiro que não é do pod: dois pods com sequências de `seq` diferentes para a mesma entidade fazem o Processor descartar pontos.
- **`DriverAssigned` não tem `passenger_id`**: não tente seguir o passageiro antes de `TripStarted`.
- **Liberação por evento atrasado**: compare `RideID` atual do carro com o `ride_id` do evento antes de liberar.
- **Snapshot sem `DEV_MODE`**: o simulador não pode cair por isso; só perde a recuperação de fases.
- **Mapa de corridas crescendo**: remova corridas terminais depois de 10 min.
- **Token em log ou métrica**: não.

## Notas do implementador

