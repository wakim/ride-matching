# Redpanda

Local Kafka for the project: one Redpanda broker in `rm-infra`, reachable at
`redpanda.rm-infra.svc:9092` without TLS/SASL (contracts `docs/contracts/kafka.md` and
`docs/contracts/config.md`).

- Chart `redpanda/redpanda` **5.9.15** (`https://charts.redpanda.com`) with image
  `docker.redpanda.com/redpandadata/redpanda:v24.2.7` (`values.yaml`).
- `topics-job.yaml` creates/updates `locations` (12 partitions, 1 h),
  `ride-events` (12 partitions, 7 d) and `ride-events.dlq` (1 partition, 7 d).
  It is idempotent and `make up` re-applies it.
- No Kafka port-forward: the broker advertises
  `redpanda-0.redpanda.rm-infra.svc.cluster.local.:9092`. To debug use
  `kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk ...`.
- Redpanda Console is enabled (`console.enabled: true` in `values.yaml`): a web UI
  to browse topics, messages, consumer groups and lag. `make forwards` exposes it
  at `http://localhost:8080` (Service `redpanda-console`, namespace `rm-infra`).

```bash
kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk topic list
kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk topic describe locations -c
kubectl -n rm-infra delete job redpanda-topics --ignore-not-found
kubectl apply -f deploy/infra/redpanda/topics-job.yaml
kubectl -n rm-infra logs job/redpanda-topics
```
