---
id: I02
title: Redpanda and topic creation
track: infra
status: review
assignee: subagent-I02
depends_on: [I01]
contracts: [kafka.md, config.md]
---

## Context

The project's Kafka is Redpanda (Kafka API). It hosts the two domain topics, `locations` and `ride-events`, plus the DLQ (`docs/contracts/kafka.md`). No service creates topics on its own (`auto_create_topics_enabled=false`), so this task also creates the topics with the partitions and retentions from the contract. The base Tilt, the `rm-infra` namespace, and the `deps()` helper come from I01.

## Objective

Single-broker Redpanda running in `rm-infra`, accessible at `redpanda.rm-infra.svc:9092` without TLS/SASL, with the three topics created idempotently by a Job.

## Scope

**In scope**

- Values for the official Redpanda chart.
- Job to create/adjust topics with `rpk`.
- `deploy/infra/redpanda/Tiltfile` with the `redpanda` and `redpanda-topics` resources.

**Out of scope**

- Redpanda Console (optional, disabled).
- Scraping of Redpanda metrics (I07 creates the monitor; here we only ensure labels and the admin port `9644`).
- Service integration tests (they use testcontainers, not the cluster).

## Files

May create/change:

- `deploy/infra/redpanda/**` (`values.yaml`, `topics-job.yaml`, `Tiltfile`, `README.md` optional)

## Specification

### 1. Chart

- Repository: `https://charts.redpanda.com` (local name `redpanda`), chart `redpanda/redpanda`. Pin a 5.9.x version (or the latest in the 5.x line that supports `v24.2.7`) and record it in a comment in `values.yaml`.
- Release `redpanda`, namespace `rm-infra`.
- Image same as the integration tests: `docker.redpanda.com/redpandadata/redpanda:v24.2.7`.

### 2. `deploy/infra/redpanda/values.yaml` (skeleton)

```yaml
# chart redpanda/redpanda <pinned version>
fullnameOverride: redpanda          # Headless Service "redpanda" → redpanda.rm-infra.svc
image:
  repository: docker.redpanda.com/redpandadata/redpanda
  tag: v24.2.7
statefulset:
  replicas: 1
  sideCars:
    configWatcher:
      enabled: false
tls:
  enabled: false
auth:
  sasl:
    enabled: false
external:
  enabled: false
listeners:
  kafka:
    port: 9092                      # the chart uses 9093 by default; the contract requires 9092
    tls:
      enabled: false
  admin:
    port: 9644
    tls:
      enabled: false
  http:
    enabled: false                  # pandaproxy is not used
  schemaRegistry:
    enabled: false
  rpc:
    port: 33145
config:
  cluster:
    auto_create_topics_enabled: false
    default_topic_replications: 1
  tunable:
    log_retention_ms: 604800000
resources:
  cpu:
    cores: 1
    overprovisioned: true
  memory:
    container:
      max: 2Gi
storage:
  persistentVolume:
    enabled: true
    size: 5Gi
console:
  enabled: false
monitoring:
  enabled: false                    # I07 creates the PodMonitor without depending on the CRD here
tuning:
  tune_aio_events: false
logging:
  logLevel: info
```

If the pinned chart version has different keys, adjust while keeping the **results**: Kafka port 9092, no TLS/SASL, 1 replica, auto-creation disabled, `redpanda` service in `rm-infra`.

### 3. Topics (`kafka.md#topics`)

| Topic | Partitions | Replication | `retention.ms` | `cleanup.policy` |
|---|---|---|---|---|
| `locations` | 12 | 1 | `3600000` (1 h) | `delete` |
| `ride-events` | 12 | 1 | `604800000` (7 d) | `delete` |
| `ride-events.dlq` | 1 | 1 | `604800000` (7 d) | `delete` |

`deploy/infra/redpanda/topics-job.yaml`: `Job` `redpanda-topics` in `rm-infra`, Redpanda image (has `rpk`), `backoffLimit: 10`, `ttlSecondsAfterFinished` **absent** (Tilt needs to see the Job completed). Idempotent script:

```bash
set -euo pipefail
B=redpanda.rm-infra.svc:9092
until rpk cluster info -X brokers=$B >/dev/null 2>&1; do echo "aguardando broker"; sleep 2; done
ensure() {  # name partitions retention
  if rpk topic describe "$1" -X brokers=$B >/dev/null 2>&1; then
    rpk topic alter-config "$1" --set retention.ms="$3" --set cleanup.policy=delete -X brokers=$B
    have=$(rpk topic describe "$1" -X brokers=$B -p | tail -n +2 | wc -l)
    if [ "$have" -lt "$2" ]; then rpk topic add-partitions "$1" --num $(( $2 - have )) -X brokers=$B; fi
  else
    rpk topic create "$1" -p "$2" -r 1 -c retention.ms="$3" -c cleanup.policy=delete -X brokers=$B
  fi
}
ensure locations 12 3600000
ensure ride-events 12 604800000
ensure ride-events.dlq 1 604800000
rpk topic list -X brokers=$B
```

(Adjust the partition count to the output format of `rpk` in the version used; the important thing is: exists → adjust config, does not exist → create.)

### 4. `deploy/infra/redpanda/Tiltfile`

```python
load('ext://helm_resource', 'helm_resource', 'helm_repo')
load('../../kind/lib/Tiltfile', 'deps')

helm_repo('redpanda', 'https://charts.redpanda.com', resource_name='repo-redpanda', labels=['infra'])
helm_resource('redpanda', 'redpanda/redpanda', namespace='rm-infra',
              flags=['--version', '<pinned version>', '-f', 'values.yaml', '--wait', '--timeout', '10m'],
              resource_deps=['repo-redpanda'] + deps('namespaces'),
              labels=['infra'])

k8s_yaml('topics-job.yaml')
k8s_resource('redpanda-topics', resource_deps=['redpanda'], labels=['infra'])
```

Services that produce/consume (I06) depend on `redpanda-topics`, not `redpanda`.

## Metrics and logs

- Redpanda exposes metrics at `:9644/public_metrics` (and `/metrics`). Ensure the pod has the label `app.kubernetes.io/name: redpanda` and the container port `admin` 9644; I07 uses this in the `PodMonitor`.
- Metrics relevant to dashboards (Q03): `redpanda_kafka_consumer_group_lag_sum` (or the version's equivalent), `redpanda_kafka_request_bytes_total`.

## Acceptance criteria

- [ ] `tilt up` leaves `redpanda` and `redpanda-topics` green. *(Tilt não está instalado no ambiente do subagente; equivalente verificado no kind-rm: release Helm `redpanda` `deployed` + Job `redpanda-topics` `Complete`.)*
- [x] `kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk topic list` shows `locations` (12), `ride-events` (12), `ride-events.dlq` (1).
- [x] `rpk topic describe locations -c` shows `retention.ms=3600000`; `ride-events` and `.dlq` show `604800000`.
- [x] `rpk cluster config get auto_create_topics_enabled` = `false`; producing to a nonexistent topic fails.
- [x] From a pod in `rm` (`kubectl run -n rm kcat --rm -it --image=edenhill/kcat:1.7.1 -- -b redpanda.rm-infra.svc:9092 -L`) the metadata lists the broker on port 9092.
- [x] Running the Job again (`tilt trigger redpanda-topics`) finishes successfully without changing partitions.
- [x] Produce and consume: `rpk topic produce locations -k driver:1` + `rpk topic consume locations -n 1` work.

## How to test

```bash
make up
kubectl -n rm-infra get pods,svc
kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk topic list
kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk topic describe locations -c
kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk cluster config get auto_create_topics_enabled
tilt trigger redpanda-topics && kubectl -n rm-infra logs job/redpanda-topics
```

## Pitfalls

- **The chart's default port is 9093** for the internal listener. Without `listeners.kafka.port: 9092`, all services break (the default for `KAFKA_BROKERS` is `:9092`).
- **TLS enabled by default** in the chart and, with it, a dependency on cert-manager. Disable it in `tls.enabled` **and** in each listener.
- **Advertised address**: the broker advertises `redpanda-0.redpanda.rm-infra.svc.cluster.local.:9092`. That's why host port-forwarding to 9092 doesn't work for Kafka clients; use `kubectl exec ... rpk` for debugging.
- **Resources**: Redpanda reserves memory aggressively; `overprovisioned: true` and `memory.container.max` prevent it from taking down the kind node.
- **Immutable Job**: changing the script requires recreating the Job; Tilt does this when it detects a change, but a manual `kubectl apply` would fail.
- `ttlSecondsAfterFinished` would make the Job disappear and Tilt recreate it in a loop.

## Implementer notes

- **Chart pinado em `redpanda/redpanda` 5.9.15.** É o último 5.9.x cujo `appVersion` é `v24.2.7` (o 5.9.31 já aponta para `v24.3.18`); a imagem também é fixada em `v24.2.7`. O valor está no comentário de `values.yaml` e no `--version` do `Tiltfile`.
- **`values.yaml`** segue o esqueleto da task e foi conferido contra o chart 5.9.15 com `helm lint` e `helm template`. Resultado renderizado: 1 réplica, PVC 5Gi, CPU 1/memória 2Gi, sem TLS/SASL/external, Kafka interno em 9092, admin 9644, `auto_create_topics_enabled=false`, `default_topic_replications=1` e `log_retention_ms=604800000`.
  - Adicionei `external.service.enabled: false` além de `external.enabled: false` para não criar Service externo.
  - `statefulset.sideCars.configWatcher.enabled: false` é aceito, mas no chart 5.9.x o container `sidecar` existe de qualquer forma (a flag só controla o watch de credenciais SASL). Mantido conforme a task.
  - `listeners.http` e `listeners.schemaRegistry` desabilitados; o chart ainda gera as entradas internas 8082/8081 no `redpanda.yaml`, mas elas não são expostas no Service. Sem impacto no contrato.
- **`topics-job.yaml`**: script idempotente (existe → `alter-config` e completa partições; não existe → `create`). A contagem de partições usa `rpk topic list` (colunas NAME/PARTITIONS/REPLICAS no v24.2.7) em vez de `rpk topic describe -p`, cuja saída é uma tabela com cabeçalho. Sintaxe validada com `bash -n`; manifesto validado com `kubectl apply --dry-run=client`.
- **Verificação real**: o cluster `kind-rm` já estava de pé (Docker, Tilt, Helm e rpk não estão no PATH do subagente). Instalei o chart com um binário do Helm baixado em diretório temporário (`helm upgrade --install redpanda ... --wait`) e apliquei o Job com `kubectl`. Todas as checagens manuais da task passaram, incluindo o kcat a partir do namespace `rm` (broker em `redpanda-0.redpanda.rm-infra.svc.cluster.local.:9092`) e a reexecução do Job sem mudança de partições.
- `tilt up` em si não foi executado (Tilt ausente no ambiente do subagente); o critério correspondente ficou desmarcado e foi verificado pelo equivalente acima.
- Nenhum arquivo compartilhado foi alterado: o `Tiltfile` raiz do I01 já incluía `deploy/infra/redpanda/Tiltfile` em `SUBTILTFILES`.
- Ao final, o release `redpanda` e o Job `redpanda-topics` permanecem instalados no cluster `kind-rm`.

