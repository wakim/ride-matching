---
id: B07
title: Binário do worker, registro, admin /debug/pause
track: backend
status: todo
assignee: ""
depends_on: [B04, B05, B06]
contracts: [temporal.md, config.md, http-api.md, valkey.md, database.md]
---

## Contexto

O `worker` é o Deployment que faz poll da task queue `ride` no Temporal e executa o `RideWorkflow` (B04) e as 15 activities (B05 + B06, inclusive `SetMode`). Ele escala por KEDA (backlog da task queue, I08) e é implantado pelo chart genérico (I06). Esta tarefa junta as peças num binário: configuração, conexões (Postgres, Valkey, Temporal), registro, admin com health/métricas e o endpoint de debug `POST /debug/pause`, que grava `debug:pause_until_ms` no Valkey pelo `Gate` da B05 (pausa global, vale para todos os pods; CHANGES.md C05).

## Objetivo

Entregar `cmd/worker` pronto para produção do projeto: registra workflow e todas as activities com os nomes do contrato, expõe `/healthz`, `/readyz` (Postgres, Valkey, Temporal), `/metrics` e `/debug/pause` (só `DEV_MODE=true`), e encerra com shutdown gracioso em até 20 s.

## Escopo

**Dentro**
- `cmd/worker/**`: `main.go`, montagem de dependências, registro, admin, testes.

**Fora**
- Workflow e activities (B04, B05, B06). Se faltar algo nelas, abra nota na tarefa correspondente.
- Values do Helm, Tilt, ScaledObject (I06, I08).

## Arquivos

Somente `cmd/worker/**`:

| Arquivo | Conteúdo |
|---|---|
| `cmd/worker/main.go` | `main()` → `os.Exit(run(ctx))` |
| `cmd/worker/run.go` | `run(ctx, cfg) error`: monta dependências, sobe admin e worker, espera sinal |
| `cmd/worker/register.go` | `register(r registrar, acts *activities.Activities)` |
| `cmd/worker/admin.go` | handler `/debug/pause`, checks de readiness |
| `cmd/worker/config.go` | leitura das variáveis específicas (`LOCK_TTL_MS`, `DRIVER_STALE_S`) |
| `cmd/worker/*_test.go` | unidade e integração |

Acréscimos de retrocompatibilidade em `internal/platform/httpx` (rotas extras no admin, lista de readiness checks) só se o pacote não oferecer isso, descritos no PR (AGENTS.md).

## Especificação

### 1. Configuração

- Comuns via `internal/platform/config`: `SERVICE_NAME` (`worker`), `ADMIN_ADDR` (`:9090`), `LOG_LEVEL`, `VALKEY_ADDR`, `PG_DSN`, `TEMPORAL_ADDR`, `TEMPORAL_NAMESPACE` (`default`), `OTEL_EXPORTER_OTLP_ENDPOINT`, `DEV_MODE`.
- Específicas: `LOCK_TTL_MS` (default `30000`) → `activities.Config.LockTTL`; `DRIVER_STALE_S` (default `30`) → `activities.Config.DriverStale`; `WriteTimeout` fixo 5 s (escrita do `ReserveDriver` depois da pausa).
- O worker **não** usa `HTTP_ADDR` (só admin), nem `TIME_WARP` (os timeouts já chegam divididos no `RideInput.Timing`, montado pela Ride API).

### 2. Montagem (`run.go`)

Ordem:

1. `cfg := config.Load()`; `log := logx.New(...)` com `service=worker`.
2. `otelx.Setup(...)` (traces OTLP, meter); `defer shutdown`.
3. Registry Prometheus; métricas do pacote de activities com o label `service`: `activities.NewMetrics(prometheus.WrapRegistererWith(prometheus.Labels{"service": "worker"}, reg))` (ou o que `otelx`/`httpx` já fizer para o label; não duplicar).
4. `pool := pgx.NewPool(ctx, cfg.PGDSN)` (`internal/platform/pgx`).
5. `vk := valkeyx.New(cfg.ValkeyAddr)` (o cliente carrega os scripts Lua com `SCRIPT LOAD` no start, conforme `valkey.md`).
6. `tc := temporalx.Dial(ctx, cfg)` (cliente com interceptor OTel, namespace `default`).
7. `gate := activities.NewGate(activities.NewValkeyPauseStore(vk), activities.RealClock{}, m)` (estado da pausa só no Valkey).
8. `acts := activities.New(pool, vk, activities.RealClock{}, gate, activities.Config{LockTTL, DriverStale, WriteTimeout: 5 * time.Second}, log, m)`.
9. `w := worker.New(tc, ride.TaskQueue, opts)` com as opções da seção 3.
10. `register(w, acts)`.
11. Sobe o admin (seção 4) **antes** de `w.Start()`; `ready` só fica verdadeiro depois de `w.Start()` sem erro.
12. Espera `SIGTERM`/`SIGINT` (`signal.NotifyContext`).

Se Postgres, Valkey ou Temporal não respondem no start: tentar de novo com backoff (1 s, 2 s, 4 s… até 30 s) em vez de sair; `/readyz` responde 503 enquanto isso. O processo só sai com erro se a configuração for inválida.

### 3. Opções do worker

```go
worker.Options{
    MaxConcurrentActivityExecutionSize:     200,
    MaxConcurrentWorkflowTaskExecutionSize: 100,
    MaxConcurrentActivityTaskPollers:       4,
    MaxConcurrentWorkflowTaskPollers:       4,
    WorkerStopTimeout:                      15 * time.Second,
    // Interceptors OTel: já vêm do cliente temporalx; adicione aqui só se temporalx não fizer.
}
```

Por que: com a pausa de debug, `ReserveDriver` presos (até 60 s) ocupam slots; 200 dá folga. `WorkerStopTimeout` 15 s cabe no limite de 20 s de shutdown. Sticky cache padrão. Os timeouts das activities (inclusive `ReserveDriver` 60 s / 90 s) são definidos no workflow (B04), não aqui.

### 4. Registro (`register.go`)

```go
type registrar interface {
    RegisterWorkflowWithOptions(w interface{}, options workflow.RegisterOptions)
    RegisterActivity(a interface{})
}

func register(r registrar, acts *activities.Activities) {
    r.RegisterWorkflowWithOptions(rideworkflow.RideWorkflow, workflow.RegisterOptions{Name: ride.WorkflowType})
    r.RegisterActivity(acts) // registra todos os métodos exportados com o nome do método
}
```

- `worker.Worker` satisfaz `registrar`.
- Os nomes dos métodos de `*Activities` **são** os nomes do contrato: `CreateRide`, `FindCandidates`, `ReserveDriver`, `ExpireOffer`, `RejectOffer`, `ConfirmRide`, `MarkArrived`, `MarkStarted`, `ReleaseDriver`, `CompleteRide`, `ChargePayment`, `CancelRide`, `MarkNoShow`, `MarkNoDriver`, `SetMode`.
- `*Activities` não pode ter **outros** métodos exportados (seriam registrados como activities). Teste isso (seção 7).

### 5. Admin (`ADMIN_ADDR`, `:9090`)

Usa `internal/platform/httpx` para `/healthz`, `/readyz`, `/metrics`.

`GET /healthz` → 200 enquanto o processo vive.

`GET /readyz` → 200 se **todos** passam (timeout de 1 s cada, em paralelo), senão 503 com `{"error":"not_ready","message":"<check>: <erro>"}`:
- `postgres`: `pool.Ping(ctx)`.
- `valkey`: `PING`.
- `temporal`: `tc.CheckHealth(ctx, &client.CheckHealthRequest{})`.
- `worker`: `w.Start()` já retornou sem erro e o shutdown não começou.

`POST /debug/pause` (registrada **só** com `DEV_MODE=true`; senão a rota não existe → 404):
- Corpo `{"seconds": n}`; `n` inteiro, `1 ≤ n ≤ 60` (o painel e a Q01 usam o padrão de 35 s, maior que `LOCK_TTL_MS`). JSON inválido, ausente ou fora da faixa → `400 {"error":"invalid_body","message":"…"}`.
- Efeito: `gate.Pause(ctx, time.Duration(n) * time.Second)` grava `SET debug:pause_until_ms <agora_ms + n×1000> PX 60000` no Valkey (a última chamada vence) → `204`. Valkey indisponível → `503 {"error":"dependency_unavailable"}` (C19).
- Log `WARN` "debug pause" com `seconds` e `until`.
- A pausa é **global** (C05): todo `ReserveDriver`, em qualquer pod, que esteja entre adquirir o lock e o `UPDATE` no Postgres enquanto `agora < pause_until_ms` espera. Não há estado de pausa no processo, e não é preciso chamar cada pod nem reduzir réplicas.
- O máximo de 60 s cabe no `StartToCloseTimeout` de 60 s / `ScheduleToCloseTimeout` de 90 s do `ReserveDriver` (B04).

### 6. Shutdown gracioso (≤ 20 s)

Ao receber o sinal:

1. Marca não pronto (`/readyz` → 503).
2. `gate.Close()` (libera `ReserveDriver` presos numa pausa neste pod; eles escrevem e terminam; a chave no Valkey não é apagada).
3. `w.Stop()` (para os pollers e espera as activities em execução até `WorkerStopTimeout` 15 s).
4. `tc.Close()`, `vk.Close()`, `pool.Close()`.
5. Desliga o admin (`Shutdown` com o que sobrar dos 20 s) e o OTel.

Use um `context.WithTimeout(context.Background(), 20*time.Second)` para o conjunto; se estourar, loga `ERROR` e sai com código 1.

## Métricas e logs

- Todas as métricas das activities (`rm_worker_lock_denied_total`, `rm_worker_lock_errors_total`, `rm_worker_fence_lost_total`, `rm_worker_fenced_noop_total`, `rm_worker_offers_total{result}`, `rm_worker_reserve_total{result}`, `rm_worker_activity_idempotent_total`, `rm_worker_invalid_state_total`, `rm_worker_candidates`, `rm_ride_matching_seconds{result}`, `rm_worker_pause_active`, `rm_worker_pause_blocked_total`, `rm_rides_finished_total{status}`, `rm_ride_fare_cents`, `rm_payments_captured_total`) aparecem em `/metrics` com `service="worker"`.
- Do binário: `rm_worker_ready` (gauge 0/1), `rm_worker_debug_pause_total` (counter de chamadas aceitas).
- Métricas do SDK do Temporal (opcional): se `temporalx` expuser um `MetricsHandler` Prometheus, ligue-o no mesmo registry.
- Logs: `INFO` "worker started" (`task_queue`, opções); `INFO` "shutdown" com duração; `WARN` "debug pause"; `ERROR` em falha de dependência no start (com retry).

## Critérios de aceite

- [ ] `go build ./cmd/worker` e imagem pelo `Dockerfile` da raiz (`--build-arg SERVICE=worker`).
- [ ] Workflow registrado como `RideWorkflow` e as 15 activities com os nomes do contrato, task queue `ride`.
- [ ] Opções do worker como na seção 3.
- [ ] `/healthz`, `/readyz` (Postgres, Valkey, Temporal, worker iniciado), `/metrics` no `ADMIN_ADDR`.
- [ ] `POST /debug/pause` só com `DEV_MODE=true`; 204 válido (grava `debug:pause_until_ms` no Valkey), 400 `invalid_body` fora de 1–60, 404 sem `DEV_MODE`, 503 `dependency_unavailable` sem Valkey.
- [ ] A pausa vale para todos os pods (estado só no Valkey) e só segura `ReserveDriver` (C05).
- [ ] Shutdown gracioso em ≤ 20 s, liberando o portão de pausa.
- [ ] Testes da seção "Como testar" passando.

## Como testar

```bash
go test ./cmd/worker/... -race -count=1
go test -tags integration ./cmd/worker/... -race -count=1
make lint
```

Unidade:

1. **Registro**: `register(fake, acts)` com um `registrar` falso que grava os nomes → workflow `RideWorkflow` registrado; via `reflect`, `*activities.Activities` tem exatamente os 15 métodos exportados do contrato (nem mais, nem menos).
2. **Pausa**: `httptest` no handler com `Gate` sobre um `PauseStore` falso: `DEV_MODE=false` → 404; `{"seconds":35}` → 204 e o store recebeu `agora + 35000` (relógio falso); `{"seconds":0}`, `{"seconds":61}`, `{"seconds":"x"}`, corpo vazio → 400 `invalid_body`; segunda chamada sobrescreve; store com erro → 503 `dependency_unavailable`.
3. **Readiness**: checks falsos; um falhando → 503 com o nome do check; todos ok + worker iniciado → 200.

Integração (testcontainers `postgres:16`, `valkey/valkey:8.0`, `temporalio/temporal` com `server start-dev`):

4. **Fumaça ponta a ponta**: aplicar schema (migrations de `db/migrations` se existirem, senão cópia do schema de `database.md`) e fixtures (passageiro 1, motorista 42 `AVAILABLE`); `GEOADD drivers:all` do motorista perto do embarque e `ZADD drivers:last_seen` com agora; `run(ctx, cfg)` numa goroutine; iniciar `RideWorkflow` pelo cliente (`ride-<uuid>`, task queue `ride`, `Timing` curto); esperar `DriverOffered` na outbox; `UpdateWorkflow("answer-offer", UpdateID=offer_id)` → `ASSIGNED`; `arrived`, `start`, `complete` → `COMPLETED` com `FareCents`; conferir outbox com versões 1..N contíguas e `payments` com uma linha.
5. **Pausa real (global)**: dois `run(ctx, cfg)` (dois "pods") sobre o mesmo Valkey/Postgres/Temporal; `POST /debug/pause {"seconds":3}` no admin do primeiro; iniciar um `RideWorkflow` → o `DriverOffered` só aparece na outbox ≥ 3 s depois, qualquer que seja o pod que executou o `ReserveDriver`; `GET debug:pause_until_ms` no Valkey ≈ agora + 3000; soma de `rm_worker_pause_blocked_total` dos dois > 0; aceitar a oferta depois **não** espera (o `ConfirmRide` não pausa).
6. **Shutdown**: cancelar o contexto de `run` durante uma pausa → retorna em < 20 s.

## Armadilhas

- `RegisterActivity(acts)` registra **todo** método exportado; helpers precisam ser não exportados nas B05/B06.
- Não registre o workflow com o nome da função Go por acidente (`RegisterWorkflow` sem opções usa o nome da função, que coincide hoje, mas fixe `Name: "RideWorkflow"`).
- `/debug/pause` não deve existir fora de `DEV_MODE` (nem retornar 403): a rota simplesmente não é registrada.
- `gate.Close()` antes de `w.Stop()`, senão o `Stop` espera `ReserveDriver` presos na pausa até estourar.
- Não guarde a pausa em memória do processo nem a limite ao pod: o contrato é a chave global `debug:pause_until_ms` (C05).
- `/readyz` deve ser barato: timeouts de 1 s e checks em paralelo; não bloquear o probe do Kubernetes.
- O label `service` não pode ser registrado duas vezes (wrap do registerer **ou** const label do `httpx`, não os dois).
- Não leia `TIME_WARP` no worker: dividir de novo encurtaria os timers duas vezes.

## Notas do implementador

