# Contrato: Temporal

Tipos e constantes Go em `internal/contracts/ride`. Workflow em `internal/ride/workflow`, activities em `internal/ride/activities`, registro em `cmd/worker`.

## Identificação

| Item | Valor |
|---|---|
| Namespace | `default` |
| Task queue | `ride` |
| Workflow type | `RideWorkflow` |
| WorkflowID | `ride-{ride_id}` |
| ID reuse policy | `WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE` |
| ID conflict policy | `WORKFLOW_ID_CONFLICT_POLICY_FAIL` (o chamador trata `WorkflowExecutionAlreadyStarted` como sucesso) |

## Input

```go
type RideInput struct {
    RideID      string
    PassengerID int
    Pickup      LatLng
    Dest        LatLng
    Timing      Timing
}
type Timing struct {
    OfferTimeout   time.Duration // OFFER_TIMEOUT_S / TIME_WARP
    MaxRounds      int           // MAX_ROUNDS
    SearchRadiiM   []float64     // SEARCH_RADII_M; rodada i usa min(i, len-1)
    ArrivalWait    time.Duration // ARRIVAL_WAIT_S / TIME_WARP
    ArrivalTolM    float64       // 100: tolerância dos validators de arrived/complete
    RoundBackoff   time.Duration // 3s / TIME_WARP: espera entre rodadas sem candidatos
}
```

A Ride API monta o `Timing` a partir das suas variáveis de ambiente (ver `config.md`).

## Estados

`Status` (igual a `rides.status`): `REQUESTED → MATCHING → ASSIGNED → ARRIVED → IN_PROGRESS → COMPLETED`, terminais `CANCELLED`, `NO_SHOW`, `NO_DRIVER`.

Subestado durante a busca (`REQUESTED`/`MATCHING`): `SEARCHING`, `OFFERING` (oferta pendente), `CONFIRMING` (aceite ou recusa em processamento), `EXPIRING` (o loop está expirando a oferta). `rides.status` fica `REQUESTED` até a primeira oferta.

## Updates

Todos com validator **sem I/O** (só lê o estado do workflow). Recusa do validator = erro com código em `err.Error()` exatamente igual à coluna "Código de recusa".

| Update | Input | Resultado | Validator aceita se | Código de recusa | UpdateID |
|---|---|---|---|---|---|
| `answer-offer` | `{OfferID string, DriverID int, Accepted bool}` | `{Status: "ASSIGNED" \| "REJECTED" \| "LOST"}` | `Sub == OFFERING`, sem cancelamento pedido, e `OfferID` e `DriverID` iguais à oferta atual | `offer_not_current` | `OfferID` |
| `arrived` | `{At LatLng}` | `{Status: "ARRIVED"}` | `Status == ASSIGNED` e `haversine(At, Pickup) <= ArrivalTolM` | `invalid_state` / `too_far` | `{ride_id}:arrived` |
| `start` | `{}` | `{Status: "IN_PROGRESS"}` | `Status == ARRIVED` | `invalid_state` | `{ride_id}:start` |
| `complete` | `{At LatLng, DistM float64, DurS float64}` | `{Status: "COMPLETED", FareCents int}` | `Status == IN_PROGRESS` e `haversine(At, Dest) <= ArrivalTolM` | `invalid_state` / `too_far` | `{ride_id}:complete` |
| `cancel` | `{Reason string}` | `{Status: "CANCELLED"}` | `Status` em `REQUESTED`, `MATCHING`, `ASSIGNED`, `ARRIVED` | `invalid_state` | `{ride_id}:cancel` |
| `set-mode` | `{Mode string}` (`auto` \| `manual`) | `{Mode}` | `Status` não terminal; `Mode` válido | `invalid_state` / `invalid_mode` | `{ride_id}:mode:{n}` (n = contador do chamador; o modo pode mudar várias vezes) |

Regras dos handlers:

1. A primeira linha de cada handler muda o estado de forma síncrona (`Sub = CONFIRMING`, `Status = CANCELLING` interno etc.) **antes** de qualquer `ExecuteActivity` ou `Await`.
2. O handler espera o efeito terminar (`workflow.Await`) e só então retorna, para que a resposta HTTP reflita o resultado.
3. `answer-offer` com `Accepted=true`: `ConfirmRide`; `ErrFenceLost` → `ExpireOffer` (marca a oferta `EXPIRED`; a soltura afeta 0 linhas, como esperado) e resultado `LOST`; o loop segue para o próximo candidato.
4. `answer-offer` com `Accepted=false`: `RejectOffer` → `REJECTED`.
5. `complete` responde depois de `ReleaseDriver` e `CompleteRide` (status `COMPLETED` e tarifa gravados). `ChargePayment` roda depois, no corpo principal.
6. `set-mode`: activity `SetMode` e responde.

## Query

`state` → `RideState{Status, Sub, Round, CurrentOffer *Hold, DriverID int, Mode string}` (para debug).

## Fluxo do workflow (pseudocódigo)

```text
CreateRide
seq = 0
for round in 1..MaxRounds:
    Sub = SEARCHING
    cands = FindCandidates(pickup, radius(round), exclude=tried)
    if cands empty:
        if round < MaxRounds: Sleep(RoundBackoff)
        continue
    for cand in cands:
        if cancelRequested: goto cancel
        tried += cand.DriverID; seq += 1
        hold, err = ReserveDriver(ride, cand.DriverID, round, seq, expires_at = now + OfferTimeout, cand.DistanceM)
        if err == ErrDriverTaken: continue
        Sub = OFFERING; current = hold
        timerFired = false; start timer(OfferTimeout) -> timerFired = true
        Await(timerFired || Sub != OFFERING || cancelRequested)
        if Sub == OFFERING:              # ninguém respondeu, ou cancelamento chegou
            Sub = EXPIRING               # síncrono: a partir daqui o validator recusa aceites
            ExpireOffer(hold)
            if cancelRequested: goto cancel
            continue
        Await(Sub != CONFIRMING)         # handler terminou ConfirmRide/RejectOffer
        if Status == ASSIGNED: goto assigned
        # REJECTED ou LOST: próximo candidato
    if cancelRequested: goto cancel
MarkNoDriver; return

assigned:
    Await(Status in {ARRIVED, CANCELLING})
    ARRIVED: ok = AwaitWithTimeout(ArrivalWait, Status != ARRIVED)
             if !ok: ReleaseDriver; MarkNoShow; return
    Await(Status in {COMPLETING, CANCELLING})
    COMPLETING: (handler) ReleaseDriver; fare = CompleteRide(dist, dur) → responde; (corpo) ChargePayment(fare); return
cancel / CANCELLING: if driver held: ReleaseDriver; CancelRide; return
```

Restrições: workflow determinístico (`workflow.Now`, `workflow.NewTimer`, sem goroutines nativas, sem I/O). Histórico máximo esperado < 200 eventos; sem `ContinueAsNew`.

## Activities

Opções padrão: `StartToCloseTimeout 5s`, `ScheduleToCloseTimeout 20s`, retry inicial 200 ms, backoff 2, máximo 5 tentativas. Exceções: `ReserveDriver` com `StartToCloseTimeout 60s` e `ScheduleToCloseTimeout 90s` (cobre a pausa de debug); `ChargePayment` com `ScheduleToCloseTimeout 10m` e tentativas ilimitadas. Erros não retentáveis: `ErrDriverTaken`, `ErrFenceLost`, `ErrInvalidState` (via `temporal.NewNonRetryableApplicationError` com o tipo igual ao nome).

| Activity | Input | Output | Efeito (ver `database.md` e `valkey.md`) | Evento |
|---|---|---|---|---|
| `CreateRide` | `RideInput` | — | upsert em `rides` (`REQUESTED`, `version=1`) | `RideCreated` |
| `FindCandidates` | `{RideID, Pickup, RadiusM, Exclude []int, Limit=10}` | `[]Candidate{DriverID, DistanceM}` | `GEOSEARCH drivers:all … ASC COUNT 50`, filtra `last_seen` ≥ agora − `DRIVER_STALE_S` e `drivers.status='AVAILABLE'` | — |
| `ReserveDriver` | `{RideID, DriverID, Round, Seq, ExpiresAt, DistanceM}` | `Hold{OfferID, RideID, DriverID, Fence, Round, Seq}` | lock no Valkey; ponto de pausa de debug; `UPDATE … fence+1 RETURNING`; oferta; `rides.status=MATCHING` | `DriverOffered` |
| `ExpireOffer` | `Hold` | — | solta motorista com fence; `offers.status=EXPIRED`; `release_lock` | `OfferExpired` |
| `RejectOffer` | `Hold` | — | idem com `REJECTED` | `OfferRejected` |
| `ConfirmRide` | `Hold` | — | `drivers ON_TRIP` com fence; `offers ACCEPTED`; `rides ASSIGNED, driver_id, fence`; `release_lock` | `DriverAssigned` |
| `MarkArrived` | `{RideID, At}` | — | `rides ARRIVED` | `DriverArrived` |
| `MarkStarted` | `{RideID}` | — | `rides IN_PROGRESS` | `TripStarted` |
| `ReleaseDriver` | `{RideID, Hold}` | — | solta motorista com fence (idempotente) | — |
| `CompleteRide` | `{RideID, DistM, DurS}` | `{FareCents}` | `fare = 500 + round(DistM/1000*250) + round(DurS/60*40)`; `rides COMPLETED, dist_m, dur_s, fare_cents` | `TripCompleted` |
| `ChargePayment` | `{RideID, AmountCents}` | — | `INSERT payments … ON CONFLICT DO NOTHING` (mock) | `PaymentCaptured` |
| `CancelRide` | `{RideID, Reason, DriverID?}` | — | `rides CANCELLED` | `RideCancelled` |
| `MarkNoShow` | `{RideID, DriverID}` | — | `rides NO_SHOW` | `PassengerNoShow` |
| `MarkNoDriver` | `{RideID, Rounds}` | — | `rides NO_DRIVER` | `NoDriverFound` |
| `SetMode` | `{RideID, Mode}` | — | `rides.mode`; `SET ride:{id}:mode` no Valkey (24 h) | `RideModeChanged` |

## Pausa de debug

Com `DEV_MODE=true`, `POST /debug/pause {"seconds": 35}` no admin de qualquer pod do worker grava `debug:pause_until_ms` no Valkey (máximo 60 s). Todo `ReserveDriver`, em qualquer pod, que esteja **entre adquirir o lock e o `UPDATE` no Postgres** enquanto `agora < pause_until_ms` espera até o fim da pausa (checagem a cada 200 ms, ignorando o cancelamento do contexto da activity para simular um processo "zumbi").

Demonstração: a corrida A pega o lock do motorista e congela; o lock expira (30 s); a corrida B pega o mesmo lock, o que prova que o lock sozinho não protege. Como a pausa é global, B também congela no mesmo ponto; quando a pausa acaba, A e B fazem o `UPDATE … WHERE status='AVAILABLE'` e **exatamente uma** vence (qualquer uma), a outra recebe 0 linhas e `ErrDriverTaken`, e `drivers.fence` incrementa uma única vez. O lock falhou; o Postgres decidiu. Testes verificam esse invariante, não qual corrida vence.
