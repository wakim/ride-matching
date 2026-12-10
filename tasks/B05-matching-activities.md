---
id: B05
title: "Activities de matching: lock, fence, ofertas, pausa de debug"
track: backend
status: todo
assignee: ""
depends_on: [F02]
contracts: [temporal.md, database.md, valkey.md, events.md, config.md]
---

## Contexto

O `RideWorkflow` (B04) decide; as activities fazem o I/O. Esta tarefa implementa as activities da fase de **matching** e o núcleo compartilhado do pacote `internal/ride/activities`. É aqui que mora a garantia anti double-match (ADR-02): o lock no Valkey é só otimização; quem decide é o `UPDATE … fence = fence + 1 … RETURNING fence` no Postgres, e toda escrita posterior no motorista é condicionada por `WHERE fence = $t AND offer_ride = $r`.

Também entra aqui a **pausa de debug** (`temporal.md#pausa-de-debug`, CHANGES.md C05): um portão **global** que segura o `ReserveDriver` entre a aquisição do lock e o `UPDATE` no Postgres enquanto a chave `debug:pause_until_ms` do Valkey estiver no futuro, para demonstrar que o lock expira, outra corrida reserva pelo Postgres e a escrita atrasada recebe `ErrDriverTaken`. O endpoint HTTP que grava a chave é da B07 (usando `Gate.Pause` daqui).

B05 e B06 trabalham **no mesmo pacote** em arquivos distintos. A regra de divisão está na seção 1 e é idêntica na B06.

## Objetivo

Entregar `CreateRide`, `FindCandidates`, `ReserveDriver`, `ExpireOffer`, `RejectOffer`, `ConfirmRide` e `MarkNoDriver` idempotentes, com lock + fence + outbox transacional; o núcleo compartilhado `repo.go` (struct `Activities`, helpers de transação/outbox/lock, métricas); e o portão de pausa global `pause.go` (lê `debug:pause_until_ms` no Valkey). Tudo coberto por testes de integração com Postgres e Valkey em testcontainers.

## Escopo

**Dentro**
- `internal/ride/activities/repo*.go`: núcleo compartilhado (struct, construtor, helpers, métricas, erros).
- `internal/ride/activities/matching*.go`: as 7 activities de matching.
- `internal/ride/activities/pause*.go`: portão de pausa global (`Gate`, `PauseStore` sobre o Valkey).
- Testes de unidade e de integração (build tag `integration`).

**Fora**
- Activities de ciclo (`MarkArrived`, `MarkStarted`, `ReleaseDriver`, `CompleteRide`, `ChargePayment`, `CancelRide`, `MarkNoShow`, `SetMode`): B06, arquivos `lifecycle*`.
- Workflow (B04), registro no worker e endpoint `/debug/pause` (B07).
- Migrations (I03): os testes usam uma cópia do schema (ver "Como testar").

## Arquivos

Somente `internal/ride/activities/{matching,pause,repo}*`:

| Arquivo | Conteúdo |
|---|---|
| `repo.go` | **núcleo compartilhado** (bloco literal da seção 1): `Config`, `Clock`, `PauseGate`, `Metrics`, `Activities`, `New`, `inTx`, `emit`, `insertEvent`, `releaseLock`, `nonRetryable` |
| `repo_valkey.go` | helpers Valkey de matching: aquisição do lock, `GEOSEARCH`, `ZMSCORE` |
| `matching.go` | `CreateRide`, `FindCandidates`, `ReserveDriver`, `MarkNoDriver` |
| `matching_offer.go` | `ExpireOffer`, `RejectOffer`, `ConfirmRide` (e helper comum `closeOffer`) |
| `pause.go` | `Gate` (implementa `PauseGate`), `PauseStore`, `NewValkeyPauseStore`, constante `PauseKey = "debug:pause_until_ms"` |
| `pause_test.go`, `matching_test.go` | unidade |
| `repo_testenv_integration_test.go` | containers + schema + fixtures (nomes de helpers com prefixo `mt`) |
| `matching_integration_test.go`, `pause_integration_test.go` | integração |

Acréscimos mínimos em `go.mod`/`go.sum`.

## Especificação

### 1. Regra de divisão B05 / B06 (idêntica nas duas tarefas)

- `repo.go` pertence à **B05** e é o **único** arquivo compartilhado. Seu conteúdo é o bloco abaixo (API estável). A regra está também em `TODO.md` ("Donos de arquivos").
- **Primeiro commit da B05, na primeira hora**: só `repo.go` (+ `go.mod`/`go.sum` se preciso), num PR pequeno `B05: núcleo compartilhado de activities`, revisado e mergeado com prioridade, antes do resto da B05.
- A **B06 começa imediatamente** sem esperar: copia este bloco para `internal/ride/activities/repo.go` **localmente, sem commitar** (pode adicionar a `.git/info/exclude`). Quando o PR do núcleo estiver em `main`, a B06 **apaga a cópia local** e faz `git rebase origin/main`. A B06 nunca commita `repo.go`.
- A B06 só usa o que está neste bloco. Mudança de assinatura aqui depois do merge exige combinar com a B06 (nota nas duas tarefas).
- Helpers de teste: cada tarefa tem os seus, com prefixo próprio (`mt…` na B05, `lc…` na B06), para não haver símbolos duplicados no mesmo pacote.

```go
package activities

import (
    "context"
    "encoding/json"
    "fmt"
    "log/slog"
    "time"

    "github.com/google/uuid"
    "github.com/jackc/pgx/v5"
    "github.com/jackc/pgx/v5/pgxpool"
    "github.com/prometheus/client_golang/prometheus"
    "github.com/valkey-io/valkey-go"
    "go.temporal.io/sdk/temporal"

    "ridematching/internal/contracts/events"
    "ridematching/internal/platform/outbox"
    "ridematching/internal/platform/valkeyx"
)

// Tipos de erro não retentáveis: ride.ErrTypeDriverTaken ("ErrDriverTaken"), ride.ErrTypeFenceLost
// ("ErrFenceLost") e ride.ErrTypeInvalidState ("ErrInvalidState", transição impossível no banco;
// temporal.md, CHANGES.md C07), todos de internal/contracts/ride.

type Config struct {
    LockTTL      time.Duration // LOCK_TTL_MS (30 s)
    DriverStale  time.Duration // DRIVER_STALE_S (30 s)
    WriteTimeout time.Duration // 5 s: timeout da escrita do ReserveDriver depois de uma pausa de debug
}

type Clock interface{ Now() time.Time }
type RealClock struct{}

func (RealClock) Now() time.Time { return time.Now() }

// PauseGate: Wait bloqueia enquanto debug:pause_until_ms (Valkey) estiver no futuro e devolve true
// se bloqueou. Só o ReserveDriver chama (entre o lock e o UPDATE; temporal.md#pausa-de-debug).
// Implementado por *Gate (pause.go).
type PauseGate interface {
    Wait(ctx context.Context) (waited bool)
}

type Metrics struct {
    LockDenied    prometheus.Counter       // rm_worker_lock_denied_total
    LockErrors    prometheus.Counter       // rm_worker_lock_errors_total
    FenceLost     prometheus.Counter       // rm_worker_fence_lost_total
    FencedNoop    *prometheus.CounterVec   // rm_worker_fenced_noop_total{activity}
    Offers        *prometheus.CounterVec   // rm_worker_offers_total{result}
    Reserve       *prometheus.CounterVec   // rm_worker_reserve_total{result}
    Idempotent    *prometheus.CounterVec   // rm_worker_activity_idempotent_total{activity}
    InvalidState  *prometheus.CounterVec   // rm_worker_invalid_state_total{activity}
    Candidates    prometheus.Histogram     // rm_worker_candidates
    MatchingSec   *prometheus.HistogramVec // rm_ride_matching_seconds{result}
    PauseActive   prometheus.Gauge         // rm_worker_pause_active (ReserveDriver parados no ponto de pausa neste pod)
    PauseBlocked  prometheus.Counter       // rm_worker_pause_blocked_total (ReserveDriver que pararam no ponto de pausa)
    RidesFinished *prometheus.CounterVec   // rm_rides_finished_total{status}
    FareCents     prometheus.Histogram     // rm_ride_fare_cents
    Payments      prometheus.Counter       // rm_payments_captured_total
}

// NewMetrics registra tudo em reg (o worker embrulha reg com o label service).
// Buckets: Candidates 0,1,2,3,5,10; MatchingSec 1,2,5,10,20,30,60,120,300;
// FareCents 500,1000,1500,2000,3000,5000,8000,12000.
func NewMetrics(reg prometheus.Registerer) *Metrics { /* B05 implementa */ }

type Activities struct {
    DB     *pgxpool.Pool
    Valkey valkey.Client
    Clock  Clock
    Pause  PauseGate
    Cfg    Config
    Log    *slog.Logger
    M      *Metrics
}

func New(db *pgxpool.Pool, vk valkey.Client, clock Clock, pause PauseGate, cfg Config,
    log *slog.Logger, m *Metrics) *Activities {
    if cfg.WriteTimeout == 0 {
        cfg.WriteTimeout = 5 * time.Second
    }
    return &Activities{DB: db, Valkey: vk, Clock: clock, Pause: pause, Cfg: cfg, Log: log, M: m}
}

func (a *Activities) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
    return pgx.BeginFunc(ctx, a.DB, fn)
}

// emit incrementa rides.version e insere o evento na outbox com essa versão (mesma transação).
func (a *Activities) emit(ctx context.Context, tx pgx.Tx, rideID, typ string, payload any) (int, error) {
    var v int
    if err := tx.QueryRow(ctx,
        `UPDATE rides SET version = version + 1, updated_at = now() WHERE id = $1 RETURNING version`,
        rideID).Scan(&v); err != nil {
        return 0, fmt.Errorf("bump version %s: %w", rideID, err)
    }
    return v, a.insertEvent(ctx, tx, rideID, typ, v, payload)
}

// insertEvent grava o envelope com a versão já conhecida (usado direto só por CreateRide, version=1).
func (a *Activities) insertEvent(ctx context.Context, tx pgx.Tx, rideID, typ string, version int, payload any) error {
    raw, err := json.Marshal(payload)
    if err != nil {
        return fmt.Errorf("marshal %s: %w", typ, err)
    }
    return outbox.Insert(ctx, tx, events.Envelope{
        EventID: uuid.NewString(), Type: typ, RideID: rideID, Version: version,
        OccurredAt: a.Clock.Now().UTC(), Payload: raw, // ajuste aos tipos exatos de F02
    })
}

func lockKey(driverID int) string { return fmt.Sprintf("lock:driver:%d", driverID) }

// fonte de release_lock.lua exportada por valkeyx (F02); EVALSHA com fallback para EVAL.
var releaseLockScript = valkey.NewLuaScript(valkeyx.ReleaseLockLua)

// releaseLock é best effort: erro só gera log e métrica (o Valkey não é fonte da verdade).
func (a *Activities) releaseLock(ctx context.Context, driverID int, rideID string) {
    err := releaseLockScript.Exec(ctx, a.Valkey, []string{lockKey(driverID)}, []string{rideID}).Error()
    if err != nil {
        a.M.LockErrors.Inc()
        a.Log.WarnContext(ctx, "release lock", "driver_id", driverID, "ride_id", rideID, "err", err)
    }
}

func nonRetryable(typ, msg string) error {
    return temporal.NewNonRetryableApplicationError(msg, typ, nil)
}
```

Se F02 nomeou algo de outra forma (`valkeyx.ReleaseLockLua`, campos de `events.Envelope`, `outbox.Insert`), ajuste **neste** arquivo no PR do núcleo; a API acima (nomes dos campos/métodos de `Activities`) não muda.

### 2. Convenções comuns a todas as activities deste arquivo

- Métodos de `*Activities` com **nome igual ao do contrato** (o worker registra com `RegisterActivity(acts)`, nome = nome do método). Assinatura `func (a *Activities) X(ctx context.Context, in ride.XInput) (Out, error)` com os tipos de `internal/contracts/ride`.
- Não chamar `activity.GetInfo`/`activity.GetLogger` (as activities são chamadas diretamente nos testes); use `a.Log` com `ride_id`, `driver_id`, `offer_id`.
- Ordem: (1) leituras/lock Valkey, (2) **só no `ReserveDriver`**: ponto de pausa (`pauseCtx`, seção 5), (3) transação, (4) pós-commit best effort (release de lock). Nenhuma outra activity passa pelo portão (C05).
- Toda transação começa travando a linha que serializa tentativas concorrentes da **mesma** activity (`offers … FOR UPDATE` ou `rides … FOR UPDATE`). Isso é obrigatório: duas tentativas da mesma activity podem rodar juntas (tentativa anterior ainda viva depois de estourar o `StartToClose`, re-execução por `execMust` da B04).
- Eventos: `emit` (incrementa `rides.version`) para todo evento, exceto `RideCreated` (versão 1 no INSERT). Tipos e payloads de `events.md`, usando as structs de `internal/contracts/events`.
- Erros: `ErrDriverTaken` e `ErrFenceLost` via `nonRetryable(ride.ErrTypeDriverTaken, …)` / `nonRetryable(ride.ErrTypeFenceLost, …)` (strings `"ErrDriverTaken"`, `"ErrFenceLost"`). Transição impossível → `nonRetryable(ride.ErrTypeInvalidState, …)` (`"ErrInvalidState"`, C07) e `M.InvalidState{activity}.Inc()`. Erros de I/O → `fmt.Errorf("…: %w", err)` (retentáveis).
- Eventos com campos opcionais seguem `omitempty` (C12).

### 3. `CreateRide(ctx, in ride.RideInput) error`

```sql
INSERT INTO rides (id, passenger_id, status, pickup_lat, pickup_lng, dest_lat, dest_lng, version)
VALUES ($1, $2, 'REQUESTED', $3, $4, $5, $6, 1)
ON CONFLICT (id) DO NOTHING
RETURNING version;
```

- 1 linha → `insertEvent(…, "RideCreated", 1, {passenger_id, pickup, dest})`, mesma transação.
- 0 linhas (`pgx.ErrNoRows`) → **já aplicado**: retorna `nil` sem evento; incrementa `Idempotent{activity="CreateRide"}`.
- Violação de FK de `passenger_id` (SQLSTATE `23503`) → `nonRetryable(ride.ErrTypeInvalidState, "unknown passenger")`.
- Status inicial `REQUESTED`; fica assim até a primeira oferta (C10).

### 4. `FindCandidates(ctx, in ride.FindCandidatesInput) ([]ride.Candidate, error)`

Sem escrita, sem portão.

1. `GEOSEARCH drivers:all FROMLONLAT {lng} {lat} BYRADIUS {RadiusM} m ASC COUNT 50 WITHDIST` (atenção: **lng antes de lat**).
2. Remove os ids em `in.Exclude`.
3. `ZMSCORE drivers:last_seen id1 id2 …`; mantém só score não nulo e `score ≥ Clock.Now().UnixMilli() − Cfg.DriverStale.Milliseconds()` (`sent_at_ms` é relógio real).
4. `SELECT id FROM drivers WHERE id = ANY($1) AND status = 'AVAILABLE'`.
5. Mantém a ordem por distância do passo 1, corta em `in.Limit` (default 10 se 0). `DistanceM` = distância do `WITHDIST` (o workflow repassa esse valor ao `ReserveDriver`, C02).
6. Observa `M.Candidates` com o tamanho final.

Erro do Valkey ou do Postgres → erro retentável (o workflow trata falha esgotada como rodada vazia).

### 5. `ReserveDriver(ctx, in ride.ReserveDriverInput) (ride.Hold, error)`

Input do contrato: `{RideID, DriverID, Round, Seq, ExpiresAt, DistanceM}` (CHANGES.md C01, C02). `offerID = fmt.Sprintf("%s:%d", in.RideID, in.Seq)`: `Seq` é sequencial por corrida (1, 2, 3…), independente da rodada; `Round` só é gravado (`offers.round`, `DriverOffered.round`). Opções de activity na B04: `StartToCloseTimeout 60s`, `ScheduleToCloseTimeout 90s`.

Sequência exata:

1. **Lock (otimização)**: `SET lock:driver:{id} {ride_id} NX PX {LockTTL ms}`.
   - OK → adquirido.
   - nil → `GET lock:driver:{id}`: igual a `ride_id` → retry da mesma activity: `PEXPIRE lock:driver:{id} {LockTTL ms}` e segue. Diferente → `M.LockDenied.Inc()`, `M.Reserve{result="lock_denied"}`, retorna `ErrDriverTaken` (não retentável).
   - Erro de conexão com o Valkey → **fail-open**: `M.LockErrors.Inc()`, log `WARN`, segue sem lock (o Postgres decide).
2. **Ponto de pausa** (`temporal.md#pausa-de-debug`): `wctx, cancel := a.pauseCtx(ctx)`, helper de `matching.go`:
   ```go
   func (a *Activities) pauseCtx(ctx context.Context) (context.Context, context.CancelFunc) {
       if a.Pause != nil && a.Pause.Wait(ctx) { // ignora o cancelamento de ctx enquanto espera
           return context.WithTimeout(context.WithoutCancel(ctx), a.Cfg.WriteTimeout)
       }
       return ctx, func() {}
   }
   ```
   Se esperou, a escrita segue com contexto destacado (processo "zumbi" que acorda depois do fim da pausa).
3. Transação com `wctx`:
   ```sql
   -- 3a. já aplicado?
   SELECT driver_id, fence, round, seq FROM offers WHERE id = $offer_id;
   ```
   Se existe: `driver_id == in.DriverID` → **já aplicado**: devolve `Hold{offerID, RideID, DriverID, fence, Round, Seq}` sem nenhuma escrita/evento (`Idempotent{activity="ReserveDriver"}`, `Reserve{result="idempotent"}`). `driver_id` diferente → invariante violada: `nonRetryable(ride.ErrTypeInvalidState, "offer id reused")`.
   ```sql
   -- 3b. decisão + fencing token
   UPDATE drivers
      SET status = 'OFFERED', fence = fence + 1, offer_ride = $ride_id, updated_at = now()
    WHERE id = $driver_id AND status = 'AVAILABLE'
   RETURNING fence;
   ```
   0 linhas →
   ```sql
   SELECT fence FROM drivers WHERE id = $driver_id AND status = 'OFFERED' AND offer_ride = $ride_id;
   ```
   devolveu linha → retry da mesma reserva, usar esse fence; senão → rollback, `releaseLock` (só se adquirimos; o script só apaga se o dono ainda for esta corrida), `Reserve{result="taken"}`, retorna `ErrDriverTaken`. É este o desfecho da escrita atrasada na demonstração da pausa.
   ```sql
   -- 3c. oferta
   INSERT INTO offers (id, ride_id, driver_id, seq, round, fence, expires_at)
   VALUES ($offer_id, $ride_id, $driver_id, $seq, $round, $fence, $expires_at)
   ON CONFLICT (id) DO NOTHING;
   ```
   Só se inseriu (RowsAffected = 1):
   ```sql
   -- 3d. corrida + evento (REQUESTED → MATCHING na primeira oferta, C10)
   UPDATE rides SET status = 'MATCHING', updated_at = now()
    WHERE id = $ride_id AND status IN ('REQUESTED','MATCHING');
   ```
   e `emit(tx, rideID, "DriverOffered", {offer_id, driver_id, seq, round, expires_at (RFC 3339 UTC), distance_m: in.DistanceM})` (o `emit` faz `version = version + 1 … RETURNING version`, equivalente ao passo 3 de `database.md`).
4. Pós-commit: `M.Offers{result="offered"}`, `M.Reserve{result="reserved"}`; retorna o `Hold{OfferID, RideID, DriverID, Fence, Round, Seq}`. O lock **não** é liberado aqui (fica até `ExpireOffer`/`RejectOffer`/`ConfirmRide` ou TTL).

`distance_m` vem do input (`FindCandidates` → workflow → `ReserveDriver`, C02); não consulte `GEOPOS`.

### 6. `ExpireOffer(ctx, hold ride.Hold) error` e `RejectOffer(ctx, hold ride.Hold) error`

Mesmo helper `closeOffer(ctx, hold, newStatus, eventType, metricResult)`:

1. Transação (sem portão de pausa):
   ```sql
   SELECT status FROM offers WHERE id = $offer_id FOR UPDATE;
   ```
   - não existe → `nonRetryable(ride.ErrTypeInvalidState, "offer not found")`.
   - `status <> 'PENDING'` → **já aplicado** (ou já resolvida por outro caminho): commit sem escrita, sem evento; `Idempotent`.
   - `PENDING`:
   ```sql
   UPDATE drivers SET status = 'AVAILABLE', offer_ride = NULL, updated_at = now()
    WHERE id = $driver_id AND fence = $fence AND offer_ride = $ride_id;
   -- 0 linhas → já solto ou outra posse: segue (FencedNoop{activity}), não é erro
   UPDATE offers SET status = 'EXPIRED' | 'REJECTED' WHERE id = $offer_id;
   ```
   e `emit(tx, rideID, "OfferExpired" | "OfferRejected", {offer_id, driver_id})`.
2. Pós-commit: `releaseLock(driverID, rideID)` (sempre, também no caminho "já aplicado"); `M.Offers{result="expired"|"rejected"}` só quando aplicou agora.

O workflow também chama `ExpireOffer` depois de um `LOST` para fechar a oferta `PENDING` (o release afeta 0 linhas, a oferta vira `EXPIRED`, sai `OfferExpired`; CHANGES.md C04).

### 7. `ConfirmRide(ctx, hold ride.Hold) error`

1. Transação (sem portão de pausa):
   ```sql
   SELECT status FROM offers WHERE id = $offer_id FOR UPDATE;
   ```
   - `ACCEPTED` → **já aplicado**: commit, `nil`, sem evento (`Idempotent`).
   - `EXPIRED`/`REJECTED` → `ErrFenceLost` (a oferta não vale mais).
   - `PENDING`:
   ```sql
   UPDATE drivers SET status = 'ON_TRIP', updated_at = now()
    WHERE id = $driver_id AND fence = $fence AND offer_ride = $ride_id AND status = 'OFFERED';
   -- 0 linhas → rollback, M.FenceLost.Inc(), Offers{result="lost"}, retorna ErrFenceLost
   UPDATE offers SET status = 'ACCEPTED' WHERE id = $offer_id;
   UPDATE rides SET status = 'ASSIGNED', driver_id = $driver_id, fence = $fence, updated_at = now()
    WHERE id = $ride_id AND status = 'MATCHING'
   RETURNING pickup_lat, pickup_lng, dest_lat, dest_lng, created_at;
   -- 0 linhas → nonRetryable(ErrInvalidState)
   ```
   e `emit(tx, rideID, "DriverAssigned", {offer_id, driver_id, pickup, dest})`.
2. Pós-commit: `releaseLock(driverID, rideID)` (também no caminho `ErrFenceLost` e "já aplicado"); `Offers{result="accepted"}`; `MatchingSec{result="assigned"}.Observe(now − created_at)` só quando aplicou agora.

### 8. `MarkNoDriver(ctx, in ride.MarkNoDriverInput) error`

```sql
SELECT status, created_at FROM rides WHERE id = $1 FOR UPDATE;
-- NO_DRIVER → já aplicado (nil, sem evento)
-- REQUESTED | MATCHING →
UPDATE rides SET status = 'NO_DRIVER', updated_at = now() WHERE id = $1;
-- + emit "NoDriverFound" {rounds}
-- outro → nonRetryable(ErrInvalidState)
```

Pós-commit (só se aplicou agora): `MatchingSec{result="no_driver"}.Observe(now − created_at)`, `RidesFinished{status="NO_DRIVER"}`. Não passa pelo portão.

### 9. Tabela de idempotência

| Activity | "Já aplicado" quando | Devolve | Evento no retry |
|---|---|---|---|
| CreateRide | `INSERT … ON CONFLICT DO NOTHING` não insere | `nil` | não |
| ReserveDriver | existe `offers.id = offer_id` com o mesmo motorista; ou `drivers` já `OFFERED` para esta corrida | o mesmo `Hold` (mesmo `Fence`) | não |
| ExpireOffer / RejectOffer | `offers.status <> 'PENDING'` | `nil` | não |
| ConfirmRide | `offers.status = 'ACCEPTED'` | `nil` | não |
| MarkNoDriver | `rides.status = 'NO_DRIVER'` | `nil` | não |

### 10. Portão de pausa global (`pause.go`)

Contrato: `temporal.md#pausa-de-debug`, `valkey.md` (chave `debug:pause_until_ms`, TTL 60 s), CHANGES.md C05. O estado da pausa vive **só no Valkey**; nada de estado de pausa no processo (assim vale para todos os pods do worker).

```go
const PauseKey = "debug:pause_until_ms"

// PauseStore isola o Valkey para testes de unidade.
type PauseStore interface {
    UntilMs(ctx context.Context) (ms int64, ok bool, err error) // GET debug:pause_until_ms
    SetUntilMs(ctx context.Context, ms int64) error             // SET debug:pause_until_ms <ms> PX 60000
}
func NewValkeyPauseStore(vk valkey.Client) PauseStore

type Gate struct { /* store PauseStore, clock Clock, m *Metrics, poll time.Duration (200 ms), closed chan struct{} */ }

func NewGate(store PauseStore, clock Clock, m *Metrics) *Gate
// Pause grava until = now + d (d de 1 a 60 s, validado pela B07); a última chamada vence.
func (g *Gate) Pause(ctx context.Context, d time.Duration) (until time.Time, err error)
func (g *Gate) Wait(ctx context.Context) bool
func (g *Gate) Close()                           // libera todos os Wait (shutdown do worker)
```

Semântica:

- `Wait` é chamado **só** pelo `ReserveDriver`, depois de adquirir o lock e antes do `UPDATE drivers` (ponto de pausa do contrato). Nenhuma outra activity pausa; não há pausa de `ConfirmRide`.
- `Wait` lê a chave: ausente, erro do Valkey (log `WARN`, fail-open) ou `now >= until` → volta `false` na hora. Senão `PauseBlocked.Inc()`, `PauseActive.Inc()` e laço: dorme `min(200 ms, until − now)` com `time.NewTimer`, relê a chave a cada volta (a pausa pode ser estendida por outro `POST` ou expirar pelo TTL) e sai quando `now >= until` ou a chave sumir; então `PauseActive.Dec()` e volta `true`.
- `Wait` **ignora o cancelamento do `ctx` da activity** (simula processo congelado). Com o padrão de 35 s e `StartToCloseTimeout` de 60 s a tentativa normalmente ainda está viva quando acorda; mesmo assim a escrita usa o contexto destacado de `pauseCtx`.
- `Wait` só volta antes do fim se `Close()` for chamado (shutdown).
- Relógio injetado (`Clock`) para testes; `poll` configurável no teste.
- Padrão 35 s (> `LOCK_TTL_MS` de 30 s), máximo 60 s: validação de faixa no endpoint (B07).

Demonstração que o portão permite (`temporal.md`): a corrida A pega o lock do motorista e congela; o lock expira (30 s); a corrida B pega o lock e reserva pelo Postgres; A acorda, faz o `UPDATE … WHERE status='AVAILABLE'`, recebe 0 linhas e devolve `ErrDriverTaken`.

Atenção: como a pausa é global, se B chegar ao ponto de pausa antes do fim da pausa (ex.: B criada aos 31 s de uma pausa de 35 s) B também espera, e A e B acordam juntas; aí o Postgres decide qual das duas vence. O invariante (um único vencedor, o outro recebe `ErrDriverTaken`) vale nos dois casos; o teste 12 cobre as duas variantes.

## Métricas e logs

Todas registradas por `NewMetrics` em `repo.go` (label `service` é adicionado pelo worker):

| Métrica | Tipo | Onde |
|---|---|---|
| `rm_worker_lock_denied_total` | counter | lock em posse de outra corrida |
| `rm_worker_lock_errors_total` | counter | erro do Valkey em lock/release (fail-open) |
| `rm_worker_fence_lost_total` | counter | `ConfirmRide` com 0 linhas |
| `rm_worker_fenced_noop_total{activity}` | counter | release condicionado com 0 linhas (`ExpireOffer`, `RejectOffer`; `ReleaseDriver` na B06) |
| `rm_worker_offers_total{result}` | counter | `offered`, `accepted`, `rejected`, `expired`, `lost` |
| `rm_worker_reserve_total{result}` | counter | `reserved`, `taken`, `lock_denied`, `idempotent` |
| `rm_worker_activity_idempotent_total{activity}` | counter | retry encontrou efeito já aplicado |
| `rm_worker_invalid_state_total{activity}` | counter | `ErrInvalidState` devolvido |
| `rm_worker_candidates` | histogram | tamanho da lista de `FindCandidates` |
| `rm_ride_matching_seconds{result}` | histogram | `assigned` (ConfirmRide), `no_driver` (MarkNoDriver), medido desde `rides.created_at` |
| `rm_worker_pause_active` | gauge | `ReserveDriver` parados no ponto de pausa neste pod agora |
| `rm_worker_pause_blocked_total` | counter | `ReserveDriver` que pararam no ponto de pausa |

(`rm_rides_finished_total`, `rm_ride_fare_cents`, `rm_payments_captured_total` são declaradas aqui e usadas pela B06.)

Logs JSON (`a.Log`): `INFO` "driver reserved" (`ride_id`, `driver_id`, `offer_id`, `seq`, `round`, `fence`); `INFO` "lock denied"; `WARN` "fence lost" (`ride_id`, `driver_id`, `fence`); `WARN` "fenced write affected 0 rows"; `INFO` "activity already applied" (`activity`); `WARN` "reserve paused before write" (`ride_id`, `driver_id`, `until`); `WARN` "pause key unreadable" (fail-open).

## Critérios de aceite

- [ ] PR do núcleo (`repo.go`) aberto na primeira hora, pequeno, com o conteúdo da seção 1 (regra também em `TODO.md`); a B06 rebaseia sobre ele.
- [ ] As 7 activities com nomes exatos do contrato, métodos de `*Activities`.
- [ ] SQL de reserva e de escritas condicionadas idêntico a `database.md` (mais os `SELECT … FOR UPDATE` de serialização).
- [ ] Toda mudança de corrida incrementa `rides.version` e insere na outbox com essa versão, na mesma transação.
- [ ] Retries são idempotentes e **não** duplicam eventos (testado).
- [ ] `ErrDriverTaken`, `ErrFenceLost` e `ErrInvalidState` são `ApplicationError` não retentáveis com tipo igual ao nome.
- [ ] `offer_id = <ride_id>:<seq>`, `offers.seq` e `offers.round` gravados, `DriverOffered` com `seq`, `round` e `distance_m = in.DistanceM` (C01, C02); `rides.status` vai de `REQUESTED` a `MATCHING` na primeira oferta (C10).
- [ ] Lock: `SET NX PX`, renovação por `PEXPIRE` no retry da mesma corrida, release por `release_lock.lua` com dono, fail-open se o Valkey cair.
- [ ] Portão de pausa global com a semântica da seção 10: estado só em `debug:pause_until_ms` (Valkey), ponto de pausa só no `ReserveDriver` entre o lock e o `UPDATE`, poll de 200 ms, ignora cancelamento, extensão e `Close`.
- [ ] Testes de integração da seção "Como testar" passando com `make test-int`.
- [ ] Métricas da tabela registradas e incrementadas nos pontos indicados.

## Como testar

```bash
go test ./internal/ride/activities/... -race -count=1                     # unidade (Gate com PauseStore falso, montagem de payloads)
go test -tags integration ./internal/ride/activities/... -race -count=1 -run 'Matching|Pause|Reserve|Confirm|Expire|Find'
make test-int
```

Ambiente (`repo_testenv_integration_test.go`, prefixo `mt`): `postgres:16` e `valkey/valkey:8.0` via testcontainers; schema: se `../../../db/migrations/001_init.up.sql` existir, aplicá-lo; senão aplicar a constante `mtSchema`, cópia literal do schema de `database.md`. Fixtures inserem motoristas/passageiros/corridas direto por SQL. Relógio falso injetável. `Gate` real sobre o Valkey do container (`NewValkeyPauseStore`) nos testes de pausa; `Pause: nil` nos demais. `Metrics` com um `prometheus.NewRegistry()` por teste (ler valores com `testutil.ToFloat64`).

Testes obrigatórios:

1. **Corrida concorrente**: 2 corridas, 1 motorista, `ReserveDriver` das duas em goroutines com barreira, 50 repetições → exatamente um `Hold`, o outro `ErrDriverTaken`; `drivers.fence` incrementou uma vez; uma única linha em `offers`.
2. **Postgres decide sem Valkey**: mesmo teste com o lock desligado (apague a chave entre as chamadas, ou aponte `Valkey` para um container parado) → ainda exatamente um vencedor; `rm_worker_lock_errors_total` > 0 no caso do Valkey parado.
3. **Lock**: chave `lock:driver:{id}` = `ride_id` com TTL ≈ `LockTTL`; outra corrida com lock em posse → `ErrDriverTaken` + `rm_worker_lock_denied_total` = 1, sem tocar o Postgres; retry da mesma corrida renova o TTL; `release_lock` não apaga lock de outro dono.
4. **Retry de ReserveDriver**: duas chamadas com o mesmo input → mesmo `Hold` (mesmo `Fence`), uma linha em `offers` com `id = <ride>:<seq>`, `seq` e `round` do input, um `DriverOffered` na outbox (payload com `seq`, `round`, `distance_m` = `in.DistanceM`), `rides.version` incrementou uma vez, `rides.status` passou de `REQUESTED` a `MATCHING`.
5. **Fence antigo afeta 0 linhas**: corrida 1 reserva (fence f), `ExpireOffer(hold1)`; corrida 2 reserva (fence f+1); `ConfirmRide(hold1)` → `ErrFenceLost` e `rm_worker_fence_lost_total` = 1; release com `hold1` (via `ExpireOffer` de uma oferta `PENDING` montada à mão com fence f) → `drivers` continua `OFFERED` para a corrida 2.
6. **ConfirmRide idempotente**: duas chamadas → `nil` nas duas, um `DriverAssigned`; motorista `ON_TRIP`, corrida `ASSIGNED` com `driver_id` e `fence`; lock liberado.
7. **Zumbis concorrentes**: duas `ConfirmRide(hold)` simultâneas → ambas `nil`, um único evento (prova do `FOR UPDATE`).
8. **Versões**: `CreateRide` (v1) → `ReserveDriver` (v2, `Seq` 1) → `ExpireOffer` (v3) → `ReserveDriver` (v4, `Seq` 2, mesmo `Round` 1) → `ConfirmRide` (v5); versões na outbox `1..5` estritamente crescentes e iguais a `rides.version` final; retries no meio não mudam a sequência.
9. **FindCandidates**: GEO com 5 motoristas; um com `last_seen` velho, um `ON_TRIP`, um em `Exclude` → devolve os 2 restantes em ordem de distância; `Limit` respeitado.
10. **MarkNoDriver**: aplica, retry sem evento novo; numa corrida `ASSIGNED` → `ErrInvalidState` não retentável.
11. **Pausa (unidade, `PauseStore` falso + relógio falso)**: `Pause(ctx, 2s)` grava `now+2000`; `Wait` bloqueia ~2 s relendo o store a cada `poll`; estender o valor no store durante a espera prolonga; apagar a chave libera; `Close` libera; sem chave ou com valor no passado volta `false` na hora; erro do store volta `false` (fail-open); `ctx` cancelado **não** libera; `rm_worker_pause_blocked_total` e `rm_worker_pause_active` corretos.
12. **Pausa (integração): demonstração do fence com pausa global** (reproduz `temporal.md#pausa-de-debug` com tempos curtos): `Config.LockTTL = 1s`; duas instâncias de `Activities` (pods diferentes) sobre o mesmo Postgres e Valkey, ambas com `Gate` real.
    - Variante principal: `gate.Pause(ctx, 3s)` (grava `debug:pause_until_ms`); A: `ReserveDriver(rideA, d, Seq 1)` numa goroutine com `ctx` cancelado após 100 ms → adquire o lock e para no ponto de pausa (nenhuma linha em `offers`, `drivers.status` ainda `AVAILABLE`); depois de 1,2 s (lock expirado), B, numa instância com `Pause: nil` (simula a reserva que chega ao ponto de pausa só depois do fim; não apague a chave, que é global e liberaria A), chama `ReserveDriver(rideB, d, Seq 1)` → adquire o lock (o de A expirou) e devolve `Hold` com fence f+1. Ao fim da pausa A acorda, faz o `UPDATE`, recebe 0 linhas e devolve `ErrDriverTaken` (não retentável), mesmo com o `ctx` cancelado (escrita com contexto destacado). Asserts: uma única linha em `offers` para `d` (a de B), `drivers.offer_ride = rideB`, um único `DriverOffered`, `rides` de A continua `REQUESTED`, `GET lock:driver:{d}` = `rideB` (o release de A não apagou o lock de B), `rm_worker_pause_blocked_total` = 1, `rm_worker_reserve_total{result="taken"}` = 1.
    - Variante global: B também com o `Gate` real, iniciada aos 1,2 s (ainda dentro da pausa) → B também para no ponto de pausa; ao fim, exatamente um `Hold` e um `ErrDriverTaken` entre A e B, uma linha em `offers`, `drivers.fence` incrementou uma vez, `rm_worker_pause_blocked_total` = 2.
13. **Outras activities não pausam**: com `debug:pause_until_ms` no futuro, `ConfirmRide`, `ExpireOffer`, `CreateRide` e `FindCandidates` terminam sem esperar.

## Armadilhas

- `GEOSEARCH … FROMLONLAT` usa **lng, lat**.
- Sem o `SELECT … FOR UPDATE` inicial, duas tentativas concorrentes de `ConfirmRide` fazem a segunda ver 0 linhas no `UPDATE drivers` e devolver `ErrFenceLost` falso.
- Não emitir evento no caminho "já aplicado"; não incrementar `version` duas vezes (o `UPDATE rides SET status` não toca `version`; só `emit` toca).
- `offer_id` usa `Seq` (por corrida, C01), não `Round`; duas ofertas da mesma rodada têm o mesmo `round` e `seq` diferentes.
- Pausa em memória do processo ou em outra activity (ex.: `ConfirmRide`) não é o contrato: o estado vem do Valkey e o ponto é dentro do `ReserveDriver` (C05).
- `GEOPOS` para calcular `distance_m` não é mais necessário: use `in.DistanceM` (C02).
- Release de lock **depois** do commit e best effort; nunca falhar a activity por causa do Valkey.
- `ErrDriverTaken` precisa ser não retentável, senão o Temporal repete 5 vezes uma disputa perdida.
- Não use `context.WithoutCancel` fora de `pauseCtx`; leituras antes do portão respeitam o `ctx` normal.
- `ZMSCORE` devolve nil para membro ausente: trate como "sem posição recente".
- Erros de domínio com `err.Error()` não importam aqui; o workflow classifica por `ApplicationError.Type()`.
- `expires_at` vai para o payload em RFC 3339 UTC (`time.RFC3339Nano`), não em ms.

## Notas do implementador

