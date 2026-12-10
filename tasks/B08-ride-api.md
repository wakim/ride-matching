---
id: B08
title: Ride API
track: backend
status: todo
assignee: ""
depends_on: [F02]
contracts: [http-api.md, temporal.md, database.md, valkey.md, config.md, events.md]
---

## Contexto

A Ride API é a porta de **comandos** do sistema (ADR-01): o painel (e, em teoria, apps reais) pede corridas, aceita/recusa ofertas em nome do motorista (ADR-08), marca chegada/início/fim no modo manual, cancela e troca o modo da corrida (Update `set-mode`). Cada comando vira um start de `RideWorkflow` ou um Update síncrono no Temporal; a resposta HTTP reflete o resultado do handler do workflow. Ela também serve o **snapshot** de leitura (`GET /v1/rides?status=active`) que o painel e o simulador usam ao (re)conectar, e emite tokens de dev.

Esta tarefa roda em paralelo com o workflow (B04): os testes usam um cliente Temporal falso e, na integração, um workflow falso registrado com o mesmo nome e os mesmos Updates.

## Objetivo

Entregar `cmd/rideapi` + `internal/rideapi` implementando exatamente as rotas de `http-api.md#ride-api`, com `ride_id = UUIDv5(RIDE_ID_NAMESPACE, Idempotency-Key)`, start idempotente, Updates com os UpdateIDs de `temporal.md`, mapeamento de recusas de validator para `409 <código>`, autorização por token de dev e snapshot consistente.

## Escopo

**Dentro**
- Servidor HTTP em `HTTP_ADDR` (`:8080`), admin em `ADMIN_ADDR` (`:9090`).
- Rotas `/v1/rides…`, `/v1/offers…`, `/v1/dev/token`.
- Leitura em Postgres (snapshot, ride view, oferta, autorização) e Valkey (`GEOPOS`, `trip:{ride_id}`). **Nenhuma escrita** em Postgres ou Valkey: `rides.mode` e `ride:{ride_id}:mode` são gravados pela activity `SetMode` do worker, acionada pelo Update `set-mode` (CHANGES.md C11).
- Testes de unidade (fakes) e de integração (Postgres, Valkey, Temporal dev server).

**Fora**
- Workflow (B04), activities (B05/B06).
- Deploy (I06). Gateway/WebSocket (B10).

## Arquivos

Somente `cmd/rideapi/**` e `internal/rideapi/**`:

| Arquivo | Conteúdo |
|---|---|
| `cmd/rideapi/main.go` | config, dependências, servidores, shutdown |
| `internal/rideapi/server.go` | `Server`, `New(deps)`, `Handler()` (mux com as rotas), middleware de métricas/log/trace |
| `internal/rideapi/auth.go` | middleware JWT (devauth), `requireRole` |
| `internal/rideapi/rides.go` | `POST /v1/rides`, `GET /v1/rides`, `GET /v1/rides/{id}`, `PUT /v1/rides/{id}/mode` |
| `internal/rideapi/commands.go` | `arrived`, `start`, `complete`, `cancel` |
| `internal/rideapi/offers.go` | `accept`, `reject` |
| `internal/rideapi/devtoken.go` | `POST /v1/dev/token` |
| `internal/rideapi/temporal.go` | interface `Temporal` + adaptador do SDK + classificação de erros |
| `internal/rideapi/store.go` | interface `Store` + implementação Postgres |
| `internal/rideapi/geo.go` | interface `Positions` + implementação Valkey |
| `internal/rideapi/timing.go` | montagem de `ride.Timing` a partir do ambiente |
| `internal/rideapi/errors.go` | `writeError(w, status, code, msg)` |
| `internal/rideapi/metrics.go` | métricas |
| `internal/rideapi/*_test.go` | testes |

## Especificação

### 1. Dependências (interfaces para teste)

```go
type Temporal interface {
    // alreadyStarted=true quando o SDK devolve WorkflowExecutionAlreadyStarted.
    StartRide(ctx context.Context, in ride.RideInput) (alreadyStarted bool, err error)
    // Envia o Update e espera o resultado (WaitForStage = Completed); decodifica em out.
    Update(ctx context.Context, rideID, name, updateID string, arg, out any) error
}

type Store interface {
    PassengerExists(ctx context.Context, id int) (bool, error)
    GetRide(ctx context.Context, id uuid.UUID) (RideRow, error)                  // ErrNotFound
    GetOffer(ctx context.Context, offerID string) (OfferRow, error)              // ErrNotFound
    Snapshot(ctx context.Context) (api.Snapshot, error)
}

type Positions interface {
    DriverPos(ctx context.Context, driverID int) (ride.LatLng, bool, error)     // GEOPOS drivers:all
    TripProgress(ctx context.Context, rideID string) (TripProgress, bool, error) // HGETALL trip:{ride_id}
}
```

Adaptador do SDK (`temporal.go`):

```go
func (t *sdkTemporal) StartRide(ctx context.Context, in ride.RideInput) (bool, error) {
    _, err := t.c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
        ID:                       "ride-" + in.RideID,
        TaskQueue:                ride.TaskQueue,                                    // "ride"
        WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
        WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_FAIL,
    }, ride.WorkflowType, in)                                                      // "RideWorkflow"
    var already *serviceerror.WorkflowExecutionAlreadyStarted
    if errors.As(err, &already) { return true, nil }
    return false, err
}

func (t *sdkTemporal) Update(ctx context.Context, rideID, name, updateID string, arg, out any) error {
    h, err := t.c.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
        WorkflowID: "ride-" + rideID, UpdateID: updateID, UpdateName: name,
        Args: []any{arg}, WaitForStage: client.WorkflowUpdateStageCompleted,
    })
    if err != nil { return classify(err) }
    return classify(h.Get(ctx, out))
}
```

`classify` devolve um destes erros tipados:

| Situação | Erro | Como detectar |
|---|---|---|
| Recusa do validator ou erro do handler com mensagem = código conhecido (`offer_not_current`, `invalid_state`, `too_far`) | `RejectedError{Code}` | `errors.As(err, &*temporal.ApplicationError)` e `appErr.Message()` ∈ códigos (use `Message()`, não `Error()`, que pode ter prefixos) |
| Workflow inexistente ou já fechado | `ErrWorkflowGone` | `*serviceerror.NotFound` ou mensagem "workflow execution already completed" |
| Prazo estourado | `ErrTimeout` | `context.DeadlineExceeded` |
| Resto | erro genérico | — |

Cada Update usa `ctx` com timeout de 30 s.

### 2. Autenticação e autorização

- Header `Authorization: Bearer <jwt>`, validado com `devauth` (HS256, `DEV_JWT_SECRET`). Claims: `role` (`ops`|`driver`|`passenger`), `driver_id`, `passenger_id`, `exp`.
- Sem header/token inválido/expirado → `401 {"error":"unauthorized"}`. Papel não permitido para a rota → `403 {"error":"forbidden"}`. Ambos são erros genéricos do contrato (`http-api.md`, CHANGES.md C19).
- Temporal, Postgres ou Valkey indisponível → `503 {"error":"dependency_unavailable"}` (C19) em qualquer rota.
- Regras por rota (tabela de `http-api.md`):

| Rota | Permitido |
|---|---|
| `POST /v1/rides` | `ops`; `passenger` só se `body.passenger_id == token.passenger_id` (senão 403 `forbidden`) |
| `GET /v1/rides`, `GET /v1/rides/{id}`, `PUT /v1/rides/{id}/mode` | `ops` |
| `POST /v1/offers/{offer_id}/accept|reject` | `driver` com `token.driver_id == offers.driver_id` (senão 403 `not_your_offer`) |
| `POST /v1/rides/{id}/arrived|start|complete` | `ops`, ou `driver` com `token.driver_id == rides.driver_id` (senão 403 `forbidden`) |
| `POST /v1/rides/{id}/cancel` | `ops`, ou `passenger` com `token.passenger_id == rides.passenger_id` |
| `POST /v1/dev/token` | sem auth, só se `DEV_MODE=true` |

### 3. Rotas

Mux do Go 1.22+ (`mux.HandleFunc("POST /v1/rides", …)`, `r.PathValue("id")`). Erros sempre `{"error":"<codigo>","message":"<texto>"}`. Tipos de request/response de `internal/contracts/api`.

#### `POST /v1/rides`

Ordem de validação:
1. auth (ops/passenger).
2. `Idempotency-Key` ausente ou vazio → `400 missing_idempotency_key`.
3. Corpo `{passenger_id, pickup:LatLng, dest:LatLng}`: JSON inválido, `passenger_id < 1`, coordenadas ausentes/NaN → `400 invalid_body`.
4. `pickup` ou `dest` fora da bounding box do Rio (`minLng -43.80, minLat -23.08, maxLng -43.09, maxLat -22.74`) → `422 outside_area`.
5. `Store.PassengerExists` falso → `400 invalid_body` ("unknown passenger").
6. `rideID := uuid.NewSHA1(RIDE_ID_NAMESPACE, []byte(idempotencyKey))` (UUIDv5; namespace default `6f1c1f7e-3f1e-4f3a-9f5e-2b7f0c1d2e3a`).
7. `Temporal.StartRide(ctx, ride.RideInput{RideID, PassengerID, Pickup, Dest, Timing})`.
   - novo → `201 {"ride_id": "…"}`;
   - `alreadyStarted` → `200 {"ride_id": "…"}` (mesma chave → mesmo `ride_id`; o corpo da 2ª requisição é ignorado);
   - erro → `503 {"error":"dependency_unavailable"}`.

`Timing` (`timing.go`, calculado uma vez no start):

```go
warp := time.Duration(TIME_WARP)                      // inteiro ≥ 1
ride.Timing{
    OfferTimeout: time.Duration(OFFER_TIMEOUT_S) * time.Second / warp,   // 10 s
    MaxRounds:    MAX_ROUNDS,                                            // 5
    SearchRadiiM: parse(SEARCH_RADII_M),                                 // 1000,2000,3000,5000,8000
    ArrivalWait:  time.Duration(ARRIVAL_WAIT_S) * time.Second / warp,    // 300 s
    ArrivalTolM:  100,
    RoundBackoff: 3 * time.Second / warp,                                // C09
}
```

Config inválida (`TIME_WARP < 1`, lista de raios vazia ou não numérica) → o processo não sobe.

#### `GET /v1/rides?status=active`

- Só `status=active` é suportado; outro valor ou ausente → `400 invalid_query` (erro genérico do contrato, C19).
- `Store.Snapshot`: **uma transação** `REPEATABLE READ READ ONLY` com as três consultas de `database.md`:
  ```sql
  SELECT id, passenger_id, status, mode, driver_id, pickup_lat, pickup_lng, dest_lat, dest_lng,
         dist_m, fare_cents, version, created_at, updated_at
    FROM rides WHERE status NOT IN ('COMPLETED','CANCELLED','NO_SHOW','NO_DRIVER');
  SELECT id, ride_id, driver_id, round, expires_at
    FROM offers WHERE status = 'PENDING' AND expires_at > now();
  SELECT id, status FROM drivers WHERE status <> 'AVAILABLE';
  ```
- `as_of_ms` = relógio real **antes** da primeira consulta.
- Resposta `200 Snapshot{as_of_ms, rides:[RideView], offers:[OfferView], drivers:[{id,status}]}`; listas vazias como `[]`, nunca `null`.

#### `GET /v1/rides/{id}`

`id` não é UUID ou não existe → `404 not_found`. Senão `200 RideView` (`dist_m`/`fare_cents`/`driver_id` **omitidos** quando nulos, `omitempty`, C12; `pickup`/`dest` como `LatLng`). O mesmo vale para os `RideView` do snapshot.

#### `POST /v1/offers/{offer_id}/accept` e `/reject`

1. auth `driver`.
2. `offer_id` no formato `<uuid>:<int>`; senão `404 not_found`.
3. `Store.GetOffer` → `404 not_found` se não existe.
4. `token.driver_id != offer.driver_id` → `403 not_your_offer`.
5. `Temporal.Update(ctx, offer.RideID, "answer-offer", offerID, ride.AnswerOfferInput{OfferID, DriverID: token.driver_id, Accepted: true|false}, &res)`.
   - accept: `res.Status == "ASSIGNED"` → `200 {"status":"ASSIGNED","ride_id":"…"}`; `"LOST"` → `409 offer_lost`.
   - reject: `"REJECTED"` → `200 {"status":"REJECTED"}`.
   - `RejectedError{offer_not_current}` → `409 offer_not_current`.
   - `ErrWorkflowGone` → `409 offer_not_current` (a corrida já terminou).
   - outro → `503 dependency_unavailable`.

UpdateID = `offer_id` (o Temporal deduplica cliques repetidos: a 2ª chamada recebe o mesmo resultado).

#### `POST /v1/rides/{id}/arrived` (manual ou forçado)

1. auth (ops ou driver da corrida); `Store.GetRide` → `404 not_found`.
2. `rides.driver_id` nulo → `409 invalid_state`.
3. `Positions.DriverPos(driver_id)` (`GEOPOS drivers:all <driver_id>`; resposta em **lng, lat**) → sem posição → `409 no_position`.
4. `Update(…, "arrived", rideID+":arrived", ride.ArrivedInput{At: pos}, &res)` → `200 {"status":"ARRIVED"}`; recusa → `409 invalid_state` / `409 too_far`; `ErrWorkflowGone` → `409 invalid_state`.

UpdateID `{ride_id}:arrived` é o mesmo que o Processor usa no modo `auto`: se o Processor já enviou, a API recebe o resultado já existente.

#### `POST /v1/rides/{id}/start`

auth (ops ou driver da corrida); `Update(…, "start", rideID+":start", struct{}{}, &res)` → `200 {"status":"IN_PROGRESS"}`; recusa → `409 invalid_state`.

#### `POST /v1/rides/{id}/complete`

1. auth (ops ou driver da corrida); corrida existente; `driver_id` não nulo, senão `409 invalid_state`.
2. Posição: `DriverPos` → ausente → `409 no_position`.
3. Progresso: `HGETALL trip:{ride_id}` →
   - se existe e `phase == "trip"`: `DistM = dist_m`; `DurS = (last_sim_ts_ms − trip_start_sim_ts_ms) / 1000` (0 se algum campo faltar ou der negativo);
   - senão (Valkey reiniciou, hash expirou): **fallback** do contrato (CHANGES.md C17): `DistM = geo.Haversine(pickup, dest)`, `DurS = (agora − rides.updated_at) × TIME_WARP` em segundos (`updated_at` da corrida em `IN_PROGRESS`; 0 se negativo), log `WARN` e `rm_rideapi_trip_fallback_total` +1.
4. `Update(…, "complete", rideID+":complete", ride.CompleteInput{At, DistM, DurS}, &res)` → `200 {"status":"COMPLETED","fare_cents":N}`; recusa → `409 invalid_state` / `409 too_far`.

#### `POST /v1/rides/{id}/cancel`

Corpo opcional `{reason}` (vazio → `"user"`; JSON inválido → `400 invalid_body`). `Update(…, "cancel", rideID+":cancel", ride.CancelInput{Reason}, &res)` → `200 {"status":"CANCELLED"}`; recusa → `409 invalid_state`; `ErrWorkflowGone` → `409 invalid_state`.

#### `PUT /v1/rides/{id}/mode`

Contrato: CHANGES.md C11, `temporal.md` (Update `set-mode`). A Ride API **não** escreve em `rides` nem no Valkey.

1. auth ops. Corpo `{mode}` com `auto` ou `manual`; senão `400 invalid_body`.
2. `Store.GetRide` → `404 not_found` se não existe.
3. `Update(…, "set-mode", rideID+":mode:"+strconv.Itoa(ride.Version), ride.SetModeUpdateInput{Mode}, &res)`. O `{n}` do UpdateID é contador do chamador; aqui usamos `rides.version` lido no passo 2: cliques repetidos antes de o modo mudar deduplicam no Temporal, e cada `RideModeChanged` incrementa a versão, liberando o próximo `n`. (Dois `PUT` concorrentes com modos diferentes na mesma versão: o segundo recebe o resultado do primeiro; aceitável, o painel reflete o modo pelo evento.)
4. Sucesso → `204`. Recusa `invalid_state` (corrida terminal) → `409 invalid_state`; `ErrWorkflowGone` → `409 invalid_state`; outro → `503 dependency_unavailable`.
5. Quem grava `rides.mode`, `ride:{ride_id}:mode` e emite `RideModeChanged` é a activity `SetMode` (B06).

#### `POST /v1/dev/token`

- Registrada **só** com `DEV_MODE=true` (senão 404). Sem auth.
- Corpo `{"role":"driver","id":42}` | `{"role":"passenger","id":7}` | `{"role":"ops"}`. Role inválida, `id < 1` para driver/passenger → `400 invalid_body`.
- `devauth` emite HS256 com `exp = now + 12h` e o claim `driver_id`/`passenger_id` conforme o papel → `200 {"token":"…"}`.

### 4. Métricas, traces, logs

- Middleware em toda rota: label `route` = padrão do mux (ex.: `POST /v1/offers/{offer_id}/accept`), nunca o path cru.
- Traces: propagação W3C de entrada (`otelhttp`) e o interceptor OTel do cliente Temporal (`temporalx`) liga a requisição ao workflow.

## Métricas e logs

| Métrica | Tipo | Labels |
|---|---|---|
| `rm_rideapi_requests_total` | counter | `route`, `code` (status HTTP) |
| `rm_rideapi_request_seconds` | histogram | `route` |
| `rm_rideapi_workflow_starts_total` | counter | `result` = `started`, `already_started`, `error` |
| `rm_rideapi_updates_total` | counter | `update` (`answer-offer`, `arrived`, `start`, `complete`, `cancel`, `set-mode`), `result` = `ok`, `rejected`, `gone`, `error` |
| `rm_rideapi_trip_fallback_total` | counter | — |

Todas com `service="rideapi"`. Logs JSON por requisição: `route`, `code`, `duration_ms`, `trace_id`, e `ride_id`/`driver_id`/`offer_id` quando houver; `WARN` em recusas de validator com o código.

## Critérios de aceite

- [ ] Todas as rotas da tabela de `http-api.md#ride-api` com corpos, códigos de sucesso e códigos de erro exatos.
- [ ] `ride_id = UUIDv5(RIDE_ID_NAMESPACE, Idempotency-Key)`; mesma chave → mesmo `ride_id` com `200`; `WorkflowID = ride-{ride_id}`, `REJECT_DUPLICATE`, conflito `FAIL`, task queue `ride`.
- [ ] `Timing` montado do ambiente e dividido por `TIME_WARP`, inclusive `RoundBackoff = 3 s / TIME_WARP`.
- [ ] UpdateIDs exatos: `offer_id`, `{ride_id}:arrived`, `{ride_id}:start`, `{ride_id}:complete`, `{ride_id}:cancel`, `{ride_id}:mode:{n}`.
- [ ] `PUT /mode` só envia o Update `set-mode`; nenhuma escrita em Postgres ou Valkey em toda a API (C11).
- [ ] Erros genéricos `401 unauthorized`, `403 forbidden`, `400 invalid_query`, `503 dependency_unavailable`; campos opcionais omitidos (C12, C19).
- [ ] Recusas de validator viram `409` com o código da recusa; `LOST` vira `409 offer_lost`.
- [ ] `token.driver_id` conferido contra a oferta (`403 not_your_offer`) e contra a corrida.
- [ ] `arrived`/`complete` anexam `GEOPOS` (`409 no_position` sem posição) e `trip:{ride_id}` com o fallback haversine + `updated_at` × `TIME_WARP` (C17).
- [ ] Snapshot numa transação `REPEATABLE READ`, `as_of_ms` antes das consultas.
- [ ] `/v1/dev/token` só com `DEV_MODE=true`.
- [ ] `/healthz`, `/readyz` (Postgres, Valkey, Temporal `CheckHealth`), `/metrics` no admin; shutdown gracioso ≤ 20 s.
- [ ] Testes de unidade e de integração passando.

## Como testar

```bash
go test ./internal/rideapi/... ./cmd/rideapi/... -race -count=1
go test -tags integration ./internal/rideapi/... -race -count=1
make lint
```

Unidade (`httptest` + fakes de `Temporal`, `Store`, `Positions`; tokens emitidos com `devauth` e um segredo de teste):

1. `POST /v1/rides`: sem chave → 400 `missing_idempotency_key`; corpo ruim → 400 `invalid_body`; fora do Rio → 422 `outside_area`; ok → 201 e o fake recebeu `RideID == uuid.NewSHA1(ns, key)` e `Timing` com `TIME_WARP=10` → `OfferTimeout = 1s`, `ArrivalWait = 30s`, `RoundBackoff = 300ms`; fake devolve erro → 503 `dependency_unavailable`; fake devolve `alreadyStarted` → 200 com o mesmo `ride_id`; passageiro com `passenger_id` de outro → 403.
2. Accept: oferta de outro motorista → 403 `not_your_offer`; oferta inexistente → 404; fake devolve `ASSIGNED` → 200 com `ride_id`; `LOST` → 409 `offer_lost`; `RejectedError{offer_not_current}` → 409 `offer_not_current`; UpdateID enviado = `offer_id`; `Accepted=true`.
3. Reject → 200 `REJECTED`, `Accepted=false`.
4. Arrived: sem posição → 409 `no_position`; com posição → o fake recebe `At` com lat/lng **na ordem certa**; recusa `too_far` → 409 `too_far`; UpdateID `{id}:arrived`.
5. Complete: com `trip:{id}` (`dist_m=5000`, `trip_start_sim_ts_ms=1000`, `last_sim_ts_ms=601000`) → `DistM=5000`, `DurS=600`; sem hash, `TIME_WARP=10` e `updated_at` = agora − 60 s (relógio falso) → `DistM = haversine(pickup, dest)`, `DurS = 600`, métrica incrementada; sem posição → 409 `no_position`; resposta inclui `fare_cents`.
6. Cancel: sem corpo → `Reason="user"`; recusa → 409 `invalid_state`; passageiro de outra corrida → 403.
7. Mode: inválido → 400; corrida inexistente → 404; ok → 204 e o fake `Temporal` recebeu `Update("set-mode", UpdateID "<id>:mode:<version>", {Mode})`; recusa `invalid_state` → 409; `Store`/`Positions` não têm métodos de escrita.
8. Dev token: `DEV_MODE=false` → 404; `{"role":"driver","id":42}` → token válido com `driver_id=42` e `exp` ≈ 12 h.
9. Auth: sem token → 401 `unauthorized`; `driver` em rota `ops` → 403 `forbidden`; `GET /v1/rides?status=x` → 400 `invalid_query`; `GET /v1/rides/{id}` de corrida sem motorista → JSON sem as chaves `driver_id`, `dist_m`, `fare_cents` (C12).
10. Métricas: `rm_rideapi_requests_total{route="POST /v1/rides",code="201"}` incrementa.

Integração (testcontainers: `postgres:16`, `valkey/valkey:8.0`, `temporalio/temporal` com `server start-dev`; schema de `db/migrations` se existir, senão cópia do schema de `database.md`):

11. **Workflow falso**: o teste sobe um worker na task queue `ride` com um workflow registrado como `RideWorkflow` que implementa os 6 Updates com validators simples (`set-mode` guarda o modo; `answer-offer` aceita só a oferta `"<ride>:1"` (seq 1) e conta execuções do handler numa variável exposta por uma Query de teste).
12. `POST /v1/rides` duas vezes com a mesma chave → 201 e 200, mesmo `ride_id`, uma única execução `ride-{ride_id}`.
13. Accept duas vezes (mesmo `offer_id`) → as duas 200 `ASSIGNED`, handler executado **uma** vez (deduplicação por UpdateID). Oferta errada → 409 `offer_not_current` vindo do validator real do Temporal.
14. Snapshot com dados reais: corrida ativa, oferta `PENDING` válida, oferta vencida (não aparece), motorista `ON_TRIP`; corrida `COMPLETED` não aparece.
15. Arrived/complete manuais lendo `GEOADD drivers:all` e `HSET trip:{id}` reais.
16. `PUT /mode` duas vezes com o mesmo `rides.version` → um único handler `set-mode` executado; `rides.mode` e `ride:{id}:mode` não são alterados pela API.

## Armadilhas

- `GEOPOS` devolve **[lng, lat]**; inverter manda o carro para o oceano e o validator responde `too_far`.
- `uuid.NewSHA1` = UUIDv5; não use `NewMD5` (v3) nem `NewRandom`.
- `WorkflowExecutionAlreadyStarted` é sucesso (`200`), não erro.
- Use `ApplicationError.Message()` para o código da recusa; `Error()` pode incluir tipo/causa.
- Não consulte o workflow (Query) para autorizar: autorização vem do Postgres (`offers.driver_id`, `rides.driver_id`); a validação de estado é do validator.
- Não fazer o snapshot em consultas soltas (sem transação): rides e offers podem ficar incoerentes entre si.
- Timeout do Update (30 s) maior que o pior caso normal de `ConfirmRide`. A pausa de debug (C05) só segura o `ReserveDriver`, não o accept; um timeout aqui volta `503 dependency_unavailable` e pode já ter sido aplicado (o painel recebe `DriverAssigned` pelo Gateway).
- Não escrever `rides.mode` nem `ride:{id}:mode`: é a activity `SetMode` (C11).
- Não ler `LOCK_TTL_MS`/`DRIVER_STALE_S` aqui (são do worker); ler `OFFER_TIMEOUT_S`, `MAX_ROUNDS`, `SEARCH_RADII_M`, `ARRIVAL_WAIT_S`, `TIME_WARP`, `RIDE_ID_NAMESPACE`.
- `route` nas métricas é o padrão, não o path (cardinalidade).

## Notas do implementador

