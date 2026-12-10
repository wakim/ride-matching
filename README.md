# ride-matching

Projeto de estudo: um sistema de corridas estilo Uber, pequeno o bastante para caber num notebook, mas que exige Kafka, Kubernetes, escalabilidade, lock distribuído e system design de verdade.

- Carros simulados andam pelas ruas reais do Rio de Janeiro (OSRM + OpenStreetMap) e mandam GPS a cada 2 s.
- Você opera um painel de controle (TanStack Start + MapLibre): pede corridas, aceita ofertas em nome do motorista e acompanha tudo ao vivo.
- Cada corrida é um workflow Temporal; o Postgres decide quem fica com o motorista (fencing token); o Kafka carrega posições e eventos.
- Tudo roda num cluster kind local, com Tilt, Helm, HPA, KEDA, Prometheus, Grafana e OpenTelemetry.

## Por onde começar

| Você é… | Leia |
|---|---|
| Humano querendo entender o sistema | [docs/arquitetura.html](docs/arquitetura.html) (abra no navegador) e [docs/architecture.md](docs/architecture.md) |
| Agente que vai implementar algo | [AGENTS.md](AGENTS.md), depois [TODO.md](TODO.md), depois o arquivo da sua tarefa em `tasks/` |
| Quem precisa de um formato exato | [docs/contracts/](docs/contracts/) (fonte da verdade para nomes, payloads, chaves e tabelas) |

## Estrutura da documentação

```
README.md                 este arquivo
AGENTS.md                 regras para agentes que implementam tarefas
TODO.md                   índice de tarefas, trilhas, dependências e ordem de execução
tasks/                    uma especificação detalhada por tarefa
docs/
  arquitetura.html        diagrama interativo (fluxos destacáveis)
  architecture.md         arquitetura em texto, com os porquês
  decisions.md            decisões de arquitetura (ADRs curtos)
  conventions.md          layout do repositório, Go, testes, observabilidade, Git
  contracts/
    config.md             variáveis de ambiente, portas, nomes de serviços
    events.md             envelope e payloads de ride-events e locations
    kafka.md              tópicos, partições, chaves, consumer groups
    http-api.md           Ride API, Ingest, Gateway (WebSocket), Simulador, admin
    temporal.md           RideWorkflow, Updates, activities, timers
    database.md           schema SQL, seed, consultas críticas (fence)
    valkey.md             chaves, tipos, TTLs, scripts Lua
```

## Stack

Go 1.23 · Kafka (Redpanda) · Valkey 8 · Temporal · Postgres 16 · TanStack Start (React) · MapLibre GL · OSRM · kind · Tilt · Helm · HPA · KEDA · Prometheus · Grafana · OpenTelemetry · Tempo · k6
