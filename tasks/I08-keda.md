---
id: I08
title: KEDA e ScaledObjects
track: infra
status: todo
assignee: ""
depends_on: [I01]
contracts: [kafka.md, temporal.md, config.md]
---

## Contexto

Dois serviços escalam por fila, não por CPU (`docs/architecture.md#componentes`):

- `processor`: pelo **lag** do consumer group `processor` no tópico `locations` (12 partições → `maxReplicaCount` 12, regra de `kafka.md`).
- `worker`: pelo **backlog** da task queue `ride` do Temporal (namespace `default`).

`ingest` e `rideapi` usam HPA por CPU (criado pelo chart da I06), que precisa do **metrics-server**, ausente no kind. Esta tarefa instala o KEDA, o metrics-server (dona: I08, `CHANGES.md` C26) e os `ScaledObject`s. Os números de escala estão em `config.md#escala-keda-e-hpa` (C25). O chart da I06 já omite `replicas` em `processor` e `worker` para não brigar com o KEDA.

## Objetivo

KEDA rodando em `rm-infra`, metrics-server em `kube-system`, e `ScaledObject`s `processor` (Kafka) e `worker` (Temporal) em `rm`, verificáveis com carga sintética.

## Escopo

**Dentro**

- Chart `kedacore/keda` (≥ 2.17, que traz o scaler `temporal`).
- Chart `metrics-server` com `--kubelet-insecure-tls`.
- `deploy/helm/scaling/processor.yaml` e `deploy/helm/scaling/worker.yaml`.
- `deploy/infra/keda/Tiltfile` com recursos `metrics-server`, `keda`, `scaling`.

**Fora**

- HPA de CPU de `ingest`/`rideapi` (template na I06).
- Código do processor/worker.

## Arquivos

Pode criar/alterar:

- `deploy/infra/keda/**` (`values.yaml`, `metrics-server-values.yaml`, `Tiltfile`, `README.md` opcional)
- `deploy/helm/scaling/**` (`processor.yaml`, `worker.yaml`)

## Especificação

### 1. metrics-server

- Repo `https://kubernetes-sigs.github.io/metrics-server/` (nome `metrics-server`), chart `metrics-server/metrics-server`, release `metrics-server`, namespace `kube-system`.
- `metrics-server-values.yaml`:

```yaml
args:
  - --kubelet-insecure-tls
  - --kubelet-preferred-address-types=InternalIP
```

### 2. KEDA

- Repo `https://kedacore.github.io/charts` (nome `kedacore`), chart `kedacore/keda`, versão fixada ≥ 2.17. Release `keda`, namespace `rm-infra`.
- `values.yaml`:

```yaml
watchNamespace: ""            # todos
resources:
  operator:       { requests: { cpu: 50m, memory: 64Mi }, limits: { memory: 256Mi } }
  metricServer:   { requests: { cpu: 50m, memory: 64Mi }, limits: { memory: 256Mi } }
  webhooks:       { requests: { cpu: 20m, memory: 32Mi }, limits: { memory: 128Mi } }
prometheus:
  operator:     { enabled: true }   # métricas keda_* na porta 8080
  metricServer: { enabled: true }
```

### 3. `deploy/helm/scaling/processor.yaml`

```yaml
apiVersion: keda.sh/v1alpha1
kind: ScaledObject
metadata:
  name: processor
  namespace: rm
  labels: { app.kubernetes.io/part-of: ride-matching, service: processor }
spec:
  scaleTargetRef:
    name: processor                   # Deployment da I06
  minReplicaCount: 1
  maxReplicaCount: 12                 # = partições de locations (kafka.md)
  pollingInterval: 10
  cooldownPeriod: 60
  advanced:
    horizontalPodAutoscalerConfig:
      behavior:
        scaleDown:
          stabilizationWindowSeconds: 60
          policies: [{ type: Pods, value: 2, periodSeconds: 30 }]
        scaleUp:
          stabilizationWindowSeconds: 0
          policies: [{ type: Pods, value: 4, periodSeconds: 15 }]
  triggers:
    - type: kafka
      metadata:
        bootstrapServers: redpanda.rm-infra.svc:9092
        consumerGroup: processor
        topic: locations
        lagThreshold: "1000"          # lag alvo por réplica
        activationLagThreshold: "0"
        offsetResetPolicy: latest     # igual ao consumidor (kafka.md: latest na primeira vez)
        allowIdleConsumers: "false"   # nunca mais réplicas que partições
        scaleToZeroOnInvalidOffset: "false"
        limitToPartitionsWithLag: "false"
```

`lagThreshold 1000`, min 1, max 12 vêm de `config.md` (C25); não mude sem registrar em `CHANGES.md`. Contexto: 700 entidades a cada 2 s ≈ 350 msg/s em regime; lag de 1 000 por réplica significa ~3 s de atraso, o que é perceptível no geofence.

### 4. `deploy/helm/scaling/worker.yaml`

```yaml
apiVersion: keda.sh/v1alpha1
kind: ScaledObject
metadata:
  name: worker
  namespace: rm
  labels: { app.kubernetes.io/part-of: ride-matching, service: worker }
spec:
  scaleTargetRef:
    name: worker
  minReplicaCount: 1
  maxReplicaCount: 6
  pollingInterval: 10
  cooldownPeriod: 120
  triggers:
    - type: temporal
      metadata:
        endpoint: temporal-frontend.rm-infra.svc:7233
        namespace: default
        taskQueue: ride
        queueTypes: workflow,activity
        targetQueueSize: "20"
        activationTargetQueueSize: "0"
```

`targetQueueSize: 20` (alvo de backlog), min 1 e `maxReplicaCount: 6` vêm de `config.md` (C25).

**Plano B** (se a versão do Temporal/KEDA não suportar o scaler `temporal`): trigger `prometheus` sobre uma métrica de backlog do Temporal server (ex.: `sum(approximate_backlog_count{namespace="default",taskqueue="ride"})`, nome conforme a versão), com `serverAddress: http://kps-prometheus.rm-obs.svc:9090`, `threshold: "20"`. Documente qual foi usado.

### 5. `deploy/infra/keda/Tiltfile`

```python
load('ext://helm_resource', 'helm_resource', 'helm_repo')
load('../../kind/lib/Tiltfile', 'deps')

helm_repo('metrics-server', 'https://kubernetes-sigs.github.io/metrics-server/', resource_name='repo-metrics-server', labels=['scaling'])
helm_repo('kedacore', 'https://kedacore.github.io/charts', resource_name='repo-keda', labels=['scaling'])

helm_resource('metrics-server', 'metrics-server/metrics-server', namespace='kube-system',
              flags=['--version', '<v>', '-f', 'metrics-server-values.yaml', '--wait'],
              resource_deps=['repo-metrics-server'], labels=['scaling'])
helm_resource('keda', 'kedacore/keda', namespace='rm-infra',
              flags=['--version', '<v>', '-f', 'values.yaml', '--wait', '--timeout', '10m'],
              resource_deps=['repo-keda'] + deps('namespaces'), labels=['scaling'])

k8s_yaml(['../../helm/scaling/processor.yaml', '../../helm/scaling/worker.yaml'])
k8s_resource(new_name='scaling', objects=['processor:scaledobject', 'worker:scaledobject'],
             resource_deps=['keda'] + deps('redpanda-topics', 'temporal'), labels=['scaling'])
```

Os `ScaledObject`s podem existir antes dos Deployments: o KEDA mostra `READY False` até o alvo aparecer, sem erro no Tilt.

## Métricas e logs

- KEDA expõe `keda_scaler_metrics_value`, `keda_scaler_errors_total`, `keda_scaled_object_errors_total` (operator, porta 8080). Se quiser scrape, adicione um `PodMonitor` **dentro de `deploy/infra/keda/`** (aplicado só se `deps('kps')` não for vazio).
- HPAs gerados: `keda-hpa-processor`, `keda-hpa-worker` (`kubectl get hpa -n rm`).

## Critérios de aceite

- [ ] `tilt up` deixa `metrics-server`, `keda`, `scaling` verdes.
- [ ] `kubectl top nodes` e `kubectl top pods -A` funcionam (metrics-server).
- [ ] `kubectl get scaledobject -n rm` lista `processor` e `worker`; com os Deployments presentes, `READY True` e `ACTIVE` coerente.
- [ ] HPAs `keda-hpa-processor` (max 12) e `keda-hpa-worker` (max 6) existem.
- [ ] **Teste de lag** (sem precisar do processor real): com um Deployment `processor` de teste (`registry.k8s.io/pause:3.10`) ou o real **parado** (`kubectl scale` não, pois o KEDA re-escala; use o pause), criar o group e gerar lag:
  ```bash
  R="kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk"
  $R topic consume locations -g processor -n 1 --offset end   # cria o group no fim
  # produzir 20000 mensagens
  kubectl -n rm-infra exec redpanda-0 -c redpanda -- bash -c 'for i in $(seq 1 20000); do echo "{\"i\":$i}"; done | rpk topic produce locations -k driver:1'
  kubectl -n rm get hpa keda-hpa-processor -w      # desired sobe (lag 20000 / 1000 → até 12)
  ```
  Documente nas notas a saída observada. Apague o Deployment de teste depois.
- [ ] **Teste do worker**: com o Deployment `worker` de teste (pause) e 50 workflows iniciados sem worker real (`temporal workflow start --task-queue ride --type RideWorkflow --workflow-id kedatest-$i` em loop), `keda-hpa-worker` sobe acima de 1; depois `temporal workflow terminate --query 'WorkflowId STARTS_WITH "kedatest-"'`.
- [ ] Reaplicar o Tilt não reseta as réplicas escaladas (confirma que o chart da I06 omite `replicas`).

## Como testar

```bash
make up
kubectl top pods -A | head
kubectl get scaledobject,hpa -n rm
kubectl -n rm describe scaledobject processor
kubectl -n rm-infra logs deploy/keda-operator | grep -i -E 'error|processor|worker' | tail
```

## Armadilhas

- **`allowIdleConsumers`**: com `true`, o KEDA pode passar de 12 réplicas ociosas; o contrato exige máximo 12.
- **Group inexistente**: antes do primeiro commit do group `processor`, o scaler Kafka reporta lag 0 ou erro conforme `offsetResetPolicy`; não confunda com falha.
- **Scaler `temporal`** precisa de KEDA ≥ 2.17 e de um Temporal server com suporte a estatísticas de backlog (≥ 1.25); senão use o Plano B.
- **`kubelet-insecure-tls`** é obrigatório no kind (certificados autoassinados); sem ele, `kubectl top` falha e o HPA de CPU fica `<unknown>`.
- **Dois controladores de escala**: nunca habilite `hpa.enabled` no values do processor/worker (I06) junto com `ScaledObject`; o KEDA cria o próprio HPA.
- **Caminhos no Tiltfile**: `deploy/helm/scaling` é referenciado a partir de `deploy/infra/keda/`; use caminhos relativos ao sub-Tiltfile ou `config.main_dir`.

## Notas do implementador

