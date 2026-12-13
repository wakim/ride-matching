# Temporal

Temporal server + UI (chart `temporal/temporal` 1.9.0 = server 1.32.3, UI 2.59.0)
in `rm-infra`, persisting to the Postgres from I03 (`postgres.rm-infra.svc`).

- Frontend: `temporal-frontend.rm-infra.svc:7233`
- UI: <http://localhost:8233> (Tilt forwards `svc/temporal-web` 8080)
- Namespace: `default`, retention 3d; created by the chart's post-install Job
- Databases: `temporal` and `temporal_visibility` (created by I03); the chart
  applies/updates the schema with a pre-install/pre-upgrade Job.

`numHistoryShards` is 64 and cannot change after the first schema setup.

## Search Attributes

`search-attributes/` is a small Helm chart installed right after Temporal
(release `temporal-search-attributes`, namespace `rm-infra`). Its hook Job
registers `RideStatus`, `PassengerID`, `DriverID` and `RideID` (all
`Keyword`) with `temporal operator search-attribute create`; it lists first
and tolerates "already exists", so it is idempotent and runs on every
`make up`.

Search Attributes are per namespace and per cluster. A Temporal dev server
keeps them in memory, so they are lost when it is reset (kind down/up, a wiped
Postgres volume or a recreated namespace); the next deploy re-registers them.
Requesting a ride before that fails the workflow task with "no mapping defined
for search attribute", so re-run the deploy (or the chart) after a reset.

## Check

```bash
A="--address temporal-frontend.rm-infra.svc:7233"
kubectl -n rm-infra exec deploy/temporal-admintools -- temporal operator cluster health $A
kubectl -n rm-infra exec deploy/temporal-admintools -- temporal operator namespace list $A
kubectl -n rm-infra exec deploy/temporal-admintools -- temporal operator search-attribute list $A
```

Without a cluster:

```bash
helm template temporal temporal/temporal --version 1.9.0 -n rm-infra -f values.yaml
```
