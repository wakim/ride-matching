---
id: B03
title: "Location Processor: corrida, Lua, geofence, Updates"
track: backend
status: todo
assignee: ""
depends_on: [B02]
contracts: [valkey.md, temporal.md, database.md, events.md, kafka.md, config.md]
---

## Contexto

O Processor (B02) já consome `locations`, grava o GEO e entrega a um `TripHandler` os itens de **motorista** com `ride_id` (passageiros alimentam só o GEO, `CHANGES.md` C14), por partição e em ordem de offset. Esta tarefa implementa esse handler: para cada posição de um motorista em corrida, roda o script Lua `apply_trip_position` sobre o hash `trip:{ride_id}` (descarta `seq` antigo, soma distância na fase `trip` usando o relógio simulado, conta leituras dentro da geofence) e, quando a geofence confirma, envia ao `RideWorkflow` o Update `arrived` (embarque) ou `complete` (destino), se o modo da corrida for `auto`.

Por que assim (ADR-05): não há ordem entre `locations` e `ride-events`. A posição traz `ride_id` e `phase` carimbados; o Processor busca o alvo no Postgres na primeira vez e guarda em `trip:{ride_id}`. O Valkey não é fonte da verdade: se o hash sumir, ele é recriado na próxima posição (distância parcial perdida é aceitável e vira métrica).

É o que fecha o marco M4: a corrida termina sozinha pelo GPS.

## Objetivo

Implementar `internal/location/trip*` (um `TripHandler` real) e `internal/platform/valkeyx/scripts/apply_trip_position.lua` exatamente como em `valkey.md`, com inicialização a partir do Postgres, Updates idempotentes ao Temporal com os UpdateIDs de `temporal.md`, marcação `*_acked` e testes de integração.

## Escopo

**Dentro**

- Script Lua `apply_trip_position.lua`.
- Handler de corrida: execução do script, inicialização (`code -2`), leitura do modo, envio de Updates, retries, marcação `*_acked`.
- Interface fina sobre o cliente Temporal (para testes com fake) e implementação real.
- Leitura de `GEOFENCE_RADIUS_M`, `GEOFENCE_MAX_SPEED_KMH`, `GEOFENCE_READINGS`, `MAX_PLAUSIBLE_SPEED_KMH`.
- Wiring no `cmd/processor/main.go` (uma linha marcada, ver Arquivos).
- Testes: Lua × `internal/geo`, duplicatas, fora de ordem, `TIME_WARP`, geofence, Updates.

**Fora**

- Consumo Kafka, GEO, commit (B02).
- Workflow e validators (B04); activities `MarkArrived`/`CompleteRide` (B06).
- Escrita de `ride:{id}:mode` (activity `SetMode`, `temporal.md`, C11); a B03 só lê.
- Deploy.

## Arquivos

Pode criar/alterar:

- `internal/location/trip*` (ex.: `trip.go`, `trip_config.go`, `trip_lua.go`, `trip_store.go`, `trip_updater.go`, `trip_metrics.go`, `trip_test.go`, `trip_integration_test.go`)
- `internal/platform/valkeyx/scripts/apply_trip_position.lua`
- **Exceção prevista (`CHANGES.md` C26):** em `cmd/processor/main.go` (da B02), alterar **só a linha marcada** `// B03:TRIP_HANDLER`, trocando `location.NewNoopTripHandler(tripDeps)` por `location.NewTripHandlerFromDeps(tripDeps)`. O construtor (em `trip*.go`) cria o pool Postgres (`internal/platform/pgx`) e o cliente Temporal (`internal/platform/temporalx`) a partir de `tripDeps.Common`, registra os checks no `/readyz` via `tripDeps.Admin.AddCheck` e devolve um handler que implementa `io.Closer` (o `Processor.Run` da B02 chama `Close()` no fim). Nenhuma outra linha do `main.go` muda.
- Se o carregador de scripts de `valkeyx` (F02) não pegar o novo arquivo automaticamente (ex.: `//go:embed scripts/*.lua`), acréscimo retrocompatível mínimo em `valkeyx` mencionado no PR.

## Especificação

### Configuração (`trip_config.go`)

```go
type TripConfig struct {
    RadiusM         float64 // GEOFENCE_RADIUS_M, default 50
    MaxSpeedKmh     float64 // GEOFENCE_MAX_SPEED_KMH, default 5
    Readings        int     // GEOFENCE_READINGS, default 2
    MaxPlausibleKmh float64 // MAX_PLAUSIBLE_SPEED_KMH, default 150
}
func LoadTripConfig() (TripConfig, error)   // via internal/platform/config
```

Constantes: `tripTTL = 6h`, `updateTimeout = 10s` (por chamada), backoff de retry 200 ms ×2 máx. 5 s (`valkey.md`, C16), sem orçamento máximo: o item só sai do retry com resposta classificada ou `ctx` cancelado.

### Script `apply_trip_position.lua` (exatamente `valkey.md`)

Entrada: `KEYS[1] = trip:{ride_id}`; `ARGV = seq, lat, lng, sim_ts_ms, speed_kmh, phase, radius_m, max_speed_kmh, readings, max_plausible_kmh`. Saída: `{code, dist_m, dur_s}`.

Esqueleto de referência (Lua 5.1; ajuste estilo, não semântica):

```lua
local R = 6371000
local function rad(d) return d * math.pi / 180 end
local function haversine(lat1, lng1, lat2, lng2)
  local dlat, dlng = rad(lat2 - lat1), rad(lng2 - lng1)
  local a = math.sin(dlat / 2) ^ 2 + math.cos(rad(lat1)) * math.cos(rad(lat2)) * math.sin(dlng / 2) ^ 2
  return 2 * R * math.atan2(math.sqrt(a), math.sqrt(1 - a))
end

local key = KEYS[1]
local seq, lat, lng = tonumber(ARGV[1]), tonumber(ARGV[2]), tonumber(ARGV[3])
local sim_ts, speed, phase = tonumber(ARGV[4]), tonumber(ARGV[5]), ARGV[6]
local radius, max_speed = tonumber(ARGV[7]), tonumber(ARGV[8])
local readings, max_plausible = tonumber(ARGV[9]), tonumber(ARGV[10])

local h = redis.call('HMGET', key, 'phase', 'last_seq', 'last_lat', 'last_lng', 'last_sim_ts_ms',
  'dist_m', 'hits', 'target_lat', 'target_lng', 'trip_start_sim_ts_ms', 'arrived_acked', 'complete_acked')
-- 1. hash ausente
if not h[1] then return {-2, '0', '0'} end
local dist = tonumber(h[6]) or 0
-- 2. duplicata / fora de ordem (antes da fase: C15)
if seq <= (tonumber(h[2]) or 0) then return {-1, tostring(dist), '0'} end
-- 3. fase: anterior à do hash -> -1; avançou (pickup -> trip) -> -2
if phase ~= h[1] then
  if phase == 'pickup' and h[1] == 'trip' then return {-1, tostring(dist), '0'} end
  return {-2, tostring(dist), '0'}
end
-- 4. distância só na fase trip, com filtro de velocidade pelo relógio simulado
if h[3] and h[5] and phase == 'trip' then
  local d = haversine(tonumber(h[3]), tonumber(h[4]), lat, lng)
  local dt = sim_ts - tonumber(h[5])
  if dt > 0 and (d / dt * 3600) <= max_plausible then dist = dist + d end
end
-- 5. última posição
-- 6. geofence
local hits = tonumber(h[7]) or 0
if haversine(lat, lng, tonumber(h[8]), tonumber(h[9])) <= radius and speed < max_speed then
  hits = hits + 1 else hits = 0 end
redis.call('HSET', key, 'last_seq', ARGV[1], 'last_lat', ARGV[2], 'last_lng', ARGV[3],
  'last_sim_ts_ms', ARGV[4], 'dist_m', tostring(dist), 'hits', hits)
-- 7. confirmação
local code, dur = 0, 0
if hits >= readings then
  if phase == 'pickup' and h[11] ~= '1' then code = 1
  elseif phase == 'trip' and h[12] ~= '1' then
    code = 2; dur = (sim_ts - (tonumber(h[10]) or sim_ts)) / 1000 end
end
-- 8. TTL
redis.call('EXPIRE', key, 21600)
return {code, tostring(dist), tostring(dur)}
```

Notas sobre o script:

- Ordem das checagens (`valkey.md`, C15): hash ausente → `seq` antigo → fase. Uma posição `pickup` atrasada com o hash já em `trip` devolve `-1` (não reinicializa nem zera `dist_m`).
- `d` em metros e `dt` em ms: `d/dt` (m/ms) × 3600 = km/h. Mantenha essa fórmula.
- `code` volta como inteiro RESP; `dist_m` e `dur_s` como **string** (Lua → RESP trunca números para inteiro). O parser Go deve aceitar `code` como inteiro **ou** string (`strconv`), e `dist_m`/`dur_s` como string → `float64`.
- Enquanto `hits >= readings` e o `*_acked` não for `1`, **toda** posição seguinte devolve `1`/`2` de novo. Esse é o mecanismo natural de retry do Update.
- Carregado via `valkeyx` (`SCRIPT LOAD` no start, `EVALSHA` com fallback para `EVAL` em `NOSCRIPT`). Com valkey-go, `valkey.NewLuaScript(src).Exec(ctx, client, keys, args)` já faz EVALSHA+fallback; use o helper da F02 se houver.

### Handler (`trip.go`)

```go
type TripHandler struct {
    vk      valkey.Client
    script  *valkey.Lua          // ou o tipo do helper valkeyx
    rides   RideStore            // Postgres
    updater RideUpdater          // Temporal
    cfg     TripConfig
    m       *tripMetrics
    log     *slog.Logger
}

func NewTripHandler(vk valkey.Client, rides RideStore, updater RideUpdater, cfg TripConfig, m *tripMetrics, log *slog.Logger) (*TripHandler, error)

// implementa location.TripHandler (B02)
func (h *TripHandler) HandleTrip(ctx context.Context, partition int32, items []events.LocationItem) error
```

`HandleTrip` processa os itens **sequencialmente, na ordem recebida** (nada de goroutines por item). A B02 já filtra `kind = driver` (C14); o teste de `kind` abaixo é só defensivo. Deve ser seguro para chamadas concorrentes de partições diferentes (sem estado mutável compartilhado além de métricas e clientes).

```text
HandleTrip(ctx, partition, items):
  for it in items:
     if it.Kind != "driver": rm_processor_trip_items_total{result="passenger_ignored"}++; continue
     if err = h.applyOne(ctx, it); err != nil: return err      # só erros transitórios de Valkey/Postgres
  return nil

applyOne(ctx, it):
  key = "trip:" + it.RideID
  res, err = runScript(ctx, key, it)              # erro de Valkey -> return err (B02 reprocessa o lote)
  if res.code == -2:
      done, err = h.initTrip(ctx, key, it)         # ver abaixo
      if err: return err
      if !done: return nil                         # item ignorado (corrida inválida / reentrega velha)
      res, err = runScript(ctx, key, it)
      if res.code == -2: log.Error("init não pegou"); metric init{result="failed"}; return nil
  metric rm_processor_trip_results_total{code}
  switch res.code:
    -1, 0: return nil
    1:  return h.confirm(ctx, it, "arrived", res)
    2:  return h.confirm(ctx, it, "complete", res)
```

`runScript` passa ARGV como strings: `seq` com `strconv.FormatInt`, floats com `strconv.FormatFloat(v, 'f', -1, 64)`, `phase`, e os 4 parâmetros de `TripConfig`.

### Inicialização (`code -2`)

Sem guarda extra de `seq` aqui: o script já checa `seq` antes da fase e devolve `-1` para posições atrasadas de fase anterior (C15).

```text
initTrip(ctx, key, it) (done bool, err error):
  cur = HGET key phase                                            # só para a métrica stateLost

  ride, err = rides.Load(ctx, it.RideID)
      SELECT driver_id, status, pickup_lat, pickup_lng, dest_lat, dest_lng FROM rides WHERE id = $1
  pgx.ErrNoRows      -> metric init{result="ride_not_found"}; return false, nil
  erro de conexão    -> return false, err                          # transitório
  ride.DriverID == nil ou != id do entity_id -> metric init{result="driver_mismatch"}; return false, nil
  ride.Status terminal (COMPLETED, CANCELLED, NO_SHOW, NO_DRIVER) -> metric init{result="ride_terminal"}; return false, nil

  target = (pickup_lat, pickup_lng) se it.Phase == "pickup" senão (dest_lat, dest_lng)
  stateLost = (cur.phase ausente) && it.Phase == "trip"           # hash sumiu no meio da viagem (Valkey reiniciou/expirou)
  DoMulti (exatamente a ação do código -2 em valkey.md):
    HSET key driver_id <id> phase <it.Phase> target_lat <..> target_lng <..>
             last_seq <it.Seq-1> dist_m 0 hits 0
             [trip_start_sim_ts_ms <it.SimTsMs>  se it.Phase == "trip"]
    HDEL key last_lat last_lng last_sim_ts_ms                     # a inicialização limpa last_* (C15): a 1ª posição da fase não soma distância
    EXPIRE key 21600
  NÃO apague arrived_acked / complete_acked.
  metric init{result="ok", phase}; if stateLost: rm_processor_trip_state_lost_total++
  return true, nil
```

Só existe um consumidor por partição e todas as posições de um motorista caem na mesma partição, então não há corrida entre o script e o `HSET` para o mesmo `trip:{ride_id}` (passageiros nunca chegam aqui, C14).

### Confirmação e Updates (`confirm`)

Segue a tabela "Resposta do Update" de `valkey.md` (C16):

| Resposta | Ação |
|---|---|
| sucesso, ou recusa `invalid_state` | `HSET *_acked 1` |
| workflow inexistente (`NotFound`) | `HSET *_acked 1` e log `warn` |
| recusa `too_far` | não marca; a próxima posição tenta de novo |
| modo `manual` | não envia nem marca |
| outro erro | retry com backoff (até 5 s) antes de commitar o offset |

```text
confirm(ctx, it, update, res):
  mode = GET ride:{ride_id}:mode      # ausente -> "auto"; erro de conexão -> return err
  if mode == "manual": metric updates{update, result="manual_skip"}; return nil   # não envia nem marca
  at = LatLng{it.Lat, it.Lng}
  attempt = 0
  loop:
     cctx = WithTimeout(ctx, updateTimeout)
     err = update == "arrived" ? updater.Arrived(cctx, rideID, at)
                               : updater.Complete(cctx, rideID, at, res.distM, res.durS)
     switch classify(err):
       ok:                 HSET trip:{id} <update>_acked 1 ; metric result="accepted"; return nil
       rejected invalid_state: HSET <update>_acked 1 ; metric result="rejected_invalid_state"; return nil
       not_found (workflow inexistente): HSET <update>_acked 1 ; log.Warn ; metric result="not_found"; return nil
       rejected too_far:   metric result="rejected_too_far"; log.Warn; return nil          # não marca; próxima leitura tenta de novo
       transient:
          if ctx.Err() != nil: return ctx.Err()          # shutdown: B02 não comita
          metric rm_processor_update_retries_total{update}++ ; sleep(backoff(attempt++))  # 200 ms ×2, máx. 5 s
          continue                                       # o offset da partição só é comitado depois
```

`HSET ... _acked` em erro de Valkey → `return err` (o lote é reprocessado; o script dará `-1`, mas o `code` volta na próxima posição porque `hits` continua ≥ `readings` e o acked não foi gravado).

### Cliente Temporal (`trip_updater.go`)

```go
// RideUpdater é a fronteira para testes (fake) e produção (Temporal).
type RideUpdater interface {
    Arrived(ctx context.Context, rideID string, at events.LatLng) error
    Complete(ctx context.Context, rideID string, at events.LatLng, distM, durS float64) error
}

var (
    ErrInvalidState = errors.New("invalid_state")
    ErrTooFar       = errors.New("too_far")
    ErrRideNotFound = errors.New("workflow_not_found")
)

type temporalUpdater struct{ c client.Client }
```

Implementação real (nomes de `internal/contracts/ride`, ex.: `ride.WorkflowID(id)`, `ride.UpdateArrived`, `ride.ArrivedInput`; use os que a F02 definiu):

| Update | `WorkflowID` | `UpdateName` | `UpdateID` | `Args` |
|---|---|---|---|---|
| arrived | `ride-{ride_id}` | `arrived` | `{ride_id}:arrived` | `ArrivedInput{At}` |
| complete | `ride-{ride_id}` | `complete` | `{ride_id}:complete` | `CompleteInput{At, DistM, DurS}` |

```go
h, err := u.c.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
    WorkflowID:   "ride-" + rideID,
    UpdateName:   "arrived",
    UpdateID:     rideID + ":arrived",
    Args:         []any{ride.ArrivedInput{At: at}},
    WaitForStage: client.WorkflowUpdateStageCompleted,
})
if err == nil { err = h.Get(ctx, nil) }
return mapErr(err)
```

- `WaitForStage: client.WorkflowUpdateStageCompleted` (`valkey.md`, `temporal.md`, C16): o `*_acked` só é gravado depois que o handler terminou (`arrived` → `MarkArrived`; `complete` → `ReleaseDriver` + `CompleteRide`; o `ChargePayment` roda depois, no corpo do workflow, C08, então não prende a partição). Trate a recusa do validator tanto no retorno de `UpdateWorkflow` quanto no de `h.Get(ctx, &result)`.
- `mapErr`: recusa do validator chega como erro cujo texto é **exatamente** o código (`temporal.md`): use `errors.As(err, &*temporal.ApplicationError)` e compare `Message()`/`Error()` com `invalid_state` e `too_far`; `*serviceerror.NotFound` (workflow inexistente) → `ErrRideNotFound`; workflow já encerrado também → `ErrRideNotFound` (o efeito é o mesmo: marcar e seguir); qualquer outro (Unavailable, DeadlineExceeded, ResourceExhausted, `context.DeadlineExceeded`) → transitório (erro original).
- Repetir com o mesmo `UpdateID` é seguro: o Temporal deduplica Updates pelo ID enquanto estiverem no histórico.

### Wiring em `cmd/processor/main.go`

Única linha alterada (C26):

```go
tripHandler, err := location.NewTripHandlerFromDeps(tripDeps) // B03:TRIP_HANDLER
```

`NewTripHandlerFromDeps` (em `trip.go`) faz tudo o que antes ficaria no `main`:

```go
tripCfg, err := LoadTripConfig()
pg := pgx.NewPool(ctx, d.Common.PGDSN)                     // helper F02
tc := temporalx.Dial(ctx, d.Common, d.Log)                 // helper F02 (namespace TEMPORAL_NAMESPACE)
d.Admin.AddCheck(httpx.Check{Name: "postgres", ...}); d.Admin.AddCheck(httpx.Check{Name: "temporal", ...})
h, err := NewTripHandler(d.Valkey, NewPGRideStore(pg), NewTemporalUpdater(tc), tripCfg, newTripMetrics(d.Registerer), d.Log)
// h.Close() fecha tc e pg; chamado pelo Processor.Run (B02) depois do commit final
```

## Métricas e logs

Label `service="processor"`.

| Métrica | Tipo | Labels | Significado |
|---|---|---|---|
| `rm_processor_trip_items_total` | counter | `result` = `applied` \| `passenger_ignored` | itens recebidos pelo handler |
| `rm_processor_trip_results_total` | counter | `code` = `-2` \| `-1` \| `0` \| `1` \| `2` | resultados do script |
| `rm_processor_trip_init_total` | counter | `result` = `ok` \| `ride_not_found` \| `driver_mismatch` \| `ride_terminal` \| `failed`, `phase` | inicializações do hash |
| `rm_processor_trip_state_lost_total` | counter | — | hash ausente com `phase=trip` (distância parcial perdida; `architecture.md`) |
| `rm_processor_updates_total` | counter | `update` = `arrived` \| `complete`, `result` = `accepted` \| `rejected_invalid_state` \| `rejected_too_far` \| `not_found` \| `manual_skip` | Updates enviados |
| `rm_processor_update_retries_total` | counter | `update` | retries transitórios |
| `rm_processor_update_duration_seconds` | histogram | `update` | latência de cada chamada |
| `rm_processor_trip_script_duration_seconds` | histogram | — | latência do EVALSHA |

Logs: `info` em cada Update aceito com `ride_id`, `driver_id`, `update`, `dist_m`, `dur_s`; `warn` em `too_far`, `not_found`, `driver_mismatch`, `state_lost`; `warn` em cada retry transitório (rate-limited). Use o `trace_id` do header `traceparent` do registro se a B02 propagar o contexto; caso contrário, crie um span `processor.trip.update` por Update.

## Critérios de aceite

- [ ] Script em `internal/platform/valkeyx/scripts/apply_trip_position.lua`, carregado no start, chamado por EVALSHA com fallback.
- [ ] Teste de integração (`valkey/valkey:8.0`): para 200 pares de pontos aleatórios na bbox do Rio, a distância somada pelo Lua (duas posições, fase `trip`) difere de `geo.Haversine` (`internal/geo`) em menos de 0,01 m.
- [ ] Duplicata: reaplicar o mesmo `seq` devolve `-1` e não muda `dist_m`, `hits` nem `last_*`.
- [ ] Fora de ordem: `seq` 5 depois de 6 devolve `-1`.
- [ ] Ordem das checagens (C15): hash ausente → `-2`; com hash em `trip` e `last_seq=10`, uma posição `phase=pickup, seq=8` devolve `-1` (pelo `seq`) e uma `phase=pickup, seq=11` também devolve `-1` (fase anterior), sem reinicializar, `dist_m` preservado; com hash em `pickup`, `phase=trip, seq=11` devolve `-2`.
- [ ] Inicialização (`-2`) apaga `last_lat`, `last_lng`, `last_sim_ts_ms` (C15): a primeira posição depois do init não soma distância.
- [ ] Fase `pickup` não acumula distância; fase `trip` acumula.
- [ ] `TIME_WARP`: posições a 222 m de distância com `sim_ts_ms` separados por 20 000 ms (40 km/h simulados, como em `TIME_WARP=10`) são somadas; o mesmo salto com `sim_ts_ms` separados por 2 000 ms (≈ 400 km/h) é descartado (> 150); `dt <= 0` é descartado.
- [ ] Geofence: `GEOFENCE_READINGS=2` → primeira leitura dentro do raio com velocidade < 5 dá `0`, a segunda dá `1` (pickup) ou `2` (trip); uma leitura fora do raio **ou** com velocidade ≥ 5 entre elas zera `hits`; depois de `arrived_acked=1`, novas leituras dão `0`.
- [ ] `code 2` devolve `dur_s = (sim_ts_ms - trip_start_sim_ts_ms)/1000` e o `dist_m` acumulado.
- [ ] Init (Postgres `postgres:16` com o schema de `database.md` aplicado no teste): hash ausente → carrega a corrida, alvo = embarque em `pickup` e destino em `trip`, `last_seq = seq-1`, `trip_start_sim_ts_ms` só em `trip`; corrida inexistente, de outro motorista ou terminal → item ignorado, sem hash criado; transição `pickup → trip` preserva `arrived_acked`.
- [ ] Com `RideUpdater` falso, cada linha da tabela de `valkey.md` (C16): modo `auto` → `Arrived` chamado com a posição atual; sucesso ou `ErrInvalidState` → `arrived_acked=1`; `ErrRideNotFound` → `arrived_acked=1` e log `warn`; `ErrTooFar` → não marca; `ride:{id}:mode = manual` → nenhuma chamada e nada marcado; erro transitório 2× seguido de sucesso → 3 chamadas, backoff ≤ 5 s e acked marcado; erro transitório persistente → continua tentando sem marcar e sem retornar até o `ctx` ser cancelado, quando retorna erro (B02 não comita).
- [ ] Passageiros com `ride_id` que cheguem ao handler (defensivo; a B02 já filtra, C14) são ignorados (nenhuma escrita em `trip:*`).
- [ ] O `main.go` difere do da B02 só na linha `// B03:TRIP_HANDLER` (C26).
- [ ] Teste com Temporal real (`temporalio/temporal`, `server start-dev` via testcontainers) e um workflow stub registrado no teste com Updates `arrived`/`complete` e validators que recusam com `invalid_state`/`too_far`: o `temporalUpdater` envia com `UpdateID` `{ride_id}:arrived` e `WaitForStage: Completed` (só retorna depois que o handler do stub termina), chamar duas vezes resulta em um só Update aplicado, e as recusas são mapeadas para `ErrInvalidState`/`ErrTooFar`; workflow inexistente → `ErrRideNotFound`.
- [ ] Teste ponta a ponta no pacote (Redpanda + Valkey + Postgres + fake updater): produzir uma sequência de posições `pickup` chegando ao embarque e depois `trip` até o destino → exatamente um `Arrived` e um `Complete`, com `DistM` ≈ soma dos trechos e `DurS` correto.
- [ ] Métricas da tabela expostas; `go test`, `go test -tags integration` e lint passam.

## Como testar

```bash
go test ./internal/location/...
go test -tags integration ./internal/location/... -run Trip
make lint

# manual: suba o processor (B02) com Postgres/Temporal; crie uma corrida (B08/B04) e produza posições
valkey-cli HGETALL trip:<ride_id>
valkey-cli SET ride:<ride_id>:mode manual
curl -s localhost:9090/metrics | grep -E 'rm_processor_(trip|update)'
```

## Armadilhas

- **Passageiro no mesmo hash.** O passageiro em `trip` também traz `ride_id`; aplicar as posições dele em `trip:{ride_id}` misturaria `seq` de duas entidades e dobraria a distância. A B02 só entrega `kind = driver` (C14); mantenha o filtro defensivo.
- **Fase antes de `seq` no script.** Checar a fase antes do `seq` faria uma reentrega antiga (`pickup`) depois que a viagem começou devolver `-2`, reiniciar o hash e zerar `dist_m`. A ordem do contrato (hash → `seq` → fase, com `pickup` sobre hash `trip` = `-1`) evita isso (C15).
- **Números em Lua → RESP.** `return {code, dist}` com `dist` número vira inteiro truncado. Use `tostring`.
- **`HMGET` em Lua devolve `false`** (não `nil`) para campo ausente; `tonumber(false)` é `nil`, por isso os `or 0`.
- **`WaitForStage`.** O contrato exige `Completed` (C16). A partição espera as activities do handler (`MarkArrived`, ou `ReleaseDriver` + `CompleteRide`), mas não o `ChargePayment`, que roda depois da resposta (C08).
- **Devolver erro ao B02 depois de o script já ter aplicado a posição**: o reprocessamento dará `-1` e não reenviará o Update. Retries de Update são inline (antes de retornar), não via reprocessamento do lote. O próprio `hits >= readings` reenvia na próxima posição.
- **Marcar acked em `too_far`.** Não marque: o validator usa tolerância de 100 m e a geofence 50 m; `too_far` indica alvo divergente, não "já passou".
- **Relógio real na duração.** Duração e velocidade usam `sim_ts_ms`, nunca `sent_at_ms` nem `time.Now()`.
- **Floats em ARGV.** `fmt.Sprint(float)` pode gerar notação científica; use `strconv.FormatFloat(v, 'f', -1, 64)`.
- **Temporal fora**: o retry transitório segura a partição (o offset não é comitado, C16); o lag cresce e o KEDA vê. Sempre respeite `ctx` no backoff para o shutdown terminar em 20 s.

## Notas do implementador

