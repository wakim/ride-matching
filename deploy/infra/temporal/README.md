# Temporal

Temporal server + UI (chart `temporal/temporal` 1.9.0 = server 1.32.3, UI 2.59.0)
in `rm-infra`, persisting to the Postgres from I03 (`postgres.rm-infra.svc`).

- Frontend: `temporal-frontend.rm-infra.svc:7233`
- UI: <http://localhost:8233> (Tilt forwards `svc/temporal-web` 8080)
- Namespace: `default`, retention 3d; created by the chart's post-install Job
- Databases: `temporal` and `temporal_visibility` (created by I03); the chart
  applies/updates the schema with a pre-install/pre-upgrade Job.

`numHistoryShards` is 64 and cannot change after the first schema setup.

## Check

```bash
A="--address temporal-frontend.rm-infra.svc:7233"
kubectl -n rm-infra exec deploy/temporal-admintools -- temporal operator cluster health $A
kubectl -n rm-infra exec deploy/temporal-admintools -- temporal operator namespace list $A
```

Without a cluster:

```bash
helm template temporal temporal/temporal --version 1.9.0 -n rm-infra -f values.yaml
```
