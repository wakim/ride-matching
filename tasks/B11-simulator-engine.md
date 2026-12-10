---
id: B11
title: "Simulador: motor, OSRM, sharding, lotes, API de controle"
track: backend
status: todo
assignee: ""
depends_on: [F02]
contracts: [config.md, events.md, http-api.md, valkey.md, kafka.md]
---

## Contexto

O simulador é a fonte de todo o movimento do sistema: carros e passageiros andando pelas ruas reais do Rio, com rotas do OSRM, enviando posições ao Location Ingest a cada 2 s (fluxo 1 de `docs/architecture.md`). Roda como **StatefulSet** com sharding por `driver_id % N` (ADR-09) para que cada entidade pertença a um único pod e a ordem por entidade seja preservada até o Kafka (o Ingest só responde depois do ack, e cada pod envia um lote de cada vez).

Esta tarefa entrega o **motor**: relógio simulado, mundo (carros e passageiros), rotas, movimento, lote por tick, cliente do Ingest, cliente OSRM, configuração dinâmica via Valkey (`sim:config`) e a API de controle. **Não** segue corridas: isso é a B12, que implementa a interface `RideTracker` definida aqui. Até a B12 existir, o motor usa um `NoopTracker` e os carros só circulam.

Marco: M2 (GPS no mapa), junto com B01, B02, B10 e W01.

## Objetivo

Um binário `simulator` que, com `SIM_REPLICAS` pods, move `active_drivers` carros e mantém `active_passengers` passageiros parados perto dos hotspots, envia **um lote por tick por pod** para `POST /v1/locations` com `seq` estritamente crescente por entidade, aplica `SimConfig` em ≤ 1 s em todos os pods e expõe `GET/PUT /v1/sim/config` e `GET /v1/sim/stats`.

## Escopo

**Dentro**

- Parse do ordinal a partir de `POD_NAME` e regra de posse das entidades.
- Cliente OSRM (`/nearest`, `/route`) com limite de concorrência, timeout e métrica.
- Tipo `Route` com distância acumulada e interpolação `At(d)`.
- Mundo em memória: carros (estado, rota, posição, velocidade, `seq`, carimbo de corrida) e passageiros (posição, `seq`, carimbo de corrida).
- Planejador assíncrono de rotas (fora do caminho crítico do tick).
- Loop de tick: relógio simulado, movimento (modos `fixed`/`osrm`, jitter, paradas), ruído de GPS, montagem do lote, envio com retry, espera da resposta.
- `SimConfig`: defaults das env vars, leitura/escrita em `sim:config`, poll de 1 s, merge parcial, validação; modo pausado; escala de `active_drivers` / `active_passengers`.
- API de controle HTTP e métricas.
- Interface `RideTracker` + `WorldControl` (contrato interno com a B12) e `NoopTracker`.
- `cmd/simulator/main.go` com config, admin server, shutdown gracioso.

**Fora**

- Consumir `ride-events`, seguir corridas, recuperação de corridas no restart, `GEOPOS` de recuperação (B12).
- Helm values, StatefulSet, Service headless, Tilt (I06). O Dockerfile da raiz (F01) já gera `ridematching/simulator:dev`.
- OSRM em si (I09).

## Arquivos

Pode criar/alterar:

- `cmd/simulator/main.go` (deixa a **linha marcada** `// B12:tracker` que a B12 pode alterar; ver §10 e `TODO.md`)
- `internal/simulator/` — todos os arquivos **exceto** `rides*` (que pertencem à B12). Sugestão de divisão:
  - `clock.go` — relógio simulado e interface `Clock` (injetável em testes)
  - `shard.go` — ordinal, `Owns`, listas de ids do pod
  - `osrm.go` — cliente OSRM
  - `route.go` — `Route`, `NewRoute`, `At`
  - `world.go` — `Driver`, `Passenger`, `World`
  - `movement.go` — avanço por tick, velocidade, jitter, paradas, ruído
  - `planner.go` — fila assíncrona de pedidos de rota
  - `spawn.go` — sorteio de pontos perto de hotspots e destinos de passeio
  - `batch.go` — montagem do lote (`[]events.LocationItem`) e `Sequencer`
  - `ingest.go` — cliente `POST /v1/locations` com retry
  - `simconfig.go` — `SimConfig`, defaults, merge, validação, `ConfigStore` (Valkey)
  - `engine.go` — loop de tick e orquestração
  - `tracker.go` — `RideTracker`, `WorldControl`, `NoopTracker`
  - `api.go` — handlers HTTP de controle
  - `metrics.go` — métricas Prometheus
  - `*_test.go` correspondentes
- Acréscimos mínimos em `go.mod` / `go.sum`.
- Se `internal/contracts/api` (F02) não tiver `SimConfig`/`SimStats`, adicioná-los lá de forma retrocompatível e citar no PR.

## Especificação

### 1. Configuração (env)

Lida com `internal/platform/config` (nomes de `config.md`):

| Variável | Default | Uso aqui |
|---|---|---|
| `HTTP_ADDR` | `:8080` | API de controle |
| `ADMIN_ADDR` | `:9090` | `/healthz`, `/readyz`, `/metrics` (via `internal/platform/httpx`) |
| `VALKEY_ADDR` | `valkey.rm-infra.svc:6379` | `sim:config` |
| `TIME_WARP` | `1` | inteiro ≥ 1; rejeitar boot se < 1 (só env; o painel mostra, não altera, C24) |
| `SIM_EPOCH_MS` | `1767225600000` | época do relógio simulado (C23) |
| `SIM_DRIVERS` | `500` | ids de carros 1..N (≤ 2000, ver seed) |
| `SIM_PASSENGERS` | `200` | ids de passageiros 1..M (≤ 1000) |
| `SIM_TICK_MS` | `2000` | tick real |
| `SIM_SPEED_KMH` | `40` | default de `speed_kmh` |
| `SIM_SPEED_MODE` | `fixed` | default de `speed_mode` |
| `SIM_REPLICAS` | `1` | N do sharding |
| `POD_NAME` | — (Downward API) | ordinal |
| `KAFKA_BROKERS` | `redpanda.rm-infra.svc:9092` | não usado na B11 (B12) |
| `OSRM_URL` | `http://osrm.rm.svc:5000` | |
| `INGEST_URL` | `http://ingest.rm.svc:8080` | |
| `RIDEAPI_URL` | `http://rideapi.rm.svc:8080` | não usado na B11 (B12) |

Falhar o boot (exit ≠ 0 com log claro) se `SIM_DRIVERS > 2000`, `SIM_PASSENGERS > 1000`, `TIME_WARP < 1`, `SIM_REPLICAS < 1` ou ordinal inválido.

### 2. Sharding

- Ordinal = inteiro depois do **último** `-` de `POD_NAME` (`simulator-0` → 0, `simulator-12` → 12). Se `POD_NAME` estiver vazio e `SIM_REPLICAS == 1`, ordinal = 0 (execução local). Se não for parseável, ou `ordinal >= SIM_REPLICAS`, falhar no boot.
- **Regra única (`config.md`, CHANGES.md C22):** o pod é dono do carro `id` se `driver_id % SIM_REPLICAS == ordinal`. Os ids começam em 1, então com N=3 o pod 0 fica com 3, 6, 9…; o pod 1 com 1, 4, 7…; o pod 2 com 2, 5, 8…. **Não** usar `(id-1) % N`; a mesma fórmula tem de ser usada pela B12 e por qualquer ferramenta que precise saber qual pod tem um carro.
- **Passageiros:** `passenger_id % SIM_REPLICAS == ordinal` (`config.md`, C22).
- Expor `func Owns(id, replicas, ordinal int) bool` e `func OwnedIDs(max, replicas, ordinal int) []int` (puros, testáveis).
- Entidade **ativa** = dona do pod **e** `id <= active_drivers` (ou `active_passengers`). `active_*` é um total **global** (ids 1..K), não por pod.
- Mudar `SIM_REPLICAS` exige restart de todos os pods (o StatefulSet reinicia por mudança de env). ADR-09 pede que isso seja feito com a simulação pausada; não há rebalanceamento a quente.

### 3. Relógio simulado e `seq`

- Relógio simulado do contrato (`config.md`, `events.md`, CHANGES.md C23): `sim_ts_ms = SIM_EPOCH_MS + (agora_ms − SIM_EPOCH_MS) × TIME_WARP`, com `SIM_EPOCH_MS` lido do ambiente (default `1767225600000`, 2026-01-01 UTC). Nunca volta no restart (com o mesmo `TIME_WARP`) e é igual entre pods.

  ```go
  func SimNow(realMs, epochMs, warp int64) int64 { return epochMs + (realMs-epochMs)*warp }
  ```

  Com `TIME_WARP=1`, `sim_ts_ms == now_ms`. O avanço nominal por tick é `SIM_TICK_MS × TIME_WARP`. O `dt` simulado usado no movimento é `simNow - lastSimNow`, limitado a `3 × SIM_TICK_MS × TIME_WARP` (evita teletransporte depois de uma longa indisponibilidade do Ingest).
- `Sequencer`: ao subir, `base = time.Now().UnixMilli()`; cada entidade começa com `lastSeq = base`; a cada item montado, `seq = lastSeq + 1`. Nunca reinicia enquanto o processo vive. Como o pod gera no máximo 1 item por entidade a cada `SIM_TICK_MS` (≥ 1 ms), um restart sempre começa acima do último `seq` anterior (`events.md`: "no restart, começa de `now_ms`").
- O `seq` é atribuído **na montagem do lote**; um reenvio do mesmo lote (503) usa exatamente os mesmos bytes e, portanto, o mesmo `seq`.

### 4. Cliente OSRM

Interface (para fakes em testes):

```go
type Router interface {
    Nearest(ctx context.Context, p geo.LatLng) (geo.LatLng, error)
    Route(ctx context.Context, from, to geo.LatLng) (*Route, error)
}
```

- `Nearest`: `GET {OSRM_URL}/nearest/v1/driving/{lng},{lat}?number=1` → `waypoints[0].location` (`[lng, lat]`). **Atenção à ordem lng,lat** na URL e na resposta.
- `Route`: `GET {OSRM_URL}/route/v1/driving/{lng1},{lat1};{lng2},{lat2}?overview=full&geometries=geojson&annotations=speed&steps=false` → `routes[0].geometry.coordinates` (`[][2]float64`, lng/lat), `routes[0].distance` (m), `routes[0].legs[0].annotation.speed` (`[]float64`, m/s, um valor por par de coordenadas consecutivas).
- `code != "Ok"` (`NoRoute`, `NoSegment`, …) → erro tipado `ErrNoRoute`. HTTP ≠ 200 → erro.
- Timeout por chamada: 3 s. Semáforo de concorrência: 8 chamadas simultâneas por pod (constante, ajustável por flag interna). Sem retry interno; quem chama decide.
- Se `len(speed) != len(coords) - 1`, ignorar as velocidades (rota sem anotações, modo `osrm` cai no `speed_kmh` fixo para essa rota) e contar em log `debug`.
- Formatar coordenadas com `strconv.FormatFloat(x, 'f', 6, 64)`.
- Métrica `rm_sim_osrm_seconds{endpoint="route"|"nearest", result="ok"|"error"}` em toda chamada.
- No boot, esperar o OSRM responder (`Nearest` no centro do mapa) com backoff até 120 s (o OSRM pode estar carregando o grafo); `/readyz` só fica OK depois disso.

### 5. `Route` e interpolação

```go
type Route struct {
    Points   []geo.LatLng // >= 2 pontos
    Cum      []float64    // Cum[0]=0; Cum[i]=Cum[i-1]+haversine(Points[i-1],Points[i])
    SpeedsMS []float64    // opcional; len = len(Points)-1
    Total    float64      // = Cum[len-1]
}
func NewRoute(points []geo.LatLng, speeds []float64) (*Route, error)
// At devolve posição, heading (graus 0–360, bearing do segmento) e índice do segmento para a distância d ao longo da rota.
func (r *Route) At(d float64) (p geo.LatLng, heading float64, seg int)
```

- Usar `geo.Haversine`, `geo.Bearing` e a interpolação de `internal/geo` (mesma fórmula do Lua do Processor).
- `At` faz busca binária em `Cum` (`sort.SearchFloat64s`), interpola linearmente entre `Points[seg]` e `Points[seg+1]` pela fração `(d - Cum[seg]) / (Cum[seg+1]-Cum[seg])`. `d < 0` → início; `d >= Total` → último ponto.
- Segmentos de comprimento 0 (pontos duplicados do OSRM) não podem dividir por zero: remover duplicatas consecutivas em `NewRoute` (somando as velocidades corretamente: descartar a velocidade do segmento removido).
- **Ponto final exato:** quando a rota é para um alvo de corrida (B12) ou para o destino de passeio, se `haversine(últimoPonto, alvo) > 1 m`, acrescentar o alvo exato como último ponto (o OSRM devolve o ponto encaixado na via; o destino clicado no painel pode estar a dezenas de metros da rua, e a geofence é de 50 m). A velocidade desse trecho extra é 10 km/h.
- Fallback sem OSRM: `StraightRoute(from, to)` com 2 pontos (usado quando o OSRM falha repetidamente para alvo de corrida, ver §7).

### 6. Mundo

```go
type DriverState int // Roaming, WaitingRoute, Stopped, ToTarget, Parked
type Driver struct {
    ID        int
    Active    bool
    HasPos    bool
    Pos       geo.LatLng   // posição verdadeira (sem ruído)
    Heading   float64
    SpeedKmh  float64      // velocidade efetiva do último tick
    State     DriverState
    Route     *Route
    RouteD    float64      // distância já percorrida na rota
    Goal      Goal         // GoalRoam{Dest} ou GoalTarget{Target, RideID, Phase}
    Gen       uint64       // incrementa a cada novo objetivo; descarta respostas de rota velhas
    SpeedFac  float64      // fator de jitter atual
    StopUntil int64        // sim ms até o qual está parado (stops)
    RideID    string       // carimbo; vazio fora de corrida
    Phase     string       // "", "pickup", "trip"
    LastSeq   int64
}
type Passenger struct {
    ID       int
    Active   bool
    HasPos   bool
    Pos      geo.LatLng
    RideID   string // só na fase trip
    Phase    string // "" ou "trip"
    Follow   *geo.LatLng // posição a copiar neste tick (definida pelo tracker)
    LastSeq  int64
}
```

O mundo só é tocado pela goroutine do motor. Qualquer outra goroutine (planner, API, tracker da B12) se comunica por canais ou pelos métodos chamados **dentro** do tick (ver §10).

### 7. Planejador de rotas

- Fila (`chan routeReq`, capacidade `2 × SIM_DRIVERS`) atendida por 8 goroutines que chamam `Router.Route`; resultados voltam por `chan routeRes{DriverID, Gen, Route, Err}`.
- No início de cada tick, o motor drena os resultados sem bloquear; resposta com `Gen` diferente do `Gen` atual do carro é descartada (ex.: um destino de passeio pedido antes da B12 atribuir uma corrida).
- Enquanto espera a rota, o carro fica em `WaitingRoute` (parado, `speed_kmh = 0`).
- Passeio (`Roaming`): ao chegar ao fim da rota, sortear novo destino (ver §9) e pedir rota. Pré-busca opcional: pedir a próxima rota quando faltar < 300 m.
- Erro de rota para passeio: sortear outro destino no próximo tick (máximo 1 pedido por carro por tick).
- Erro de rota para alvo de corrida: retentar com backoff (2, 4, 8 s reais); após 3 falhas, usar `StraightRoute` para não travar a corrida; log `warn` com `driver_id`, `ride_id`.

### 8. Movimento por tick

Para cada carro ativo, com `dt = simDt` em segundos:

1. Se `State == Parked` ou `WaitingRoute`: `SpeedKmh = 0`, posição inalterada.
2. Se `stops == true` e o carro está em movimento, a cada tick com probabilidade `p = 0.03 × (dt / 2)` (limitada a 0,5) inicia uma parada de `U(10, 40)` s simulados (`State = Stopped`, `SpeedKmh = 0`). **Não** iniciar paradas a menos de 150 m do alvo de uma corrida (evita contar leituras de geofence fora de hora e atrasar chegadas).
3. Velocidade do segmento: `fixed` → `speed_kmh / 3.6`; `osrm` → `SpeedsMS[seg]` (se ausente ou 0, `speed_kmh / 3.6`). Multiplicar por `SpeedFac = 1 + speed_jitter × U(-1, 1)`, re-sorteado a cada nova rota e a cada 30 s simulados. Limitar ao intervalo [5, 110] km/h.
4. Integrar atravessando segmentos: enquanto houver tempo `t`, consumir `min(t × v, distância até o fim do segmento)`, recalculando `v` no segmento seguinte. Ao atingir `Total`: alvo de corrida → `State = Parked` exatamente no último ponto; passeio → novo destino.
5. `Pos, Heading = Route.At(RouteD)`. `SpeedKmh = distância percorrida neste tick / dt × 3.6` (velocidade **efetiva**: 0 parado, menor ao chegar). Parado mantém o último `Heading`.

O relatório `speed_kmh < GEOFENCE_MAX_SPEED_KMH` em 2 leituras é o que faz o Processor confirmar a chegada: um carro estacionado no alvo **tem** de reportar `0`.

### 9. Sorteio de posições

- Hotspots e pesos de `config.md` (Centro 5, Copacabana 4, Barra 3, Galeão 2, Maracanã 2), raio de dispersão 1,5 km: escolher hotspot por peso, sortear distância `r = 1500 × sqrt(U(0,1))` e ângulo uniforme, converter com `geo` (deslocamento por bearing/distância).
- Boot: passageiros e carros sem posição recuperada (ver `RideTracker.Start`) recebem ponto perto de hotspot e encaixe em via com `Nearest` (concorrência 8). Falha do `Nearest` → usar o ponto sorteado.
- Destino de passeio: 60 % ponto perto de hotspot; 40 % ponto a `U(1000, 4000)` m em direção aleatória da posição atual. Sempre limitar à bounding box do Rio com margem de 0,01° (`minLng -43.80, minLat -23.08, maxLng -43.09, maxLat -22.74`).
- Passageiros são **estáticos** (`speed_kmh = 0`, `heading = 0`), exceto quando o tracker define `Follow` (fase `trip`, B12).

### 10. `RideTracker` (contrato interno com a B12)

Arquivo `tracker.go`. A B12 implementa em `rides*.go`; até lá, `NoopTracker`.

```go
// WorldControl só pode ser usado dentro de Start ou BeforeTick (goroutine do motor).
type WorldControl interface {
    OwnsDriver(id int) bool
    OwnsPassenger(id int) bool
    Driver(id int) (DriverView, bool)       // cópia: Pos, HasPos, Active, RideID, Phase, State
    Passenger(id int) (PassengerView, bool)
    PlaceDriver(id int, p geo.LatLng)        // recuperação: define posição sem rota
    PlacePassenger(id int, p geo.LatLng)
    // Leva o carro até target com carimbo rideID/phase ("pickup" ou "trip"); incrementa Gen,
    // descarta a rota atual e pede nova ao planner; ao chegar, fica Parked reportando 0 km/h.
    DriveTo(driverID int, rideID, phase string, target geo.LatLng)
    // Limpa carimbo e volta a passear (novo destino aleatório).
    ReleaseDriver(driverID int)
    // Carimba o passageiro (fase trip) e faz ele copiar 'pos' neste tick.
    FollowPassenger(passengerID int, rideID string, pos geo.LatLng)
    // Limpa carimbo; passageiro fica parado em 'at'.
    ReleasePassenger(passengerID int, at geo.LatLng)
}

type RideTracker interface {
    // Chamado uma vez, antes do spawn padrão e do primeiro tick. Pode bloquear (recuperação).
    // Entidades com posição definida aqui não são sorteadas.
    Start(ctx context.Context, w WorldControl) error
    // Chamado no início de cada tick, antes do movimento.
    BeforeTick(simNowMs int64, w WorldControl)
    // Chamado depois do movimento dos carros e antes da montagem do lote (passageiro segue o carro no mesmo tick).
    AfterMove(simNowMs int64, w WorldControl)
}

type NoopTracker struct{}
```

- Erro de `Start` é logado e o motor segue com spawn padrão (o simulador não pode ficar fora do ar por causa da Ride API).
- Um carro com `RideID != ""` nunca é desativado por redução de `active_drivers` até `ReleaseDriver` (ver §12).
- `cmd/simulator/main.go` recebe o tracker por construtor: `simulator.NewEngine(cfg, deps, tracker)`. Nesta tarefa o tracker vem de **uma linha marcada**, a única de `main.go` que a B12 pode alterar (exceção de `TODO.md`, CHANGES.md C26):

  ```go
  var tracker simulator.RideTracker = simulator.NoopTracker{} // B12:tracker
  ```

  Antes dessa linha, `main.go` precisa ter em escopo `ctx`, `cfg` (config do simulador, com `RIDEAPI_URL` e `KAFKA_BROKERS`), `vk` (cliente Valkey), `clock` e `log`, para que a B12 troque a linha por uma única chamada de construtor sem tocar no resto do arquivo.

### 11. Lote e envio

Ordem dentro de um tick (um único goroutine):

1. Ler `SimConfig` atual (atualizada pelo poller, §12) e drenar resultados do planner.
2. Se `paused`: não mover, não enviar; atualizar `lastSimNow = simNow`, métricas, e voltar a esperar o próximo tick.
3. `tracker.BeforeTick` → mover carros (§8) → `tracker.AfterMove` → aplicar `Follow` dos passageiros.
4. Montar o lote: um `events.LocationItem` por carro ativo do pod e por passageiro ativo do pod, **mesmo parado** (mantém `last_seen` e GEO frescos). Ordem determinística: carros por id, depois passageiros por id.
   - `entity_id` = `driver:<id>` / `passenger:<id>`; `kind` = `driver` / `passenger`.
   - `lat`, `lng`: posição verdadeira + ruído gaussiano com σ = `gps_noise_m` **só para carros** (passageiros sem ruído); depois do ruído, limitar à bounding box.
   - `speed_kmh` ≥ 0; `heading` normalizado em [0, 360).
   - `sim_ts_ms` = `SimNow(now, SIM_EPOCH_MS, TIME_WARP)`; `sent_at_ms` = `now` real na montagem.
   - `ride_id` e `phase` **só** quando carimbados (`omitempty`): carro em `pickup` ou `trip`; passageiro só em `trip`.
5. Serializar uma vez e enviar `POST {INGEST_URL}/v1/locations` com `{"items":[...]}` e `Content-Type: application/json`. Se o total exceder 5000 itens (default de `INGEST_MAX_BATCH`), dividir em sublotes enviados **em sequência**, cada um esperando a resposta.
6. **Esperar a resposta antes de qualquer outro envio.** Respostas:
   - `200 {"accepted": n, "rejected": [...]}` → somar métricas; log `debug` dos rejeitados (com `reason`), `warn` se > 1 % do lote.
   - `503` (`kafka_unavailable`), outro `5xx` ou erro de rede → **reenviar o mesmo corpo** com backoff 250 ms, 500 ms, 1 s, 1 s… até sucesso ou `ctx` cancelado; cada falha incrementa `rm_sim_ingest_errors_total{reason}`.
   - `400` → bug: log `error` com o corpo da resposta, descartar o lote, `rm_sim_ingest_errors_total{reason="bad_request"}`.
7. Só depois de concluir o envio o tick termina. Usar `time.Ticker(SIM_TICK_MS)`; se o tick passou do intervalo, o próximo começa imediatamente (o `Ticker` descarta ticks acumulados) e `rm_sim_tick_overruns_total` incrementa. Nunca há dois lotes em voo no mesmo pod.

Cliente HTTP com timeout de 10 s por requisição e propagação de contexto de trace (`otelhttp`).

### 12. `SimConfig` (Valkey `sim:config`)

```json
{ "paused": false, "speed_kmh": 40, "speed_mode": "fixed", "speed_jitter": 0.15,
  "stops": false, "gps_noise_m": 4, "active_drivers": 500, "active_passengers": 200 }
```

- Defaults quando a chave não existe: `paused=false`, `speed_kmh=SIM_SPEED_KMH`, `speed_mode=SIM_SPEED_MODE`, `speed_jitter=0.15`, `stops=false`, `gps_noise_m=4`, `active_drivers=SIM_DRIVERS`, `active_passengers=SIM_PASSENGERS`.
- Validação: `speed_kmh` em [5, 120]; `speed_mode` ∈ {`fixed`, `osrm`}; `speed_jitter` em [0, 0.5]; `gps_noise_m` em [0, 50]; `active_drivers` em [0, `SIM_DRIVERS`]; `active_passengers` em [0, `SIM_PASSENGERS`]. Campos desconhecidos → erro.
- Poller: a cada 1 s, `GET sim:config`; se o JSON mudou, decodificar, validar e publicar a nova config para o motor (por `atomic.Pointer[SimConfig]`). Erro de Valkey: manter a última config, log `warn` limitado (1 por 30 s).
- Valor inválido gravado por terceiros: ignorar, manter a anterior, log `error`.
- Escala:
  - `active_drivers` maior: novos carros ativos recebem posição de hotspot (com `Nearest`, assíncrono; até ter posição não entram no lote).
  - `active_drivers` menor: carros com id acima do limite e sem `RideID` ficam inativos (param de enviar; o `last_seen` envelhece e o `FindCandidates` os ignora em 30 s). Carros em corrida só ficam inativos depois de `ReleaseDriver`.
  - Passageiros: idem; passageiro em `trip` não é desativado.
- `paused=true`: nada se move e **nada é enviado**. É o estado seguro para mudar `SIM_REPLICAS` (nenhum pod envia, então não há duas fontes de `seq` para a mesma entidade). Ao despausar, o primeiro `dt` é o nominal (o relógio não "salta").

### 13. API de controle (`HTTP_ADDR`, base `/v1/sim`)

Erros sempre `{"error": "<codigo>", "message": "<texto>"}`.

| Rota | Comportamento |
|---|---|
| `GET /v1/sim/config` | `200 SimConfig` efetivo (o de `sim:config`, ou os defaults se ausente). Valkey indisponível → `503 dependency_unavailable` (C19). |
| `PUT /v1/sim/config` | Corpo = `SimConfig` parcial. Ler a config atual (`GET sim:config` ou defaults), fazer merge campo a campo (só campos presentes no JSON), validar, `SET sim:config <json>`, aplicar localmente na hora e responder `200 SimConfig` completo. Corpo inválido ou fora dos limites → `400 invalid_body` com a mensagem do campo. Valkey indisponível → `503 dependency_unavailable` (C19). Os outros pods aplicam em ≤ 1 s pelo poller. |
| `GET /v1/sim/stats` | `200 {pod, drivers, passengers, on_trip, ticks, last_tick_ms}` **deste pod**: `pod` = `POD_NAME` (ou `local`), `drivers`/`passengers` = entidades ativas do pod, `on_trip` = carros do pod com `RideID != ""`, `ticks` = ticks concluídos desde o boot, `last_tick_ms` = instante Unix (ms) do fim do último tick (C24). Cada chamada responde por um pod (o Service balanceia); quem agrega é o painel (W03). |

Merge parcial: decodificar o corpo em `map[string]json.RawMessage`, recusar chaves desconhecidas, aplicar cada chave sobre a struct atual. Corrida entre dois `PUT` simultâneos: último a escrever vence (aceitável).

O handler não toca o mundo: lê contadores atômicos publicados pelo motor ao fim de cada tick.

### 14. `main.go`

1. Config, logger (`logx`), OTel (`otelx`), admin (`httpx`) com `/readyz` dependente de: OSRM respondeu ao menos uma vez, Valkey `PING` OK, spawn inicial concluído.
2. Valkey (`valkeyx`), `ConfigStore`, poller.
3. Router OSRM, planner, cliente do Ingest.
4. `NewEngine(...)`, `tracker.Start`, spawn padrão, loop de tick em goroutine.
5. Servidor da API de controle.
6. `SIGTERM`: parar de agendar ticks, deixar o envio em voo terminar (máx. 5 s), fechar servidores; total ≤ 20 s.

## Métricas e logs

Todas com label `service="simulator"` (via `internal/platform`).

| Métrica | Tipo | Labels | Significado |
|---|---|---|---|
| `rm_sim_tick_seconds` | histogram | — | duração do tick inteiro (movimento + lote + envio, incluindo retries). Buckets: 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10 |
| `rm_sim_entities` | gauge | `kind` (`driver`/`passenger`), `state` | entidades ativas do pod por estado. Carros: `roaming`, `waiting_route`, `stopped`, `pickup`, `parked`, `trip`. Passageiros: `idle`, `trip` |
| `rm_sim_ingest_errors_total` | counter | `reason` (`unavailable`, `http_5xx`, `network`, `bad_request`) | falhas de envio ao Ingest |
| `rm_sim_osrm_seconds` | histogram | `endpoint` (`route`/`nearest`), `result` (`ok`/`error`) | latência das chamadas OSRM |
| `rm_sim_ingest_items_total` | counter | `result` (`accepted`/`rejected`) | itens por resposta do Ingest |
| `rm_sim_tick_overruns_total` | counter | — | ticks que passaram de `SIM_TICK_MS` |
| `rm_sim_paused` | gauge | — | 1 se pausado |

Logs (JSON, `slog`): boot (`pod`, `ordinal`, `replicas`, `owned_drivers`, `owned_passengers`, `time_warp`), mudança de config aplicada (campos alterados), erros do Ingest e do OSRM com amostragem (no máximo 1 log por motivo a cada 10 s), carro sem rota para alvo de corrida (`driver_id`, `ride_id`).

## Critérios de aceite

- [ ] `ParseOrdinal` e `Owns` implementados com as regras `driver_id % SIM_REPLICAS == ordinal` e `passenger_id % SIM_REPLICAS == ordinal` (C22); teste cobre `simulator-0`, `simulator-12`, `a-b-3`, nome sem sufixo, vazio com 1 réplica, ordinal ≥ réplicas; teste de partição: para N ∈ {1, 2, 3, 5}, ids 1..500 caem em exatamente um pod.
- [ ] `Route`: teste de `Cum` contra `geo.Haversine`, `At(0)`, `At(Total)`, `At` no meio de um segmento (interpolação linear), `d < 0`, `d > Total`, pontos duplicados, heading igual ao bearing do segmento; ponto final exato acrescentado quando o alvo está a > 1 m.
- [ ] Movimento: teste com relógio e RNG fixos — 36 km/h por 2 s anda 20 m (±0,5 m); com `TIME_WARP=10` anda 200 m; atravessa segmentos; ao chegar no alvo fica `Parked` e reporta `speed_kmh = 0`; jitter respeita `[1-j, 1+j]`; paradas não começam a < 150 m do alvo.
- [ ] `Sequencer`: `seq` começa em `now_ms + 1`, estritamente crescente por entidade em ticks consecutivos; reenvio após 503 tem o mesmo `seq`; um novo `Sequencer` criado depois começa acima do último valor do anterior.
- [ ] Montagem do lote: um item por entidade ativa do pod; nomes de campos JSON exatamente como `events.md`; `ride_id`/`phase` omitidos fora de corrida; passageiro só carimbado em `trip`; coordenadas dentro da bbox mesmo com ruído; `heading` em [0, 360).
- [ ] Cliente OSRM testado com `httptest.Server`: URL com `lng,lat` e os parâmetros `overview=full&geometries=geojson&annotations=speed`; parse de geometria e velocidades; `code != "Ok"` → `ErrNoRoute`; anotações com tamanho errado → rota sem velocidades; timeout.
- [ ] Cliente do Ingest testado com `httptest.Server` que responde 503, 503, 200: três requisições com corpo idêntico, nenhuma sobreposta; 400 descarta o lote; nenhum segundo lote começa antes da resposta do primeiro.
- [ ] `SimConfig`: defaults das env vars, merge parcial, validação de limites, campo desconhecido → `400 invalid_body`; poller aplica mudança gravada por outro processo em ≤ 1,5 s (teste de integração com `valkey/valkey:8.0`, build tag `integration`).
- [ ] `paused=true` faz o motor parar de enviar (teste com Ingest fake conta 0 requisições em 3 ticks) e ao despausar o primeiro `dt` é o nominal.
- [ ] `active_drivers` reduzido desativa só carros sem corrida; aumentado ativa novos com posição.
- [ ] API: `GET/PUT /v1/sim/config` e `GET /v1/sim/stats` com testes de handler (store fake); Valkey fora → `503 dependency_unavailable`; `last_tick_ms` é instante Unix em ms.
- [ ] `SimNow` com `SIM_EPOCH_MS` do ambiente: teste com `TIME_WARP=1` (igual ao relógio real) e `TIME_WARP=10` (C23).
- [ ] `cmd/simulator/main.go` com a linha marcada `// B12:tracker` e as variáveis que a B12 precisa em escopo.
- [ ] `RideTracker`, `WorldControl` e `NoopTracker` exportados e documentados; teste com um tracker fake que chama `DriveTo` e verifica carimbo `pickup` no lote seguinte e `Parked` + 0 km/h ao chegar.
- [ ] Teste do motor ponta a ponta (sem rede real): OSRM fake + Ingest fake, 3 ticks com relógio fake → 3 POSTs, posições avançam, `seq` cresce.
- [ ] Métricas da tabela registradas e visíveis em `/metrics`.
- [ ] `make lint` e `make test` passam.

## Como testar

```bash
go test ./internal/simulator/... ./cmd/simulator/...
go test -tags integration ./internal/simulator/...      # Valkey via testcontainers

# local contra o cluster (port-forwards do Tilt: OSRM 5000, Ingest 18081)
kubectl -n rm-infra port-forward svc/valkey 6379:6379 &
POD_NAME=simulator-0 SIM_REPLICAS=1 SIM_DRIVERS=50 SIM_PASSENGERS=20 \
OSRM_URL=http://localhost:5000 INGEST_URL=http://localhost:18081 VALKEY_ADDR=localhost:6379 \
HTTP_ADDR=:28084 ADMIN_ADDR=:29090 go run ./cmd/simulator

curl -s localhost:28084/v1/sim/config
curl -s -X PUT localhost:28084/v1/sim/config -d '{"speed_kmh":60,"stops":true}'
curl -s localhost:28084/v1/sim/stats
curl -s localhost:29090/metrics | grep rm_sim_

# no cluster (depois da I06)
curl -s localhost:18084/v1/sim/stats
kubectl -n rm scale statefulset simulator --replicas 3   # só com paused=true e SIM_REPLICAS=3 no values
```

## Armadilhas

- **Ordem lng/lat**: OSRM e GeoJSON usam `[lng, lat]`; os contratos usam `{lat, lng}`. Inverter faz carros aparecerem no oceano Índico e o Ingest rejeitar tudo por `outside_area`.
- **Fórmula de sharding**: `id % N == ordinal` com ids a partir de 1. Usar `(id-1) % N` em um lugar e `id % N` em outro faz dois pods enviarem o mesmo carro (com `seq` diferentes: o Processor descarta metade das posições de corrida) ou nenhum pod enviá-lo.
- **Dois lotes em voo**: disparar o POST numa goroutine e seguir o tick quebra a ordem por entidade. O envio é síncrono no loop.
- **Retry com lote novo**: reconstruir o lote no retry gera `seq` novos (seguro, mas mascara o problema e duplica pontos). Reenviar os mesmos bytes.
- **Velocidade reportada ao estacionar**: reportar a velocidade "configurada" em vez da efetiva faz a geofence nunca contar leituras (`speed_kmh < 5`) e a corrida nunca chega em modo `auto`.
- **Ruído de GPS no passageiro**: passageiro parado "tremendo" polui o mapa; ruído só em carro. O ruído também não pode tirar o ponto da bbox.
- **Rota velha sobrescrevendo objetivo novo**: sem `Gen`, uma rota de passeio que chega depois de `DriveTo` manda o carro embora do embarque.
- **OSRM no caminho do tick**: chamar `/route` de forma síncrona dentro do tick com 500 carros estoura os 2 s. Use o planner.
- **`TIME_WARP` alto**: com `TIME_WARP=20`, `dt` = 40 s; um carro a 40 km/h anda ~450 m por tick e pode "pular" a geofence de 50 m se não estacionar exatamente no alvo. Por isso o carro sempre para **no** último ponto da rota e o último ponto é o alvo exato.
- **Mudar `TIME_WARP` entre restarts** muda a inclinação de `SimNow` e pode fazer `sim_ts_ms` andar para trás; documente que `TIME_WARP` só muda com corridas encerradas.
- **Estado global**: nada de `rand` global nem `time.Now` direto no motor; injete `Clock` e `*rand.Rand` (`math/rand/v2` com seed) para testes determinísticos.
- **Valkey fora**: o simulador continua andando com a última config; só a API de controle responde 503.

## Notas do implementador

