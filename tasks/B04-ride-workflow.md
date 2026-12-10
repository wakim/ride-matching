---
id: B04
title: RideWorkflow (determinístico) e testes com testsuite
track: backend
status: todo
assignee: ""
depends_on: [F02]
contracts: [temporal.md, database.md, events.md, http-api.md]
---

## Contexto

Cada corrida é um `RideWorkflow` do Temporal (ADR-03), do pedido ao pagamento. O workflow **só decide**: mantém a máquina de estados, os timers (oferta, no-show) e responde aos Updates (`answer-offer`, `arrived`, `start`, `complete`, `cancel`, `set-mode`). Todo I/O (Postgres, Valkey, outbox) fica em activities implementadas em paralelo pelas tarefas B05 (matching) e B06 (ciclo). O binário que registra tudo é a B07; quem inicia o workflow e envia Updates é a B08 (Ride API, inclusive `set-mode` a partir de `PUT /v1/rides/{id}/mode`, ver CHANGES.md C11) e o Location Processor (B03).

Esta tarefa roda **em paralelo** com B05 e B06. Por isso o workflow **não importa** `internal/ride/activities`: ele chama activities **pelo nome** (constantes de `internal/contracts/ride`) com os tipos de input/output de `internal/contracts/ride`. Nos testes, as activities são registradas por nome com funções falsas e controladas com `env.OnActivity(...)`.

## Objetivo

Entregar `RideWorkflow` determinístico em `internal/ride/workflow`, fiel ao pseudocódigo de `temporal.md`, com validators sem I/O, handlers que mudam o estado antes de qualquer `ExecuteActivity`/`Await`, timers de oferta e de no-show, compensações de cancelamento, e uma bateria de testes `testsuite` cobrindo os casos de borda.

## Escopo

**Dentro**
- Função `RideWorkflow(ctx workflow.Context, in ride.RideInput) error`.
- Registro dos 6 Updates (com validators) e da Query `state`.
- Opções de activity (padrão, `ReserveDriver` e `ChargePayment`), classificação de erros não retentáveis, re-execução de activities de compensação.
- Testes de unidade com `go.temporal.io/sdk/testsuite` (sem Docker).

**Fora**
- Implementação das activities (B05, B06).
- Registro no worker, `cmd/worker` (B07).
- Início do workflow e envio de Updates via HTTP (B08) ou pelo Processor (B03).
- `ContinueAsNew` (não usado; histórico < 200 eventos).

## Arquivos

Pode criar/alterar somente `internal/ride/workflow/**`:

| Arquivo | Conteúdo |
|---|---|
| `internal/ride/workflow/workflow.go` | `RideWorkflow`, loop de matching, caminho `assigned`, caminho `cancel` |
| `internal/ride/workflow/state.go` | struct `wfState` (estado interno), conversão para `ride.RideState` da Query |
| `internal/ride/workflow/handlers.go` | handlers dos Updates |
| `internal/ride/workflow/validators.go` | validators (funções puras sobre `wfState` + input) |
| `internal/ride/workflow/options.go` | `ActivityOptions`, helper `execMust`, classificação de erros |
| `internal/ride/workflow/*_test.go` | testes (`workflow_test.go`, `validators_test.go`, `cancel_test.go`, …) |

Acréscimos mínimos em `go.mod`/`go.sum` são permitidos (ex.: `github.com/stretchr/testify/mock`).

## Especificação

### 1. Dependências de contrato (F02)

Use **somente** `internal/contracts/ride`, `internal/contracts/events` (se precisar de `LatLng`) e `internal/geo` (haversine). Nomes esperados de F02 (se F02 usou outro identificador, use o de F02; os **valores** string são fixos pelo contrato):

| Constante (F02) | Valor |
|---|---|
| `ride.WorkflowType` | `"RideWorkflow"` |
| `ride.TaskQueue` | `"ride"` |
| `ride.UpdateAnswerOffer`, `UpdateArrived`, `UpdateStart`, `UpdateComplete`, `UpdateCancel`, `UpdateSetMode` | `"answer-offer"`, `"arrived"`, `"start"`, `"complete"`, `"cancel"`, `"set-mode"` |
| `ride.QueryState` | `"state"` |
| `ride.Act*` (15 activities) | `"CreateRide"`, `"FindCandidates"`, `"ReserveDriver"`, `"ExpireOffer"`, `"RejectOffer"`, `"ConfirmRide"`, `"MarkArrived"`, `"MarkStarted"`, `"ReleaseDriver"`, `"CompleteRide"`, `"ChargePayment"`, `"CancelRide"`, `"MarkNoShow"`, `"MarkNoDriver"`, `"SetMode"` |
| tipos de erro (tipo do `ApplicationError`) | `"ErrDriverTaken"`, `"ErrFenceLost"`, `"ErrInvalidState"` (os três de `temporal.md`, ver CHANGES.md C07; constantes de `internal/contracts/ride`) |
| status | `REQUESTED`, `MATCHING`, `ASSIGNED`, `ARRIVED`, `IN_PROGRESS`, `COMPLETED`, `CANCELLED`, `NO_SHOW`, `NO_DRIVER` |
| subestados | `SEARCHING`, `OFFERING`, `CONFIRMING`, `EXPIRING` (CHANGES.md C03) |
| códigos de recusa | `offer_not_current`, `invalid_state`, `too_far` |

Tipos (nomes ilustrativos; use os de F02): `RideInput`, `Timing`, `LatLng`, `FindCandidatesInput{RideID, Pickup, RadiusM, Exclude []int, Limit}`, `Candidate{DriverID, DistanceM}`, `ReserveDriverInput{RideID, DriverID, Round, Seq, ExpiresAt, DistanceM}`, `Hold{OfferID, RideID, DriverID, Fence int64, Round, Seq}`, `MarkArrivedInput{RideID, At}`, `MarkStartedInput{RideID}`, `ReleaseDriverInput{RideID, Hold}`, `CompleteRideInput{RideID, DistM, DurS}`, `CompleteRideOutput{FareCents}`, `ChargePaymentInput{RideID, AmountCents}`, `CancelRideInput{RideID, Reason, DriverID *int}`, `MarkNoShowInput{RideID, DriverID}`, `MarkNoDriverInput{RideID, Rounds}`, `AnswerOfferInput{OfferID, DriverID, Accepted}`, `AnswerOfferResult{Status}`, `ArrivedInput{At}`, `CompleteInput{At, DistM, DurS}`, `CancelInput{Reason}`, `SetModeInput{RideID, Mode}` (activity), `SetModeUpdateInput{Mode}` / resultado `{Mode}` (Update), resultados `{Status}` / `{Status, FareCents}`, `RideState{Status, Sub, Round, CurrentOffer *Hold, DriverID, Mode}` (sem `Version`, CHANGES.md C06).

### 2. `Round` e `Seq` da oferta (contrato, CHANGES.md C01)

O id da oferta é `<ride_id>:<seq>` (`temporal.md`, `database.md`: coluna `offers.seq` e `UNIQUE (ride_id, seq)`). Uma rodada de busca tenta **vários** candidatos, então:

- `searchRound` (1..`MaxRounds`) só escolhe o raio; vai em `ReserveDriverInput.Round` e é o `Round` exposto em `RideState.Round`.
- `seq` é um contador do workflow por corrida, **incrementado antes de cada chamada a `ReserveDriver`** (inclusive quando a chamada termina em `ErrDriverTaken`; buracos na sequência são normais). Vai em `ReserveDriverInput.Seq` e, portanto, em `Hold.Seq`, `offers.seq`, `offer_id` e `DriverOffered.seq`.
- `ReserveDriverInput.DistanceM` = `Candidate.DistanceM` devolvido por `FindCandidates` (CHANGES.md C02).
- Nunca reutilize um `seq`.

### 3. Estado interno (`state.go`)

```go
type wfState struct {
    in              ride.RideInput
    status          string        // ride.Status* ou internos abaixo
    sub             string        // SEARCHING | OFFERING | CONFIRMING | EXPIRING (contrato, C03)
    searchRound     int
    seq             int           // contador de ofertas por corrida (C01)
    mode            string        // "auto" | "manual"; inicial "auto"
    tried           []int         // ordem de tentativa (determinística); vira Exclude
    current         *ride.Hold    // oferta pendente
    answerResult    string        // ASSIGNED | REJECTED | LOST, preenchido pelo handler answer-offer
    assigned        *ride.Hold    // hold confirmado (motorista ON_TRIP)
    cancelRequested bool
    cancelReason    string
    completeIn      *ride.CompleteInput
    fareCents       int
    handlerErr      error         // erro fatal vindo de um handler (activity esgotada)
    fatalErr        error         // erro fatal do loop principal (handlers devolvem para o chamador)
}
```

Status internos (nunca gravados no banco, aparecem só na Query): `ARRIVING`, `STARTING`, `COMPLETING`, `CANCELLING`. O subestado `EXPIRING` é do contrato (C03): o loop decidiu expirar e nenhum aceite passa mais.

`s.status` começa em `REQUESTED` e só vira `MATCHING` quando o primeiro `ReserveDriver` devolve um `Hold` (espelha `rides.status`, CHANGES.md C10).

Query `state` devolve `ride.RideState{Status: s.status, Sub: s.sub, Round: s.searchRound, CurrentOffer: s.current, DriverID: s.assigned.DriverID (0 se nil), Mode: s.mode}`. Não há `Version` (CHANGES.md C06): o workflow não conhece `rides.version`; o painel usa a versão do banco.

### 4. Opções de activity (`options.go`)

```go
var nonRetryable = []string{ride.ErrTypeDriverTaken, ride.ErrTypeFenceLost, ride.ErrTypeInvalidState} // "ErrDriverTaken", "ErrFenceLost", "ErrInvalidState"

func defaultAO() workflow.ActivityOptions {
    return workflow.ActivityOptions{
        TaskQueue:              ride.TaskQueue,
        StartToCloseTimeout:    5 * time.Second,
        ScheduleToCloseTimeout: 20 * time.Second,
        RetryPolicy: &temporal.RetryPolicy{
            InitialInterval:        200 * time.Millisecond,
            BackoffCoefficient:     2,
            MaximumAttempts:        5,
            NonRetryableErrorTypes: nonRetryable,
        },
    }
}

// ReserveDriver cobre a pausa de debug (temporal.md, CHANGES.md C05).
func reserveAO() workflow.ActivityOptions {
    o := defaultAO()
    o.StartToCloseTimeout = 60 * time.Second
    o.ScheduleToCloseTimeout = 90 * time.Second
    return o
}

func chargeAO() workflow.ActivityOptions {
    o := defaultAO()
    o.ScheduleToCloseTimeout = 10 * time.Minute
    o.RetryPolicy.MaximumAttempts = 0        // ilimitado (limitado pelo ScheduleToClose)
    o.RetryPolicy.MaximumInterval = 30 * time.Second
    return o
}

func isType(err error, typ string) bool {
    var ae *temporal.ApplicationError
    return errors.As(err, &ae) && ae.Type() == typ
}
```

Os erros `ErrDriverTaken` e `ErrFenceLost` chegam ao workflow embrulhados em `*temporal.ActivityError`; `errors.As` desembrulha.

**`execMust`** (re-execução de activities cujo resultado o workflow precisa conhecer para não deixar motorista preso):

```go
// Executa a activity; se falhar com erro retentável depois de esgotar a RetryPolicy,
// dorme 2 s (workflow.Sleep) e executa de novo, até 3 execuções no total.
// Erros não retentáveis (lista acima) voltam imediatamente.
func execMust(ctx workflow.Context, name string, in any, out any) error
```

Use `execMust` para: `CreateRide`, `ReserveDriver` (com `reserveAO`), `ExpireOffer`, `RejectOffer`, `ConfirmRide`, `MarkArrived`, `MarkStarted`, `ReleaseDriver`, `CompleteRide`, `CancelRide`, `MarkNoShow`, `MarkNoDriver`, `SetMode`. Como toda activity é idempotente (B05/B06), re-executar é seguro: a re-execução encontra o efeito já aplicado e devolve o mesmo resultado. **Não** use para `FindCandidates` (erro → rodada sem candidatos) nem `ChargePayment` (política própria, `chargeAO`).

A pausa de debug (C05) não exige nada do workflow: ela segura só o `ReserveDriver` (máx. 60 s, dentro do `StartToClose` de 60 s); a reserva atrasada termina com `ErrDriverTaken` e o loop segue para o próximo candidato.

Se `execMust` falhar de vez num ponto sem alternativa (ex.: `CreateRide`, `CompleteRide`, `CancelRide`), o workflow termina com esse erro (falha visível no Temporal UI, log `ERROR` com `ride_id`).

### 5. Registro (início do workflow, antes de qualquer activity)

1. `ctx = workflow.WithActivityOptions(ctx, defaultAO())`.
2. `s.status = REQUESTED`.
3. `workflow.SetQueryHandler(ctx, ride.QueryState, ...)`.
4. `workflow.SetUpdateHandlerWithOptions(ctx, name, handler, workflow.UpdateHandlerOptions{Validator: v})` para os 6 Updates.
5. `s.mode = "auto"` (o modo inicial de `rides.mode`).

Registrar **antes** de `CreateRide`: um `cancel` pode chegar logo depois do start.

### 6. Validators (`validators.go`, sem I/O, sem mutação)

Recusa = `errors.New(codigo)` com `Error()` exatamente igual ao código. A ordem das checagens importa (estado antes de distância).

| Update | Recusa `offer_not_current` / `invalid_state` quando | Recusa `too_far` quando |
|---|---|---|
| `answer-offer` | `s.status != MATCHING` **ou** `s.sub != OFFERING` (inclui `CONFIRMING` e `EXPIRING`) **ou** `s.cancelRequested` **ou** `s.current == nil` **ou** `in.OfferID != s.current.OfferID` **ou** `in.DriverID != s.current.DriverID` → `offer_not_current` (C03) | — |
| `arrived` | `s.status != ASSIGNED` → `invalid_state` | `geo.Haversine(in.At, s.in.Pickup) > s.in.Timing.ArrivalTolM` |
| `start` | `s.status != ARRIVED` → `invalid_state` | — |
| `complete` | `s.status != IN_PROGRESS` → `invalid_state` | `geo.Haversine(in.At, s.in.Dest) > s.in.Timing.ArrivalTolM` |
| `cancel` | `s.status` fora de {`REQUESTED`, `MATCHING`, `ASSIGNED`, `ARRIVED`} → `invalid_state` (inclui `CANCELLING`, `ARRIVING`, `STARTING`, `IN_PROGRESS`, `COMPLETING` e terminais) | — |
| `set-mode` | `s.status` terminal (`COMPLETED`, `CANCELLED`, `NO_SHOW`, `NO_DRIVER`) **ou** `in.Mode` fora de {`auto`, `manual`} → `invalid_state` | — |

Observações:
- `s.cancelRequested` no validator de `answer-offer` é necessário porque o cancelamento **não** muda `sub` (o loop é quem expira a oferta). Sem isso, um aceite depois do cancelamento seria aceito.
- UpdateIDs são escolhidos pelo chamador (`OfferID`, `{ride_id}:arrived`, `{ride_id}:start`, `{ride_id}:complete`, `{ride_id}:cancel`, `{ride_id}:mode:{n}`); o Temporal deduplica por UpdateID, então o handler não precisa deduplicar.

### 7. Handlers (`handlers.go`)

Regra 1 de `temporal.md`: **a primeira linha muda o estado**, antes de qualquer `ExecuteActivity`/`Await`. Regra 2: o handler só retorna depois do efeito.

```text
answer-offer(in):
    s.sub = CONFIRMING                      # primeira linha; o timer da oferta não expira mais
    hold = *s.current
    if in.Accepted:
        err = execMust(ConfirmRide, hold)
        if err == nil:
            s.assigned = &hold
            if !s.cancelRequested: s.status = ASSIGNED
            s.answerResult = ASSIGNED
        elif isType(err, "ErrFenceLost"):
            err = execMust(ExpireOffer, hold)  # C04: oferta PENDING → EXPIRED, OfferExpired; soltura afeta 0 linhas
            if err != nil: s.handlerErr = err; s.sub = SEARCHING; return err
            s.answerResult = LOST
        else:
            s.handlerErr = err; s.sub = SEARCHING; return err   # workflow vai falhar (ver loop)
    else:
        err = execMust(RejectOffer, hold)
        if err != nil: s.handlerErr = err; s.sub = SEARCHING; return err
        s.answerResult = REJECTED
    s.sub = SEARCHING                       # libera o loop
    return {Status: s.answerResult}

arrived(in):
    s.status = ARRIVING
    err = execMust(MarkArrived, {RideID, At: in.At})
    if err: s.status = ASSIGNED; return err
    s.status = ARRIVED
    return {Status: ARRIVED}

start():
    s.status = STARTING
    err = execMust(MarkStarted, {RideID})
    if err: s.status = ARRIVED; return err
    s.status = IN_PROGRESS
    return {Status: IN_PROGRESS}

complete(in):                               # temporal.md regra 5, CHANGES.md C08
    s.status = COMPLETING; s.completeIn = &in
    err = execMust(ReleaseDriver, {RideID, Hold: *s.assigned})
    if err: s.fatalErr = err; return err
    out, err = execMust(CompleteRide, {RideID, DistM: in.DistM, DurS: in.DurS})
    if err: s.fatalErr = err; return err
    s.fareCents = out.FareCents; s.status = COMPLETED   # libera o corpo para o ChargePayment
    return {Status: COMPLETED, FareCents: s.fareCents}  # responde antes do ChargePayment

cancel(in):
    s.cancelRequested = true; s.cancelReason = in.Reason; s.status = CANCELLING
    Await(s.status == CANCELLED || s.fatalErr != nil)        # o loop compensa e chama CancelRide
    if s.fatalErr: return s.fatalErr
    return {Status: CANCELLED}

set-mode(in):                               # temporal.md regra 6, CHANGES.md C11
    prev = s.mode; s.mode = in.Mode                  # primeira linha
    err = execMust(SetMode, {RideID, Mode: in.Mode})   # rides.mode, ride:{id}:mode, RideModeChanged
    if err: s.mode = prev; return err
    return {Mode: in.Mode}
```

`answer-offer`, `arrived`, `start`, `complete` e `set-mode` executam as activities **dentro do handler** (o contrato manda `complete` responder depois de `ReleaseDriver` + `CompleteRide`). `cancel` só sinaliza; o **loop principal** executa a compensação e `CancelRide` (compensações ficam num lugar só). `ChargePayment` roda no corpo principal, depois da resposta do `complete`.

### 8. Loop principal (`workflow.go`)

```text
execMust(CreateRide, in)                    # falha → return err
# s.status continua REQUESTED até a primeira reserva (C10)
if s.cancelRequested: goto cancel

for s.searchRound = 1 .. Timing.MaxRounds:
    if s.cancelRequested: goto cancel
    s.sub = SEARCHING
    radius = Timing.SearchRadiiM[min(s.searchRound-1, len-1)]
    cands, err = ExecuteActivity(FindCandidates, {RideID, Pickup, RadiusM: radius,
                                                  Exclude: copy(s.tried), Limit: 10})
    if err: log WARN; cands = []
    if len(cands) == 0:                     # C09/C30: espera RoundBackoff (3 s / TIME_WARP), exceto na última rodada
        if s.searchRound < Timing.MaxRounds:
            AwaitWithTimeout(Timing.RoundBackoff, s.cancelRequested)   # interrompível pelo cancel
        continue
    for cand in cands:
        if s.cancelRequested: goto cancel
        s.tried = append(s.tried, cand.DriverID)
        s.seq++                             # C01: seq por corrida
        expiresAt = workflow.Now(ctx).Add(Timing.OfferTimeout)
        hold, err = execMust(ReserveDriver /* reserveAO */, {RideID, DriverID: cand.DriverID,
                             Round: s.searchRound, Seq: s.seq, ExpiresAt: expiresAt,
                             DistanceM: cand.DistanceM})
        if err: continue                    # ErrDriverTaken (esperado) ou falha esgotada (log WARN)
        if s.status == REQUESTED: s.status = MATCHING   # ReserveDriver gravou MATCHING (C10)
        s.current = &hold; s.sub = OFFERING; s.answerResult = ""
        wait = max(0, expiresAt - workflow.Now(ctx))
        _ = AwaitWithTimeout(wait, s.sub != OFFERING || s.cancelRequested)
        if s.sub == OFFERING:               # timer venceu OU cancel chegou (inclusive durante a reserva)
            s.sub = EXPIRING                # síncrono (C03): aceite posterior recebe offer_not_current
            execMust(ExpireOffer, hold)     # falha esgotada → s.fatalErr; return
            s.current = nil
            if s.cancelRequested: goto cancel
            continue
        Await(s.sub != CONFIRMING)          # handler terminou ConfirmRide(+ExpireOffer se LOST)/RejectOffer
        s.current = nil
        if s.handlerErr: s.fatalErr = s.handlerErr; return s.fatalErr
        switch s.answerResult:
            ASSIGNED: if s.cancelRequested: goto cancel   # cancel em CONFIRMING: compensa
                      goto assigned
            LOST:     continue                            # o handler já chamou ExpireOffer (C04)
            REJECTED: continue
    # fim da rodada sem sucesso (sem backoff: só rodada sem candidatos espera)
if s.cancelRequested: goto cancel
execMust(MarkNoDriver, {RideID, Rounds: Timing.MaxRounds})
s.status = NO_DRIVER; s.sub = ""
goto end

assigned:
    s.sub = ""
    Await(s.status == ARRIVED || s.cancelRequested)    # ARRIVING é tratado no handler
    if s.cancelRequested: goto cancel
    ok = AwaitWithTimeout(Timing.ArrivalWait, s.status != ARRIVED || s.cancelRequested)
    if !ok:                                            # no-show
        s.status = NO_SHOW                             # síncrono: start/cancel passam a invalid_state
        execMust(ReleaseDriver, {RideID, Hold: *s.assigned})
        execMust(MarkNoShow, {RideID, DriverID: s.assigned.DriverID})
        goto end
    if s.cancelRequested: goto cancel
    Await(s.status == COMPLETED || s.cancelRequested || s.fatalErr != nil)  # o handler complete faz ReleaseDriver + CompleteRide
    if s.fatalErr: return s.fatalErr
    if s.cancelRequested: goto cancel                  # possível se start falhou e voltou a ARRIVED
    # COMPLETED: o handler já respondeu; ChargePayment no corpo principal (C08)
    ExecuteActivity(ctxCharge, ChargePayment, {RideID, AmountCents: s.fareCents})   # chargeAO
    goto end

cancel:
    s.status = CANCELLING (se ainda não estiver)
    var driverID *int
    if s.assigned != nil:
        execMust(ReleaseDriver, {RideID, Hold: *s.assigned}); driverID = &s.assigned.DriverID
    execMust(CancelRide, {RideID, Reason: s.cancelReason, DriverID: driverID})
    s.status = CANCELLED
    goto end

end:
    workflow.Await(ctx, func() bool { return workflow.AllHandlersFinished(ctx) })
    return nil   (ou s.fatalErr)
```

Pontos obrigatórios:

- **Regra do CONFIRMING / EXPIRING** (C03): o timer só expira a oferta se `s.sub` ainda for `OFFERING` quando o loop acordar. Se o aceite chegou antes (mesmo no último instante), o handler já pôs `CONFIRMING` e o loop espera o resultado. Se o loop acordou com `OFFERING`, ele põe `EXPIRING` **na mesma task**, antes de agendar `ExpireOffer`; um aceite que chegue enquanto `ExpireOffer` roda (ou depois) é recusado com `offer_not_current` pelo validator.
- **Cancel em OFFERING**: o validator aceita (status `MATCHING`); a partir desse instante o validator de `answer-offer` recusa aceites (`cancelRequested`, C03); o loop acorda, expira a oferta (`OfferExpired`), e cancela **sem** `ReleaseDriver` (`DriverID = nil`); `RideCancelled.driver_id` é omitido (C12).
- **Cancel em REQUESTED** (antes da primeira oferta, inclusive durante o `RoundBackoff`): o `AwaitWithTimeout` acorda e o loop cancela sem motorista.
- **Cancel em CONFIRMING**: o validator aceita (status `MATCHING`); o aceite em voo termina. Se `ConfirmRide` venceu, o handler `answer-offer` responde `ASSIGNED` (é verdade) mas não muda `status` para `ASSIGNED`; o loop compensa com `ReleaseDriver` + `CancelRide{DriverID: &id}` e o `cancel` responde `CANCELLED`. Se deu `LOST`, cancela sem motorista.
- **Cancel em ASSIGNED/ARRIVED**: `ReleaseDriver` + `CancelRide{DriverID}`.
- **No-show**: timer de `ArrivalWait` conta a partir de `ARRIVED`; `start` antes do fim cancela o no-show.
- **Conclusão** (C08): o handler `complete` executa `ReleaseDriver` → `CompleteRide` e responde (com `FareCents`); depois o corpo principal executa `ChargePayment`, que pode ficar em retry até 10 min sem segurar a resposta HTTP. O workflow só termina depois de `ChargePayment`.
- **Modo** (C11): `set-mode` pode chegar em qualquer status não terminal; o workflow não usa o modo para decidir nada (quem lê é o Processor, via `ride:{id}:mode`), só o expõe na Query.
- Sempre esperar `AllHandlersFinished` antes de retornar (o SDK avisa sobre handlers inacabados).
- `Exclude` é uma **cópia** de `s.tried` no momento da chamada.

### 9. Determinismo

- Só `workflow.Now`, `workflow.Sleep`, `workflow.AwaitWithTimeout`, `workflow.NewTimer`; nada de `time.Now`, `time.Sleep`, goroutines nativas, `rand`, mapas iterados para decidir ordem, I/O ou variáveis globais mutáveis.
- Logs via `workflow.GetLogger(ctx)` com `ride_id` (e `driver_id`/`offer_id` quando houver).
- Sem métricas Prometheus aqui (o histograma de matching é observado nas activities, B05).

## Métricas e logs

- Nenhuma métrica Prometheus no workflow (replay geraria contagens duplicadas). Métricas de matching ficam em B05 (`rm_ride_matching_seconds`, `rm_worker_offers_total{result}`, etc.).
- Logs (`workflow.GetLogger`, replay-safe): `INFO` em cada transição de status (`ride_id`, `from`, `to`); `INFO` por oferta (`offer_id`, `driver_id`, `seq`, `round`, `result` ∈ `assigned|rejected|lost|expired|taken`); `INFO` em `set-mode` (`mode`); `WARN` quando `FindCandidates` falha ou `ReserveDriver` esgota; `ERROR` em `fatalErr`.

## Critérios de aceite

- [ ] `RideWorkflow` registrado por nome `RideWorkflow` funciona com activities registradas **só por nome** (nenhum import de `internal/ride/activities`).
- [ ] Os 6 Updates (inclusive `set-mode`) e a Query `state` registrados antes de `CreateRide`.
- [ ] Validators sem I/O, códigos exatos (`offer_not_current`, `invalid_state`, `too_far`) em `err.Error()`.
- [ ] Todo handler muda o estado na primeira linha; `complete` responde depois de `ReleaseDriver` + `CompleteRide` e antes de `ChargePayment`; `cancel` só retorna depois de `CancelRide`.
- [ ] `ReserveDriverInput.Seq` = contador por corrida (C01), `Round` = rodada de busca (raio), `DistanceM` do candidato (C02).
- [ ] `s.status` fica `REQUESTED` até o primeiro `Hold` (C10); `RoundBackoff` entre rodadas sem candidatos (C09).
- [ ] Validator de `answer-offer` recusa em `CONFIRMING`, `EXPIRING` e com cancelamento pedido (C03); `LOST` chama `ExpireOffer` antes de responder (C04).
- [ ] Opções de activity exatamente como em `temporal.md`: padrão 5 s / 20 s; `ReserveDriver` 60 s / 90 s; `ChargePayment` com 10 min e tentativas ilimitadas; não retentáveis `ErrDriverTaken`, `ErrFenceLost`, `ErrInvalidState`.
- [ ] Query `state` sem `Version`, com `Mode` (C06).
- [ ] Testes `testsuite` cobrindo todos os cenários de "Como testar", passando com `go test ./internal/ride/workflow/... -race`.
- [ ] `golangci-lint` limpo; nenhum uso de `time.Now`/`time.Sleep`/`go` no pacote (exceto testes).

## Como testar

```bash
go test ./internal/ride/workflow/... -race -count=1
make lint
```

Estrutura sugerida: `testsuite.WorkflowTestSuite` + `env := s.NewTestWorkflowEnvironment()`. Registre cada activity por nome com uma função de assinatura correta (o corpo nunca roda):

```go
env.RegisterActivityWithOptions(func(context.Context, ride.ReserveDriverInput) (ride.Hold, error) { panic("mock") },
    activity.RegisterOptions{Name: ride.ActReserveDriver})
env.OnActivity(ride.ActReserveDriver, mock.Anything, mock.Anything).Return(holdA, nil).Once()
```

Envie Updates com `env.RegisterDelayedCallback(func(){ env.UpdateWorkflow(name, updateID, &testsuite.TestUpdateCallback{OnAccept, OnReject, OnComplete}, args...) }, d)`. Erros não retentáveis nos mocks: `temporal.NewNonRetryableApplicationError("x", "ErrFenceLost", nil)`. Use `Timing{OfferTimeout: 10s, MaxRounds: 3, SearchRadiiM: []float64{1000, 2000}, ArrivalWait: 300s, ArrivalTolM: 100, RoundBackoff: 3s}`.

Cenários obrigatórios (um `Test*` cada):

1. **Caminho feliz**: `FindCandidates → [A]`, `ReserveDriver → holdA` (input com `Round=1`, `Seq=1`, `DistanceM` do candidato); aceite em 2 s → `ASSIGNED`; `arrived` (a 20 m do embarque) → `ARRIVED`; `start` → `IN_PROGRESS`; `complete{At: destino, DistM: 5000, DurS: 600}` → `{COMPLETED, FareCents: 2150}` (mock de `CompleteRide` devolve 2150). Verificar ordem das chamadas `ReleaseDriver` → `CompleteRide` → `ChargePayment{AmountCents: 2150}` (gravar ordem num slice dentro dos `.Run(...)`), e workflow termina sem erro.
2. **Timeout e próximo candidato**: `[A, B]`; sem resposta → `ExpireOffer(holdA)` em `OfferTimeout`; `ReserveDriver` de B com `Seq = 2` e `Round = 1` (mesma rodada); aceite de B → `ASSIGNED`.
3. **Aceite no último instante x timer**: aceite em `OfferTimeout - 1ms` → `ASSIGNED` e `ExpireOffer` **nunca** chamado. Variante: aceite em `OfferTimeout + 1ms` → recusado `offer_not_current`, `ExpireOffer` chamado uma vez.
4. **Recusa**: `Accepted=false` → resultado `REJECTED`, `RejectOffer(holdA)` uma vez, segue para B.
5. **LOST** (C04): `ConfirmRide` → `ErrFenceLost` → `ExpireOffer(holdA)` chamado **antes** de o Update responder `LOST` (ordem gravada nos `.Run`); `ReserveDriver(B)` com `Seq = 2` em seguida.
6. **Motorista tomado**: `ReserveDriver(A)` → `ErrDriverTaken`; `ReserveDriver(B)` com `Seq = 2`; nenhum `ExpireOffer` para A; Query mostra `Status=REQUESTED` enquanto nenhum `Hold` foi obtido.
7. **Cancel durante OFFERING**: cancel em 3 s → `ExpireOffer(holdA)`, `CancelRide{DriverID: nil}`, sem `ReleaseDriver`; resposta `CANCELLED`; aceite posterior → `offer_not_current`.
7b. **Aceite depois do cancel, antes de o loop expirar** (C03): `ExpireOffer` mock com `.After(2*time.Second)`; cancel em 3 s e aceite da oferta atual em 3 s + 1 ms → aceite recusado `offer_not_current` pelo validator (`cancelRequested`), `ConfirmRide` **nunca** chamado.
8. **Cancel durante CONFIRMING**: `ConfirmRide` mock com `.After(2*time.Second)`; cancel enviado 1 s depois do aceite → aceite responde `ASSIGNED`, cancel responde `CANCELLED`, chamadas `ReleaseDriver(holdA)` e `CancelRide{DriverID: &A}`.
9. **Cancel em ASSIGNED** (e variante em `ARRIVED`): `ReleaseDriver` + `CancelRide{DriverID: &A}`.
10. **No-show**: `arrived` e nada mais → após `ArrivalWait`, `ReleaseDriver` e `MarkNoShow{DriverID: A}`; `start` enviado depois → `invalid_state`.
11. **Sem motorista**: `FindCandidates` vazio em todas as rodadas → `MarkNoDriver{Rounds: 3}`; raios recebidos `1000, 2000, 2000` (último repetido); chamadas de `FindCandidates` em `t = 0, 3 s, 6 s` (`RoundBackoff`, C09) e `MarkNoDriver` logo em seguida, em `t = 6 s` (sem espera depois da última rodada, C30; `env.Now()`); Query mostra `Status=REQUESTED` durante toda a busca (C10). Variante com candidatos: `Exclude` da rodada 2 contém os tentados da rodada 1 e não há espera entre rodadas com candidatos.
12. **Updates duplicados por UpdateID**: o mesmo aceite (mesmo `UpdateID = offer_id`) enviado duas vezes → `ConfirmRide` executado uma vez (`.Once()`), ambos recebem `ASSIGNED`. O mesmo para `{ride_id}:complete`. Se a versão do `testsuite` não deduplicar por UpdateID, registre em "Notas do implementador" e deixe o teste equivalente para a integração da B08 (dev server).
13. **Validators** (tabela em `validators_test.go`, chamando as funções puras): `arrived` a 150 m → `too_far`; `arrived` em `MATCHING` → `invalid_state`; `start` em `ASSIGNED` → `invalid_state`; `complete` longe → `too_far`; `complete` em `ARRIVED` → `invalid_state`; `cancel` em `IN_PROGRESS`/`CANCELLING`/`COMPLETED` → `invalid_state`; `cancel` em `REQUESTED` → aceito; `answer-offer` com `OfferID` ou `DriverID` errados, com `sub = CONFIRMING/EXPIRING`, ou com `cancelRequested` → `offer_not_current`; `set-mode` em `COMPLETED`/`NO_DRIVER` ou com modo inválido → `invalid_state`.
14. **Query `state`**: durante a oferta devolve `Status=MATCHING, Sub=OFFERING, CurrentOffer=holdA, Mode="auto"` (a struct não tem `Version`).
15. **Falha esgotada de `ExpireOffer`** (mock devolve erro retentável sempre) → 3 execuções e workflow termina com erro.
16. **Aceite durante EXPIRING** (C03): sem resposta até `OfferTimeout`; `ExpireOffer` mock com `.After(2*time.Second)`; aceite enviado em `OfferTimeout + 500ms` (com `ExpireOffer` em execução) → `offer_not_current`, Query mostra `Sub=EXPIRING` nesse intervalo, `ConfirmRide` nunca chamado.
17. **`complete` responde antes do pagamento** (C08): `ChargePayment` mock com `.After(30*time.Second)` → o callback `OnComplete` do Update `complete` recebe `{COMPLETED, 2150}` antes de `ChargePayment` terminar (comparar `env.Now()` no callback com o fim do mock); workflow só termina depois.
18. **`set-mode`**: Update `set-mode{Mode:"manual"}` com UpdateID `{ride_id}:mode:1` em `ASSIGNED` → `SetMode{RideID, Mode:"manual"}` chamado uma vez, resposta `{Mode:"manual"}`, Query `Mode="manual"`; segundo Update `{ride_id}:mode:2` com `auto` → nova chamada; `SetMode` com erro esgotado → resposta com erro e Query volta ao modo anterior.
19. **`ReserveDriver` com opções próprias**: o teste confere (via `env.SetOnActivityStartedListener` ou inspeção de `activity.GetInfo` no mock) `StartToCloseTimeout = 60s` e `ScheduleToCloseTimeout = 90s` para `ReserveDriver`, 5 s / 20 s para as demais.

## Armadilhas

- **Não** mudar `sub` no handler de `cancel`: o loop é quem decide expirar. Mas o validator de `answer-offer` precisa olhar `cancelRequested`.
- **Ordem na mesma workflow task**: quando o timer e o Update chegam juntos, o SDK entrega o Update ao handler antes de o loop retomar; por isso o teste 3 com `-1ms` deve dar `ASSIGNED`. Não "consertar" isso com lógica extra.
- Esquecer de pôr `EXPIRING` antes de `ExpireOffer` permite aceitar uma oferta já expirada.
- `AwaitWithTimeout` com duração ≤ 0 retorna imediatamente; calcule `wait` a partir de `expiresAt` (a reserva pode ter demorado).
- `execMust` usa `workflow.Sleep`, nunca `time.Sleep`.
- Passar `s.tried` sem copiar: o slice pode ser alterado depois e o histórico guarda o valor serializado mesmo assim, mas evite aliasing.
- `ChargePayment` com `defaultAO` falharia em 20 s; use `chargeAO`. `ReserveDriver` com `defaultAO` estouraria durante a pausa de debug (35 s); use `reserveAO`.
- Pôr `s.status = MATCHING` logo depois de `CreateRide` contradiz `rides.status` (C10); só depois do primeiro `Hold`.
- Chamar `ChargePayment` dentro do handler `complete` atrasaria a resposta HTTP por até 10 min (C08).
- Não guarde `Version` na Query nem tente inferir `rides.version` (C06).
- Não retorne do workflow com handlers em andamento; use `AllHandlersFinished`.
- `OnActivity` com nome string exige a activity registrada com esse nome; sem isso o teste falha com "activity not registered".
- Não importar `internal/ride/activities` (criaria dependência com B05/B06 e quebraria o paralelismo).

## Notas do implementador

