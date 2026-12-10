---
id: I02
title: Redpanda e criação de tópicos
track: infra
status: todo
assignee: ""
depends_on: [I01]
contracts: [kafka.md, config.md]
---

## Contexto

O Kafka do projeto é o Redpanda (API Kafka). Ele carrega os dois tópicos de domínio, `locations` e `ride-events`, mais a DLQ (`docs/contracts/kafka.md`). Nenhum serviço cria tópico sozinho (`auto_create_topics_enabled=false`), então esta tarefa também cria os tópicos com as partições e retenções do contrato. O Tilt base, o namespace `rm-infra` e o helper `deps()` vêm da I01.

## Objetivo

Redpanda de um broker rodando em `rm-infra`, acessível em `redpanda.rm-infra.svc:9092` sem TLS/SASL, com os três tópicos criados de forma idempotente por um Job.

## Escopo

**Dentro**

- Values do chart oficial do Redpanda.
- Job de criação/ajuste de tópicos com `rpk`.
- `deploy/infra/redpanda/Tiltfile` com os recursos `redpanda` e `redpanda-topics`.

**Fora**

- Redpanda Console (opcional, desligado).
- Scrape de métricas do Redpanda (I07 cria o monitor; aqui só garantimos labels e porta admin `9644`).
- Testes de integração dos serviços (usam testcontainers, não o cluster).

## Arquivos

Pode criar/alterar:

- `deploy/infra/redpanda/**` (`values.yaml`, `topics-job.yaml`, `Tiltfile`, `README.md` opcional)

## Especificação

### 1. Chart

- Repositório: `https://charts.redpanda.com` (nome local `redpanda`), chart `redpanda/redpanda`. Fixe uma versão 5.9.x (ou a mais recente da linha 5.x que suporte `v24.2.7`) e registre em comentário no `values.yaml`.
- Release `redpanda`, namespace `rm-infra`.
- Imagem igual à dos testes de integração: `docker.redpanda.com/redpandadata/redpanda:v24.2.7`.

### 2. `deploy/infra/redpanda/values.yaml` (esqueleto)

```yaml
# chart redpanda/redpanda <versão fixada>
fullnameOverride: redpanda          # Service headless "redpanda" → redpanda.rm-infra.svc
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
    port: 9092                      # o chart usa 9093 por padrão; o contrato exige 9092
    tls:
      enabled: false
  admin:
    port: 9644
    tls:
      enabled: false
  http:
    enabled: false                  # pandaproxy não é usado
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
  enabled: false                    # I07 cria o PodMonitor sem depender do CRD aqui
tuning:
  tune_aio_events: false
logging:
  logLevel: info
```

Se a versão fixada do chart tiver chaves diferentes, ajuste mantendo os **resultados**: porta Kafka 9092, sem TLS/SASL, 1 réplica, auto-criação desligada, serviço `redpanda` em `rm-infra`.

### 3. Tópicos (`kafka.md#tópicos`)

| Tópico | Partições | Replicação | `retention.ms` | `cleanup.policy` |
|---|---|---|---|---|
| `locations` | 12 | 1 | `3600000` (1 h) | `delete` |
| `ride-events` | 12 | 1 | `604800000` (7 d) | `delete` |
| `ride-events.dlq` | 1 | 1 | `604800000` (7 d) | `delete` |

`deploy/infra/redpanda/topics-job.yaml`: `Job` `redpanda-topics` em `rm-infra`, imagem do Redpanda (tem `rpk`), `backoffLimit: 10`, `ttlSecondsAfterFinished` **ausente** (o Tilt precisa ver o Job concluído). Script idempotente:

```bash
set -euo pipefail
B=redpanda.rm-infra.svc:9092
until rpk cluster info -X brokers=$B >/dev/null 2>&1; do echo "aguardando broker"; sleep 2; done
ensure() {  # nome partições retenção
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

(Ajuste a contagem de partições ao formato de saída do `rpk` da versão usada; o importante é: existe → ajusta config, não existe → cria.)

### 4. `deploy/infra/redpanda/Tiltfile`

```python
load('ext://helm_resource', 'helm_resource', 'helm_repo')
load('../../kind/lib/Tiltfile', 'deps')

helm_repo('redpanda', 'https://charts.redpanda.com', resource_name='repo-redpanda', labels=['infra'])
helm_resource('redpanda', 'redpanda/redpanda', namespace='rm-infra',
              flags=['--version', '<versão fixada>', '-f', 'values.yaml', '--wait', '--timeout', '10m'],
              resource_deps=['repo-redpanda'] + deps('namespaces'),
              labels=['infra'])

k8s_yaml('topics-job.yaml')
k8s_resource('redpanda-topics', resource_deps=['redpanda'], labels=['infra'])
```

Serviços que produzem/consomem (I06) dependem de `redpanda-topics`, não de `redpanda`.

## Métricas e logs

- O Redpanda expõe métricas em `:9644/public_metrics` (e `/metrics`). Garanta que o pod tenha a label `app.kubernetes.io/name: redpanda` e a porta de container `admin` 9644; a I07 usa isso no `PodMonitor`.
- Métricas relevantes para dashboards (Q03): `redpanda_kafka_consumer_group_lag_sum` (ou equivalente da versão), `redpanda_kafka_request_bytes_total`.

## Critérios de aceite

- [ ] `tilt up` deixa `redpanda` e `redpanda-topics` verdes.
- [ ] `kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk topic list` mostra `locations` (12), `ride-events` (12), `ride-events.dlq` (1).
- [ ] `rpk topic describe locations -c` mostra `retention.ms=3600000`; `ride-events` e `.dlq` mostram `604800000`.
- [ ] `rpk cluster config get auto_create_topics_enabled` = `false`; produzir num tópico inexistente falha.
- [ ] De um pod em `rm` (`kubectl run -n rm kcat --rm -it --image=edenhill/kcat:1.7.1 -- -b redpanda.rm-infra.svc:9092 -L`) os metadados listam o broker na porta 9092.
- [ ] Rodar o Job de novo (`tilt trigger redpanda-topics`) termina com sucesso sem alterar partições.
- [ ] Produzir e consumir: `rpk topic produce locations -k driver:1` + `rpk topic consume locations -n 1` funcionam.

## Como testar

```bash
make up
kubectl -n rm-infra get pods,svc
kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk topic list
kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk topic describe locations -c
kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk cluster config get auto_create_topics_enabled
tilt trigger redpanda-topics && kubectl -n rm-infra logs job/redpanda-topics
```

## Armadilhas

- **Porta padrão do chart é 9093** para o listener interno. Sem `listeners.kafka.port: 9092`, todos os serviços quebram (o default de `KAFKA_BROKERS` é `:9092`).
- **TLS ligado por padrão** no chart e, com ele, dependência de cert-manager. Desligue em `tls.enabled` **e** em cada listener.
- **Advertised address**: o broker anuncia `redpanda-0.redpanda.rm-infra.svc.cluster.local.:9092`. Por isso port-forward do host para 9092 não funciona para clientes Kafka; use `kubectl exec ... rpk` para depuração.
- **Recursos**: o Redpanda reserva memória agressivamente; `overprovisioned: true` e `memory.container.max` evitam que ele derrube o nó kind.
- **Job imutável**: mudar o script exige recriar o Job; o Tilt faz isso ao detectar mudança, mas um `kubectl apply` manual falharia.
- `ttlSecondsAfterFinished` faria o Job sumir e o Tilt recriá-lo em loop.

## Notas do implementador

