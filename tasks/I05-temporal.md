---
id: I05
title: Temporal (server + UI) sobre o Postgres
track: infra
status: todo
assignee: ""
depends_on: [I03]
contracts: [temporal.md, database.md, config.md]
---

## Contexto

Cada corrida é um `RideWorkflow` no Temporal (ADR-03). O worker (B07) faz poll na task queue `ride` do namespace `default`; a Ride API (B08) inicia workflows e envia Updates; o Processor (B02/B03) envia Updates `arrived`/`complete`. O KEDA (I08) escala o worker pelo backlog dessa task queue. O Temporal usa o mesmo servidor Postgres da aplicação, com bancos próprios `temporal` e `temporal_visibility`, criados pela I03 (`database.md`).

## Objetivo

Temporal server e UI em `rm-infra`, frontend em `temporal-frontend.rm-infra.svc:7233`, persistência e visibilidade no Postgres da I03, namespace `default` existente, UI acessível em `localhost:8233` via Tilt.

## Escopo

**Dentro**

- Values do chart oficial `temporalio/temporal` apontando para `postgres.rm-infra.svc`.
- Setup/upgrade de schema pelo próprio chart.
- Garantia de que o namespace `default` exista.
- `deploy/infra/temporal/Tiltfile` (recurso `temporal`, port-forward da UI).

**Fora**

- Elasticsearch, Cassandra, MySQL, Prometheus/Grafana embutidos do chart (desligados).
- Workflow e worker (B04–B07). Scrape de métricas (I07 usa as labels daqui).

## Arquivos

Pode criar/alterar:

- `deploy/infra/temporal/**` (`values.yaml`, `Tiltfile`, `namespace-job.yaml` se necessário, `README.md` opcional)

## Especificação

### 1. Chart

- Repositório `https://go.temporal.io/helm-charts` (nome local `temporal`), chart `temporal/temporal`. Fixe a versão mais recente estável e registre em comentário; o server deve ser ≥ 1.25 (o scaler do KEDA para Temporal usa estatísticas de backlog da task queue).
- Release `temporal`, namespace `rm-infra` → Services `temporal-frontend` (7233), `temporal-web` (8080), `temporal-history`, `temporal-matching`, `temporal-worker`, `temporal-admintools`.

### 2. `deploy/infra/temporal/values.yaml` (esqueleto; ajuste as chaves ao `values.yaml` da versão fixada)

```yaml
server:
  replicaCount: 1
  resources:
    requests: { cpu: 100m, memory: 256Mi }
    limits:   { cpu: "1",  memory: 1Gi }
  metrics:
    annotations: { enabled: false }
    serviceMonitor: { enabled: false }   # I07 cria PodMonitor
  config:
    numHistoryShards: 64                 # imutável depois de criado; não mude
    persistence:
      defaultStore: default
      visibilityStore: visibility
      default:
        driver: sql
        sql:
          driver: postgres12
          host: postgres.rm-infra.svc
          port: 5432
          database: temporal
          user: rm
          password: rm
          maxConns: 20
          maxIdleConns: 20
          maxConnLifetime: "1h"
      visibility:
        driver: sql
        sql:
          driver: postgres12
          host: postgres.rm-infra.svc
          port: 5432
          database: temporal_visibility
          user: rm
          password: rm
          maxConns: 10
          maxIdleConns: 10
          maxConnLifetime: "1h"
    namespaces:
      create: true
      namespace:
        - name: default
          retention: 3d
  frontend: { replicaCount: 1 }
  history:  { replicaCount: 1 }
  matching: { replicaCount: 1 }
  worker:   { replicaCount: 1 }

schema:
  createDatabase: { enabled: false }   # bancos criados pela I03
  setup:  { enabled: true }
  update: { enabled: true }

admintools: { enabled: true }
web:
  enabled: true
  replicaCount: 1
  service: { port: 8080 }

cassandra:     { enabled: false }
mysql:         { enabled: false }
postgresql:    { enabled: false }
elasticsearch: { enabled: false }
prometheus:    { enabled: false }
grafana:       { enabled: false }
```

Versões recentes do chart podem usar outra estrutura (ex.: `server.config.persistence.datastores.<nome>.sql`). Siga o `values.yaml` da versão fixada; o **resultado** exigido é: store padrão e de visibilidade em Postgres (`postgres12`), bancos `temporal` e `temporal_visibility`, usuário `rm`, schema aplicado pelo chart, namespace `default`.

### 3. Namespace `default`

Se a versão do chart não criar namespaces (`server.config.namespaces.create` inexistente), crie `namespace-job.yaml`: `Job temporal-namespace` em `rm-infra`, imagem `temporalio/admin-tools` (mesma tag do server), script idempotente:

```bash
until temporal operator cluster health --address temporal-frontend.rm-infra.svc:7233 | grep -q SERVING; do sleep 2; done
temporal operator namespace describe --namespace default --address temporal-frontend.rm-infra.svc:7233 \
  || temporal operator namespace create --namespace default --retention 72h --address temporal-frontend.rm-infra.svc:7233
```

### 4. `deploy/infra/temporal/Tiltfile`

```python
load('ext://helm_resource', 'helm_resource', 'helm_repo')
load('../../kind/lib/Tiltfile', 'deps')

helm_repo('temporal', 'https://go.temporal.io/helm-charts', resource_name='repo-temporal', labels=['infra'])
helm_resource('temporal', 'temporal/temporal', namespace='rm-infra',
              flags=['--version', '<versão>', '-f', 'values.yaml', '--wait', '--timeout', '15m'],
              resource_deps=['repo-temporal'] + deps('postgres', 'migrate'),
              port_forwards=['8233:8080'],   # UI; ver nota abaixo
              labels=['infra'])
# Se usar o Job de namespace:
# k8s_yaml('namespace-job.yaml'); k8s_resource('temporal-namespace', resource_deps=['temporal'], labels=['infra'])
```

`helm_resource` faz port-forward para o **primeiro pod** que ele acompanha; se não for o `temporal-web`, use `pod_readiness`/`k8s_resource` extra ou um `local_resource` com `kubectl -n rm-infra port-forward svc/temporal-web 8233:8080` (`serve_cmd`). O requisito é: `http://localhost:8233` abre a UI.

Se criar um recurso extra (`temporal-namespace`), adicione-o à tabela em `deploy/kind/lib/Tiltfile`? **Não**: esse arquivo é da I01. Em vez disso, garanta que `temporal` só fique verde quando o namespace existir (ex.: Job como hook `post-install,post-upgrade` num values `extraObjects`, ou fazendo o `helm_resource` depender do Job). Os serviços dependem apenas de `temporal`.

## Métricas e logs

- Métricas do server em `:9090/metrics` nos pods com label `app.kubernetes.io/name: temporal` (padrão do chart); a I07 cria o `PodMonitor`. Métricas úteis: `persistence_latency`, `schedule_to_start_latency`, `task_queue_backlog` (nomes variam por versão).
- A UI e o frontend logam em JSON no stdout (padrão do server).

## Critérios de aceite

- [ ] `tilt up` deixa `temporal` verde depois de `postgres`/`migrate`.
- [ ] `kubectl -n rm-infra get svc temporal-frontend temporal-web` existem com portas 7233 e 8080.
- [ ] `kubectl -n rm-infra exec deploy/temporal-admintools -- temporal operator namespace describe --namespace default --address temporal-frontend.rm-infra.svc:7233` mostra o namespace.
- [ ] `kubectl -n rm-infra exec deploy/temporal-admintools -- temporal operator cluster health --address temporal-frontend.rm-infra.svc:7233` → `SERVING`.
- [ ] `psql -d temporal -c '\dt'` mostra tabelas do Temporal (ex.: `executions`, `namespaces`) e `temporal_visibility` tem `executions_visibility`.
- [ ] `http://localhost:8233` abre a UI listando o namespace `default`.
- [ ] Smoke de workflow: `temporal workflow start --task-queue ride --type Smoke --workflow-id smoke-1 --address ...` cria a execução (fica pendente sem worker) e ela aparece na UI; depois `temporal workflow terminate --workflow-id smoke-1`.
- [ ] Reiniciar o pod do frontend (`kubectl -n rm-infra rollout restart deploy/temporal-frontend`) não perde o namespace nem execuções.

## Como testar

```bash
make up
kubectl -n rm-infra get pods -l app.kubernetes.io/instance=temporal
A="--address temporal-frontend.rm-infra.svc:7233"
kubectl -n rm-infra exec deploy/temporal-admintools -- temporal operator cluster health $A
kubectl -n rm-infra exec deploy/temporal-admintools -- temporal operator namespace list $A
kubectl -n rm-infra exec deploy/temporal-admintools -- temporal workflow start --task-queue ride --type Smoke --workflow-id smoke-1 $A
open http://localhost:8233
```

## Armadilhas

- **Ordem**: sem os bancos `temporal`/`temporal_visibility` (I03) o job de schema falha em loop. Dependa de `postgres` e `migrate` via `deps()`.
- **`numHistoryShards`** não pode mudar depois do primeiro setup; mudar exige recriar os bancos.
- **`createDatabase`** ligado tentaria `CREATE DATABASE` com o usuário `rm`; deixe desligado, os bancos já existem.
- **Driver `postgres12`** (não `postgres`) é o que suporta a visibilidade avançada em SQL.
- **Chart mudou de estrutura** entre versões; não copie values de tutoriais antigos sem conferir o `values.yaml` da versão fixada (`helm show values temporal/temporal --version X`).
- **Workflow Updates**: Ride API e Processor usam Updates com `WaitForStage: Completed` (`temporal.md`, C16). Em versões do server em que Update ainda depende de dynamic config, ligue `frontend.enableUpdateWorkflowExecution: true` em `server.dynamicConfig`; com ≥ 1.25 já vem ligado.
- **Memória**: quatro serviços do Temporal + UI + admintools consomem ~1,5 GB; mantenha 1 réplica de cada.

## Notas do implementador

