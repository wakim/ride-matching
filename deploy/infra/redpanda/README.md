# Redpanda

Kafka local do projeto: um broker Redpanda em `rm-infra`, acessível em
`redpanda.rm-infra.svc:9092` sem TLS/SASL (contratos `docs/contracts/kafka.md` e
`docs/contracts/config.md`).

- Chart `redpanda/redpanda` **5.9.15** (`https://charts.redpanda.com`) com a imagem
  `docker.redpanda.com/redpandadata/redpanda:v24.2.7` (`values.yaml`).
- `topics-job.yaml` cria/ajusta `locations` (12 partições, 1 h), `ride-events`
  (12 partições, 7 d) e `ride-events.dlq` (1 partição, 7 d). É idempotente e o Tilt o
  reexecuta quando o arquivo muda.
- Sem port-forward do Kafka: o broker anuncia `redpanda-0.redpanda.rm-infra.svc.cluster.local.:9092`.
  Para depurar use `kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk ...`.

```bash
kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk topic list
kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk topic describe locations -c
tilt trigger redpanda-topics && kubectl -n rm-infra logs job/redpanda-topics
```
