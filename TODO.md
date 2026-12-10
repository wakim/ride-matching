# TODO

Índice de tarefas. **O status vive no frontmatter de cada arquivo em `tasks/`**, não aqui. Leia [AGENTS.md](AGENTS.md) antes de pegar uma tarefa.

## Como paralelizar

As tarefas são desenhadas para rodar em paralelo depois da fundação. O que permite isso:

- **Contratos primeiro.** Tudo que cruza fronteira (tópicos, payloads, rotas, Updates, tabelas, chaves do Valkey, env vars) já está em `docs/contracts/`. A F02 transforma isso em tipos Go compartilhados.
- **Testes sem cluster.** Serviços são testados com testcontainers (ADR-10); ninguém precisa esperar a infraestrutura do kind para avançar.
- **Deploy desacoplado.** A I06 cria o chart genérico e os values de **todos** os serviços a partir de `config.md`; as tarefas de serviço não mexem em `deploy/`.
- **Donos de arquivos.** Cada tarefa lista os caminhos que pode tocar; duas tarefas da mesma onda não compartilham arquivos (exceto acréscimos em `go.mod`/`go.sum`). Exceções explícitas: B03 e B12 alteram **uma linha marcada** no `main.go` do serviço (B02 e B11 deixam o marcador); B05 entrega `internal/ride/activities/repo.go` num primeiro PR pequeno e B06 rebaseia sobre ele.
- **Contratos mudam por registro.** Toda mudança de contrato depois desta versão entra em [docs/contracts/CHANGES.md](docs/contracts/CHANGES.md).

## Ondas

| Onda | Pode começar quando | Tarefas (todas em paralelo dentro da onda) |
|---|---|---|
| 1 | já | F01 |
| 2 | F01 pronta | F02, I01, W01 |
| 3 | F02 e I01 prontas | I02, I03, I04, I06, I07, I08, I09, B01, B02, B04, B05, B06, B08, B09, B10, B11 |
| 4 | dependências de cada uma | I05, B03, B07, B12, W02, W03, Q02, Q03 |
| 5 | marco M4 | Q01 |

## Marcos

| Marco | Resultado visível | Tarefas |
|---|---|---|
| M0 Fundação | repositório compila, lint e testes rodam | F01, F02 |
| M1 Infra | `make up` sobe kind com Kafka, Valkey, Postgres, Temporal, KEDA, observabilidade e OSRM | I01–I09 |
| M2 GPS no mapa | carros andando pelo Rio no painel | B01, B02, B10, B11, W01 (+ M1) |
| M3 Matching | pedir corrida, receber oferta, aceitar | B04–B09, W02 |
| M4 Ciclo completo | corrida termina sozinha pelo GPS e é cobrada | B03, B12 |
| M5 Qualidade | E2E, carga, dashboards, controles de teste | Q01–Q03, W03 |

## Tarefas

| ID | Título | Trilha | Depende de | Dono de |
|---|---|---|---|---|
| [F01](tasks/F01-scaffold.md) | Scaffold do repositório, Makefile, lint, Dockerfile, platform básico | fundação | — | `go.mod`, `Makefile`, `.golangci.yml`, `Dockerfile`, `.gitignore`, `internal/platform/{config,logx,otelx,httpx}` |
| [F02](tasks/F02-contracts-and-clients.md) | Tipos dos contratos, clientes de infraestrutura, `geo`, outbox, devauth | fundação | F01 | `internal/contracts/**`, `internal/platform/{kafkax,valkeyx,pgx,temporalx,outbox,devauth}`, `internal/geo` |
| [I01](tasks/I01-kind-tilt.md) | Cluster kind, namespaces, Tiltfile base, alvos `make up/down` | infra | F01 | `deploy/kind/**`, `Tiltfile`, alvos no `Makefile` |
| [I02](tasks/I02-redpanda.md) | Redpanda e criação de tópicos | infra | I01 | `deploy/infra/redpanda/**` |
| [I03](tasks/I03-postgres-migrations.md) | Postgres, migrations, seed e Job `cmd/migrate` | infra | I01, F02 | `deploy/infra/postgres/**`, `db/**`, `cmd/migrate/**` |
| [I04](tasks/I04-valkey.md) | Valkey | infra | I01 | `deploy/infra/valkey/**` |
| [I05](tasks/I05-temporal.md) | Temporal (server + UI) sobre o Postgres | infra | I03 | `deploy/infra/temporal/**` |
| [I06](tasks/I06-service-chart.md) | Chart Helm genérico, values de todos os serviços, builds no Tilt | infra | I01 | `deploy/helm/**`, seção de serviços do `Tiltfile` |
| [I07](tasks/I07-observability.md) | Prometheus, Grafana, Tempo, OTel Collector | infra | I01 | `deploy/observability/**` (exceto dashboards) |
| [I08](tasks/I08-keda.md) | KEDA e ScaledObjects | infra | I01 | `deploy/infra/keda/**`, `deploy/helm/scaling/**` |
| [I09](tasks/I09-osrm.md) | OSRM com o mapa do Rio | infra | I01 | `deploy/osrm/**` |
| [B01](tasks/B01-ingest.md) | Location Ingest | backend | F02 | `cmd/ingest/**`, `internal/ingest/**` |
| [B02](tasks/B02-processor-geo.md) | Location Processor: consumo, GEO, last_seen | backend | F02 | `cmd/processor/**`, `internal/location/**` (exceto `trip*`) |
| [B03](tasks/B03-processor-trip.md) | Location Processor: corrida, Lua, geofence, Updates | backend | B02 | `internal/location/trip*`, `internal/platform/valkeyx/scripts/apply_trip_position.lua` |
| [B04](tasks/B04-ride-workflow.md) | `RideWorkflow` (determinístico) e testes com testsuite | backend | F02 | `internal/ride/workflow/**` |
| [B05](tasks/B05-matching-activities.md) | Activities de matching: lock, fence, ofertas, pausa de debug | backend | F02 | `internal/ride/activities/{matching,pause,repo}*` |
| [B06](tasks/B06-lifecycle-activities.md) | Activities de ciclo: chegada, início, fim, tarifa, pagamento, cancelamento | backend | F02 | `internal/ride/activities/lifecycle*` |
| [B07](tasks/B07-worker.md) | Binário do worker, registro, admin `/debug/pause` | backend | B04, B05, B06 | `cmd/worker/**` |
| [B08](tasks/B08-ride-api.md) | Ride API | backend | F02 | `cmd/rideapi/**`, `internal/rideapi/**` |
| [B09](tasks/B09-outbox-relay.md) | Outbox Relay com advisory lock | backend | F02 | `cmd/relay/**`, `internal/relay/**` |
| [B10](tasks/B10-gateway.md) | Realtime Gateway (WebSocket) | backend | F02 | `cmd/gateway/**`, `internal/gateway/**` |
| [B11](tasks/B11-simulator-engine.md) | Simulador: motor, OSRM, sharding, lotes, API de controle | backend | F02 | `cmd/simulator/**`, `internal/simulator/**` (exceto `rides*`) |
| [B12](tasks/B12-simulator-rides.md) | Simulador: seguir corridas e recuperação no restart | backend | B11 | `internal/simulator/rides*` |
| [W01](tasks/W01-panel-map.md) | Painel: scaffold, API server-side, mapa ao vivo | web | F01 | `web/panel/**` (base, mapa, cliente WS) |
| [W02](tasks/W02-panel-rides.md) | Painel: pedir corrida, ofertas, ciclo, modo | web | W01 | `web/panel/src/features/rides/**` |
| [W03](tasks/W03-panel-sim-tests.md) | Painel: controles do simulador e aba de testes | web | W01 | `web/panel/src/features/sim/**` |
| [Q01](tasks/Q01-e2e.md) | Testes E2E dos cenários críticos | qualidade | M4 | `tests/e2e/**`, alvos `make e2e` e `make chaos-*` |
| [Q02](tasks/Q02-load.md) | Testes de carga com k6 | qualidade | B01, B08 | `loadtest/**` |
| [Q03](tasks/Q03-dashboards.md) | Dashboards Grafana e alertas | qualidade | I07 | `deploy/observability/dashboards/**`, `deploy/observability/rules/**` |

## Formato dos arquivos de tarefa

```markdown
---
id: B05
title: Activities de matching
track: backend
status: todo            # todo | in_progress | blocked | review | done
assignee: ""
depends_on: [F02]
contracts: [temporal.md, database.md, valkey.md]
---

## Contexto            por que existe e onde se encaixa
## Objetivo            o resultado em uma ou duas frases
## Escopo              dentro / fora
## Arquivos            o que pode criar ou alterar
## Especificação       detalhada, com nomes exatos dos contratos
## Métricas e logs     nomes obrigatórios
## Critérios de aceite checklist verificável
## Como testar         comandos
## Armadilhas          erros prováveis e como evitar
## Notas do implementador   (preenchido por quem implementa)
```
