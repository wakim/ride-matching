# Convenções

## Layout do repositório

```
go.mod                         module ridematching (Go 1.23)
Makefile                       alvos comuns (ver abaixo)
Tiltfile                       desenvolvimento no kind
cmd/
  ingest/      main.go         Location Ingest
  processor/   main.go         Location Processor
  rideapi/     main.go         Ride API
  worker/      main.go         Worker Temporal
  relay/       main.go         Outbox Relay
  gateway/     main.go         Realtime Gateway
  simulator/   main.go         Simulador GPS
  migrate/     main.go         aplica migrations e seed (Job)
internal/
  platform/                    infraestrutura compartilhada (criada nas F01 e F02)
    config/                    leitura de env vars com defaults (contracts/config.md)
    logx/                      slog JSON com trace_id
    otelx/                     tracer + meter providers, OTLP
    httpx/                     servidor HTTP com /healthz, /readyz, /metrics no ADMIN_ADDR
    kafkax/                    cliente franz-go, helpers de produce síncrono e consumo
    valkeyx/                   cliente valkey-go, carregamento de scripts Lua
    pgx/                       pool pgx, helper de transação
    temporalx/                 cliente Temporal com interceptor OTel
    outbox/                    Insert(ctx, tx, Envelope) usado pelas activities
    devauth/                   emissão e validação de JWT de dev
  contracts/                   tipos Go dos contratos (criados na F02)
    events/                    Envelope, payloads, LocationItem
    api/                       requests/responses HTTP
    ride/                      nomes e tipos do workflow, Updates, activities
  geo/                         haversine, bearing, interpolação, geofence (puro)
  ride/
    workflow/                  RideWorkflow (determinístico)
    activities/                activities (I/O)
  location/                    lógica do Processor
  gateway/                     hub WebSocket, filtro de viewport
  relay/                       loop da outbox
  simulator/                   motor, rotas, sharding, cliente OSRM
db/
  migrations/                  NNN_descricao.up.sql / .down.sql
  seed/                        seed.sql (motoristas e passageiros)
deploy/
  kind/kind-config.yaml
  helm/service/                chart genérico para os serviços Go
  helm/values/<servico>.yaml   valores por serviço
  infra/                       values dos charts de terceiros
  osrm/                        Job de preparo e Deployment
  observability/               dashboards e regras
web/panel/                     TanStack Start
tests/e2e/                     testes ponta a ponta contra o cluster
loadtest/                      scripts k6
```

Cada tarefa lista em "Arquivos" o que pode criar ou alterar. Fora dessa lista, só com nota no PR explicando o motivo.

## Go

- Go 1.23, `log/slog`, `context` em toda função com I/O, sem estado global além do `main`.
- Bibliotecas: `github.com/twmb/franz-go`, `github.com/valkey-io/valkey-go`, `github.com/jackc/pgx/v5`, `go.temporal.io/sdk`, `github.com/golang-jwt/jwt/v5`, `github.com/coder/websocket`, `github.com/google/uuid`, `go.opentelemetry.io/otel`, `github.com/prometheus/client_golang`, `github.com/testcontainers/testcontainers-go`, `github.com/stretchr/testify`.
- Erros com `fmt.Errorf("contexto: %w", err)`. Erros de domínio como variáveis `var ErrX = errors.New(...)`.
- Cada `main` lê config com `internal/platform/config`, sobe o servidor admin (`/healthz`, `/readyz`, `/metrics`) e trata `SIGTERM` com shutdown gracioso (máx. 20 s).
- `golangci-lint` com a configuração da raiz deve passar.

## Testes

- Unidade: `go test ./...` sem dependências externas.
- Integração: build tag `integration`, usando testcontainers (Redpanda `docker.redpanda.com/redpandadata/redpanda:v24.2.7`, `valkey/valkey:8.0`, `postgres:16`). Temporal: `testsuite` para lógica de workflow; `temporal server start-dev` via testcontainers (`temporalio/temporal`) quando precisar de cliente real.
- E2E: `tests/e2e`, build tag `e2e`, contra o cluster kind.
- Toda tarefa entrega testes; os critérios de aceite dizem quais.

## Observabilidade

- Métricas Prometheus com prefixo `rm_` e label `service`. Nomes obrigatórios por serviço estão em cada tarefa.
- Traces OTLP para o Collector (`OTEL_EXPORTER_OTLP_ENDPOINT`). Propagar contexto em HTTP (W3C) e em headers Kafka (`traceparent`).
- Logs JSON em stdout com `service`, `trace_id` e, quando houver, `ride_id`, `driver_id`.

## Imagens e deploy

- Um `Dockerfile` multi-stage na raiz com `ARG SERVICE`, gerando `ridematching/<service>:dev` (distroless static).
- Cada serviço Go é instalado com `deploy/helm/service` + `deploy/helm/values/<service>.yaml`.
- Namespaces: `rm` para os serviços do projeto e o OSRM; `rm-infra` para Redpanda, Valkey, Postgres, Temporal e KEDA; `rm-obs` para observabilidade.

## Makefile (alvos mínimos)

```
make lint            golangci-lint
make test            testes de unidade
make test-int        testes de integração (Docker)
make up              kind create + tilt up
make down            tilt down + kind delete
make e2e             testes E2E contra o cluster
```

## Git

- Uma branch por tarefa: `task/<ID>-<slug>` (ex.: `task/B05-matching-activities`).
- Commits pequenos; mensagem começa com o ID da tarefa: `B05: reserva com fence no Postgres`.
- PR com: link para o arquivo da tarefa, checklist de aceite marcado, como testar.
