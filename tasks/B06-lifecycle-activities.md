---
id: B06
title: "Activities de ciclo: chegada, início, fim, tarifa, pagamento, cancelamento"
track: backend
status: todo
assignee: ""
depends_on: [F02]
contracts: [temporal.md, database.md, valkey.md, events.md]
---

## Contexto

Depois que o `RideWorkflow` (B04) confirma um motorista, a corrida percorre `ASSIGNED → ARRIVED → IN_PROGRESS → COMPLETED`, ou termina em `CANCELLED` / `NO_SHOW`. Cada passo é uma activity idempotente que grava no Postgres e emite um evento na outbox (o Relay publica em `ride-events`, que o simulador e o painel consomem). Esta tarefa implementa essas activities, a fórmula da tarifa, o pagamento mock e a activity `SetMode` (o modo da corrida passa pelo workflow; CHANGES.md C11).

B05 (matching) e B06 trabalham **no mesmo pacote** `internal/ride/activities`, em arquivos distintos, em paralelo. A B06 usa o núcleo compartilhado `repo.go`, que pertence à B05 (regra abaixo, idêntica na B05).

## Objetivo

Entregar `MarkArrived`, `MarkStarted`, `ReleaseDriver`, `CompleteRide`, `ChargePayment`, `CancelRide`, `MarkNoShow` e `SetMode` como métodos de `*Activities`, idempotentes, com transição de status condicionada, `rides.version` + outbox na mesma transação e release do motorista condicionado pelo fence; mais a função pura `Fare`.

## Escopo

**Dentro**
- `internal/ride/activities/lifecycle*.go`: as 8 activities, `Fare`, testes.

**Fora**
- `repo.go` (núcleo compartilhado), activities de matching, portão de pausa (só no `ReserveDriver`, C05): B05.
- Workflow e ordem das chamadas (B04); registro no worker (B07).
- Pagamento real (é mock: uma linha em `payments`).

## Arquivos

Somente `internal/ride/activities/lifecycle*`:

| Arquivo | Conteúdo |
|---|---|
| `lifecycle.go` | `MarkArrived`, `MarkStarted`, `MarkNoShow`, `CancelRide`, helper `transition` |
| `lifecycle_release.go` | `ReleaseDriver` |
| `lifecycle_complete.go` | `CompleteRide`, `ChargePayment` |
| `lifecycle_fare.go` | `func Fare(distM, durS float64) int` |
| `lifecycle_mode.go` | `SetMode` |
| `lifecycle_fare_test.go` | unidade |
| `lifecycle_testenv_integration_test.go` | containers + schema + fixtures (prefixo `lc`) |
| `lifecycle_integration_test.go` | integração |

Acréscimos mínimos em `go.mod`/`go.sum`.

## Especificação

### 1. Regra de divisão B05 / B06 (idêntica nas duas tarefas)

- `repo.go` pertence à **B05** e é o **único** arquivo compartilhado. Seu conteúdo literal está em `tasks/B05-matching-activities.md`, seção 1. A regra está também em `TODO.md` ("Donos de arquivos").
- A B05 abre, na primeira hora, um PR só com `repo.go` (`B05: núcleo compartilhado de activities`), mergeado com prioridade.
- **A B06 começa imediatamente**: copia o bloco literal da B05 para `internal/ride/activities/repo.go` **localmente, sem commitar** (adicione a `.git/info/exclude`). Quando o PR do núcleo estiver em `main`: apague a cópia local, `git rebase origin/main`. **Nunca commite `repo.go`.**
- A B06 usa só a API do núcleo: campos `DB`, `Valkey`, `Clock`, `Cfg`, `Log`, `M` de `Activities`; métodos `inTx`, `emit`, `releaseLock`; função `nonRetryable`; constantes de erro de `internal/contracts/ride` (`ride.ErrTypeInvalidState` = `"ErrInvalidState"`, C07); métricas `M.FencedNoop`, `M.Idempotent`, `M.InvalidState`, `M.RidesFinished`, `M.FareCents`, `M.Payments`, `M.LockErrors`. O campo `Pause` não é usado aqui: a pausa de debug só existe no `ReserveDriver` (C05).
- Se precisar de algo novo no núcleo, peça à B05 (nota nas duas tarefas); não adicione em `repo.go`.
- Helpers de teste com prefixo `lc…` (a B05 usa `mt…`) para não colidir no mesmo pacote.

### 2. Convenções

- Nome do método = nome no contrato (o worker registra com `RegisterActivity(acts)`).
- Tipos de input/output de `internal/contracts/ride` (`MarkArrivedInput{RideID, At}`, `MarkStartedInput{RideID}`, `ReleaseDriverInput{RideID, Hold}`, `CompleteRideInput{RideID, DistM, DurS}`, `CompleteRideOutput{FareCents}`, `ChargePaymentInput{RideID, AmountCents}`, `CancelRideInput{RideID, Reason, DriverID *int}`, `MarkNoShowInput{RideID, DriverID}`, `SetModeInput{RideID, Mode}`; use os nomes de F02).
- Ordem dentro de cada activity: `a.inTx(ctx, …)` → pós-commit (best effort, exceto o `SET` do Valkey em `SetMode`). Sem portão de pausa.
- Toda transação começa com `SELECT … FROM rides WHERE id = $1 FOR UPDATE` (serializa tentativas concorrentes da mesma activity, ex.: re-execução por `execMust` da B04 com a tentativa anterior ainda viva).
- Mudança de status: `UPDATE rides SET status = … , updated_at = now() WHERE id = $1` **sem** tocar `version`; depois `a.emit(...)`, que faz `version = version + 1 … RETURNING version` e insere na outbox. Um evento = um incremento.
- Corrida inexistente → `nonRetryable(ride.ErrTypeInvalidState, "ride not found")`.
- Transição impossível → `nonRetryable(ride.ErrTypeInvalidState, "<activity>: status <x>")`, `M.InvalidState{activity}.Inc()`.
- Payloads com campos opcionais usam `omitempty` (C12): campo ausente é omitido, nunca `null`.
- "Já aplicado" → `nil` (ou o resultado anterior), **sem** evento, `M.Idempotent{activity}.Inc()`.

### 3. Helper `transition`

```go
// trava a corrida, confere o status e aplica from → to com evento.
// done: status que significam "já aplicado" (devolve applied=false, err=nil).
func (a *Activities) transition(ctx context.Context, tx pgx.Tx, rideID string,
    from []string, to string, done []string) (r rideRow, applied bool, err error)
```

`rideRow` lido com:

```sql
SELECT status, mode, passenger_id, driver_id, dest_lat, dest_lng, fare_cents
  FROM rides WHERE id = $1 FOR UPDATE;
```

### 4. Activities

#### `MarkArrived(ctx, in MarkArrivedInput) error`

| status atual | ação |
|---|---|
| `ASSIGNED` | `UPDATE rides SET status='ARRIVED'`; `emit("DriverArrived", {driver_id: rides.driver_id, at: in.At})` |
| `ARRIVED`, `IN_PROGRESS`, `COMPLETED` | já aplicado → `nil` |
| outro | `ErrInvalidState` |

#### `MarkStarted(ctx, in MarkStartedInput) error`

| status atual | ação |
|---|---|
| `ARRIVED` | `UPDATE rides SET status='IN_PROGRESS'`; `emit("TripStarted", {driver_id, passenger_id, dest: {dest_lat, dest_lng}})` |
| `IN_PROGRESS`, `COMPLETED` | já aplicado |
| outro | `ErrInvalidState` |

#### `ReleaseDriver(ctx, in ReleaseDriverInput) error`

Sem evento, sem mudança em `rides`, sem `version`.

```sql
UPDATE drivers SET status = 'AVAILABLE', offer_ride = NULL, updated_at = now()
 WHERE id = $driver_id AND fence = $fence AND offer_ride = $ride_id;
-- 0 linhas → já solto ou outra posse: sucesso sem efeito (idempotente)
```

- `$driver_id`, `$fence`, `$ride_id` vêm de `in.Hold` (`in.RideID` deve ser igual a `in.Hold.RideID`; se diferir, `ErrInvalidState`).
- 0 linhas → `M.FencedNoop{activity="ReleaseDriver"}.Inc()`, log `INFO` "release no-op" (`driver_id`, `fence`).
- Pós-commit: `a.releaseLock(driverID, rideID)` (best effort; normalmente o lock já foi liberado no `ConfirmRide`).
- Uma liberação atrasada com fence antigo afeta 0 linhas (condição do `WHERE`); não há portão de pausa aqui.
- Não precisa de `FOR UPDATE` em `rides` (o próprio `UPDATE` condicionado é atômico).

#### `CompleteRide(ctx, in CompleteRideInput) (CompleteRideOutput, error)`

Tarifa (centavos), em `lifecycle_fare.go`:

```go
// fare = 500 + round(DistM/1000*250) + round(DurS/60*40)
func Fare(distM, durS float64) int {
    if distM < 0 || math.IsNaN(distM) { distM = 0 }
    if durS < 0 || math.IsNaN(durS) { durS = 0 }
    return 500 + int(math.Round(distM/1000*250)) + int(math.Round(durS/60*40))
}
```

`math.Round` arredonda meio para longe de zero. Exemplos: `Fare(0,0)=500`; `Fare(5000,600)=2150`; `Fare(1234,95)=872` (308,5→309; 63,33→63); `Fare(999.9,0)=750`.

| status atual | ação |
|---|---|
| `IN_PROGRESS` | `fare := Fare(in.DistM, in.DurS)`; `UPDATE rides SET status='COMPLETED', dist_m=$2, dur_s=$3, fare_cents=$4`; `emit("TripCompleted", {driver_id, dist_m, dur_s, fare_cents})`; devolve `{FareCents: fare}` |
| `COMPLETED` | já aplicado → devolve `{FareCents: rides.fare_cents}` **gravado** (não recalcula) |
| outro | `ErrInvalidState` |

Pós-commit (só quando aplicou agora): `M.RidesFinished{status="COMPLETED"}`, `M.FareCents.Observe(fare)`.

#### `ChargePayment(ctx, in ChargePaymentInput) error`

Mock idempotente por `ride_id`. O workflow chama no corpo principal, **depois** de o Update `complete` responder (C08), com retry ilimitado por até 10 min.

```sql
INSERT INTO payments (ride_id, amount_cents, status)
VALUES ($1, $2, 'CAPTURED')
ON CONFLICT (ride_id) DO NOTHING
RETURNING ride_id;
```

- inseriu → `emit("PaymentCaptured", {amount_cents})`; `M.Payments.Inc()`.
- não inseriu → já aplicado, `nil`, sem evento.
- Mesma transação; antes, `SELECT status FROM rides WHERE id=$1 FOR UPDATE` e exigir `COMPLETED` (senão `ErrInvalidState`).

#### `CancelRide(ctx, in CancelRideInput) error`

| status atual | ação |
|---|---|
| `REQUESTED`, `MATCHING`, `ASSIGNED`, `ARRIVED` | `UPDATE rides SET status='CANCELLED'`; limpeza: `UPDATE offers SET status='EXPIRED' WHERE ride_id=$1 AND status='PENDING'` (sem evento; normalmente 0 linhas porque o workflow já chamou `ExpireOffer`); `emit("RideCancelled", {driver_id: in.DriverID (omitido se nil, C12), reason: in.Reason})` |
| `CANCELLED` | já aplicado |
| outro | `ErrInvalidState` |

- `CancelRide` **não** solta o motorista: o workflow chama `ReleaseDriver` antes (compensação). `driver_id` do evento vem do input, não do banco.
- `reason` vazio → grave `"unspecified"`.
- Pós-commit: `M.RidesFinished{status="CANCELLED"}`.

#### `MarkNoShow(ctx, in MarkNoShowInput) error`

| status atual | ação |
|---|---|
| `ARRIVED` | `UPDATE rides SET status='NO_SHOW'`; `emit("PassengerNoShow", {driver_id: in.DriverID})` |
| `NO_SHOW` | já aplicado |
| outro | `ErrInvalidState` |

O workflow chama `ReleaseDriver` antes. Pós-commit: `M.RidesFinished{status="NO_SHOW"}`.

#### `SetMode(ctx, in SetModeInput) error`

Contrato: `temporal.md` (activity `SetMode`, Update `set-mode`), `events.md` (`RideModeChanged {mode}`), `valkey.md` (`ride:{ride_id}:mode`), CHANGES.md C11. A Ride API não escreve mais em `rides`.

| status atual | `rides.mode` | ação |
|---|---|---|
| não terminal | diferente de `in.Mode` | `UPDATE rides SET mode = $2, updated_at = now()`; `emit("RideModeChanged", {mode: in.Mode})` |
| não terminal | igual a `in.Mode` | já aplicado (sem evento) |
| terminal (`COMPLETED`, `CANCELLED`, `NO_SHOW`, `NO_DRIVER`) | — | `ErrInvalidState` |

- `in.Mode` fora de {`auto`, `manual`} → `ErrInvalidState` (o validator da B04 já recusa; defesa extra).
- Depois do commit (também no caminho "já aplicado"): `SET ride:{ride_id}:mode <mode> EX 86400`. Erro do Valkey → erro **retentável** (o Processor lê o modo só dessa chave; a re-execução encontra o banco já aplicado e só repete o `SET`).
- Sem métrica de fim de corrida; `M.Idempotent{activity="SetMode"}` no caminho "já aplicado".

### 5. Tabela de idempotência

| Activity | "Já aplicado" quando | Devolve | Evento no retry |
|---|---|---|---|
| MarkArrived | status ∈ {ARRIVED, IN_PROGRESS, COMPLETED} | `nil` | não |
| MarkStarted | status ∈ {IN_PROGRESS, COMPLETED} | `nil` | não |
| ReleaseDriver | `UPDATE` condicionado afeta 0 linhas | `nil` | nunca há evento |
| CompleteRide | status = COMPLETED | `fare_cents` gravado | não |
| ChargePayment | linha em `payments` já existe | `nil` | não |
| CancelRide | status = CANCELLED | `nil` | não |
| MarkNoShow | status = NO_SHOW | `nil` | não |
| SetMode | `rides.mode = in.Mode` | `nil` (repete o `SET` no Valkey) | não |

## Métricas e logs

Métricas declaradas em `repo.go` (B05); a B06 só incrementa:

| Métrica | Quando |
|---|---|
| `rm_worker_fenced_noop_total{activity="ReleaseDriver"}` | release com 0 linhas |
| `rm_worker_activity_idempotent_total{activity}` | caminho "já aplicado" |
| `rm_worker_invalid_state_total{activity}` | `ErrInvalidState` |
| `rm_rides_finished_total{status}` | `COMPLETED`, `CANCELLED`, `NO_SHOW` (só quando aplicou agora) |
| `rm_ride_fare_cents` | tarifa calculada |
| `rm_payments_captured_total` | pagamento inserido |

Logs (`a.Log`, JSON): `INFO` em cada transição aplicada (`ride_id`, `driver_id`, `from`, `to`, `version`); `INFO` "activity already applied"; `WARN` "invalid ride state" (`activity`, `status`); `INFO` "release no-op".

## Critérios de aceite

- [ ] As 8 activities com nomes exatos do contrato (inclusive `SetMode`), métodos de `*Activities`, sem commitar `repo.go`; branch rebaseada sobre o PR pequeno do `repo.go` da B05.
- [ ] Transições condicionadas pelo status atual, com `SELECT … FOR UPDATE`.
- [ ] Cada evento incrementa `rides.version` exatamente uma vez, na mesma transação da mudança.
- [ ] Retries não duplicam eventos nem linhas (`payments`), `CompleteRide` devolve a mesma tarifa no retry.
- [ ] `ReleaseDriver` usa exatamente o SQL condicionado de `database.md`; fence antigo → 0 linhas, sucesso.
- [ ] `Fare` com a fórmula do contrato e testes de arredondamento.
- [ ] Transições impossíveis → `ApplicationError` não retentável com tipo `ErrInvalidState` (C07).
- [ ] `SetMode` grava `rides.mode`, `RideModeChanged` e `ride:{id}:mode` (EX 86400), idempotente (C11).
- [ ] Nenhuma activity desta tarefa passa por portão de pausa (C05).
- [ ] Testes de integração passando com `make test-int`.

## Como testar

```bash
go test ./internal/ride/activities/... -race -count=1 -run Fare
go test -tags integration ./internal/ride/activities/... -race -count=1 -run 'Lifecycle|SetMode'
make test-int
```

Ambiente (`lifecycle_testenv_integration_test.go`, prefixo `lc`): `postgres:16` e `valkey/valkey:8.0` via testcontainers; schema de `../../../db/migrations/001_init.up.sql` se existir, senão da constante `lcSchema` (cópia literal de `database.md`). Fixtures por SQL **direto** (não dependem de `ReserveDriver` da B05): passageiro 1, motorista 42 `ON_TRIP` com `fence=7`, `offer_ride=$ride`; corrida em `ASSIGNED` com `driver_id=42`, `fence=7`, `version=5`. `Pause: nil`; `Metrics` com registry novo por teste.

Testes obrigatórios:

1. **Ciclo completo**: `MarkArrived` → `MarkStarted` → `ReleaseDriver` → `CompleteRide{5000, 600}` (= 2150) → `ChargePayment{2150}`; outbox com `DriverArrived`(v6), `TripStarted`(v7), `TripCompleted`(v8), `PaymentCaptured`(v9); `rides.version = 9`; motorista `AVAILABLE`, `offer_ride` nulo; payloads conferidos (inclusive `dest` de `TripStarted` e `fare_cents`).
2. **Retries idempotentes**: cada activity chamada duas vezes → mesmo resultado, nenhum evento a mais, `version` igual; `CompleteRide` no retry devolve a tarifa gravada mesmo com input diferente; `ChargePayment` 2× → uma linha em `payments`, um evento.
3. **Concorrência**: duas `CompleteRide` simultâneas → um único `TripCompleted`.
4. **Release com fence antigo**: motorista com `fence=8`, `offer_ride=<outra corrida>`; `ReleaseDriver` com `Hold{Fence: 7}` → `nil`, motorista intacto, `rm_worker_fenced_noop_total{activity="ReleaseDriver"}` = 1. Release correto duas vezes → segunda é no-op.
5. **Lock**: depois de `ReleaseDriver`, `lock:driver:42` com valor `ride_id` foi apagado; com valor de outra corrida, preservado.
6. **Cancelamentos**: `CancelRide` em `MATCHING` com `DriverID=nil` → payload **sem** a chave `driver_id` (C12), oferta `PENDING` vira `EXPIRED`; em `REQUESTED` (antes da primeira oferta, C10) → `CANCELLED`; em `ASSIGNED` com `DriverID=&42` → `driver_id: 42`; em `IN_PROGRESS` → `ErrInvalidState` não retentável (`errors.As` em `*temporal.ApplicationError`, `Type()=="ErrInvalidState"`, `NonRetryable()`).
7. **No-show**: `ARRIVED` → `NO_SHOW` com `PassengerNoShow{driver_id: 42}`; retry sem evento; em `ASSIGNED` → `ErrInvalidState`.
8. **Transições inválidas**: `MarkStarted` em `ASSIGNED`, `CompleteRide` em `ARRIVED`, `ChargePayment` em `IN_PROGRESS` → `ErrInvalidState`.
9. **Fare** (unidade, tabela): `(0,0)=500`, `(5000,600)=2150`, `(1234,95)=872`, `(999.9,0)=750`, negativos/NaN tratados como 0.
10. **SetMode**: em `ASSIGNED` com `manual` → `rides.mode='manual'`, um `RideModeChanged{mode:"manual"}` com a próxima `version`, `GET ride:{id}:mode` = `manual` com TTL ≈ 86400; retry → sem evento novo, `SET` repetido; depois `auto` → segundo evento; em `COMPLETED` → `ErrInvalidState`; com o Valkey parado → erro retentável e o banco já gravado (a re-execução não duplica o evento).

## Armadilhas

- Não commitar `repo.go` (nem uma cópia "temporária"); apagar a cópia local antes do rebase, senão o git recusa sobrescrever arquivo não rastreado.
- Não incrementar `version` no `UPDATE … SET status`; só `emit` incrementa. Dois incrementos quebram a deduplicação por versão no painel e no simulador.
- `CompleteRide` no retry deve devolver o `fare_cents` **gravado**: o workflow usa o valor para `ChargePayment`.
- `ReleaseDriver` não muda `rides` e não emite evento; o evento que "solta" o carro no simulador é `TripCompleted`/`RideCancelled`/`PassengerNoShow`.
- `ReleaseDriver` sem `AND offer_ride = $ride_id` soltaria motorista de outra corrida.
- `RideCancelled.driver_id` é opcional: omita a chave (`omitempty`, C12), nunca `null` nem `0`.
- `ChargePayment` não deve depender do Valkey nem falhar por ele.
- Não chamar `activity.GetInfo` (as activities são chamadas diretamente nos testes).
- Não usar portão de pausa nem `writeCtx` (não existe mais no núcleo): a pausa de debug é só do `ReserveDriver` (C05).
- `SetMode` sem o `SET` no Valkey não muda o comportamento do Processor (ele só lê `ride:{id}:mode`).
- Funções/constantes de teste com prefixo `lc`, para não colidir com os helpers da B05 no mesmo pacote.

## Notas do implementador

