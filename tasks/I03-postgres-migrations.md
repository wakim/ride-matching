---
id: I03
title: Postgres, migrations, seed and Job cmd/migrate
track: infra
status: review
assignee: subagent-I03
depends_on: [I01, F02]
contracts: [database.md, config.md]
---

## Context

Postgres is the arbiter of double-match (ADR-02) and the origin of the outbox (ADR-04). A single Postgres 16 server in `rm-infra` hosts the `rm` application database and the Temporal databases (`temporal`, `temporal_visibility`, used by I05). The schema and seed are in `docs/contracts/database.md` and are applied by the `cmd/migrate` binary, run as a Job (Helm hook `pre-install,pre-upgrade`).

## Objective

Postgres accessible at `postgres.rm-infra.svc:5432` (user `rm`, password `rm`, database `rm`) and on the host via port-forward `15432` (`config.md`, C25), `temporal` and `temporal_visibility` databases created, migrations `001_init` and seed applied by an idempotent `migrate` Job.

## Scope

**In scope**

- Bitnami PostgreSQL chart values (with documented plan B).
- `db/migrations/001_init.{up,down}.sql`, `db/seed/seed.sql`, `db/embed.go`.
- `cmd/migrate/main.go` (golang-migrate + seed).
- Minimal chart for the `migrate` Job with hooks and the component's `Tiltfile` (including the `docker_build` for `ridematching/migrate`).

**Out of scope**

- Temporal (I05), which only consumes the databases created here.
- Any business writes to the tables.

## Files

May create/change:

- `deploy/infra/postgres/**` (`values.yaml`, `Tiltfile`, `migrate/` chart)
- `db/**` (`migrations/`, `seed/`, `embed.go`)
- `cmd/migrate/**`
- `go.mod`, `go.sum` (adding `github.com/golang-migrate/migrate/v4`)

## Specification

### 1. Postgres (Bitnami chart)

- Chart: `oci://registry-1.docker.io/bitnamicharts/postgresql`, 16.x line of the chart (Postgres 16). Pin the version.
- Release `postgres`, namespace `rm-infra`.

`deploy/infra/postgres/values.yaml`:

```yaml
fullnameOverride: postgres            # Service "postgres" → postgres.rm-infra.svc:5432
image:
  # Since 2025 Bitnami has restricted free tags on docker.io/bitnami; use the legacy mirror
  repository: bitnamilegacy/postgresql
  tag: "16.6.0-debian-12-r2"          # pin an existing 16.x tag
global:
  security:
    allowInsecureImages: true         # required by the chart when changing the image repository
auth:
  username: rm
  password: rm
  database: rm
  postgresPassword: postgres
architecture: standalone
primary:
  extendedConfiguration: |
    max_connections = 200
    shared_buffers = 256MB
  initdb:
    scripts:
      00-temporal.sql: |
        CREATE DATABASE temporal OWNER rm;
        CREATE DATABASE temporal_visibility OWNER rm;
  persistence:
    enabled: true
    size: 5Gi
  resources:
    requests: { cpu: 100m, memory: 256Mi }
    limits:   { cpu: "1",  memory: 1Gi }
metrics:
  enabled: false
```

**Plan B** (if the Bitnami image cannot be pulled): replace the chart with your own manifests in `deploy/infra/postgres/manifests/` using the official `postgres:16` image: `StatefulSet postgres` (1 replica, PVC 5Gi, env `POSTGRES_USER=rm`, `POSTGRES_PASSWORD=rm`, `POSTGRES_DB=rm`), `ConfigMap` with `/docker-entrypoint-initdb.d/00-temporal.sql` equal to the above, `Service postgres` port 5432, readiness `pg_isready -U rm -d rm`. The observable result must be identical. Record the choice in the notes.

The initdb script only runs with an empty volume; document that changing this requires `make down`/deleting the PVC.

### 2. Migrations and seed

`db/migrations/001_init.up.sql`: **exactly** the SQL from the "Schema" section of `database.md` (tables `drivers`, `passengers`, `rides`, `offers`, `payments`, `outbox` and the indexes `rides_active`, `outbox_pending`). Pay attention to the round 2 columns: `offers.seq integer NOT NULL` with `UNIQUE (ride_id, seq)` (C01) and `outbox.traceparent text NULL` (C13).

`db/migrations/001_init.down.sql`:

```sql
DROP TABLE IF EXISTS outbox;
DROP TABLE IF EXISTS payments;
DROP TABLE IF EXISTS offers;
DROP TABLE IF EXISTS rides;
DROP TABLE IF EXISTS passengers;
DROP TABLE IF EXISTS drivers;
```

`db/seed/seed.sql` (idempotent):

```sql
INSERT INTO drivers (id, name, status)
SELECT g, 'Motorista ' || g, 'AVAILABLE' FROM generate_series(1, 2000) g
ON CONFLICT DO NOTHING;
INSERT INTO passengers (id, name)
SELECT g, 'Passageiro ' || g FROM generate_series(1, 1000) g
ON CONFLICT DO NOTHING;
```

`db/embed.go`:

```go
package db

import "embed"

//go:embed migrations/*.sql
var Migrations embed.FS

//go:embed seed/*.sql
var Seed embed.FS
```

### 3. `cmd/migrate/main.go`

Flow:

1. `cfg, _ := config.Load("migrate")`; logger `logx.New`. Specific flags/env: `MIGRATE_SEED` (bool, default `true`), `MIGRATE_TIMEOUT_S` (default `120`).
2. Wait for Postgres: `pgx.NewPool` (F02) with a ctx from `MIGRATE_TIMEOUT_S`.
3. Apply migrations with `github.com/golang-migrate/migrate/v4`:
   - source: `source/iofs` over `db.Migrations` (subdir `migrations`);
   - database: `database/pgx/v5` driver; convert the DSN `postgres://…` to `pgx5://…`.
   - `m.Up()`; `migrate.ErrNoChange` is success. Log with the final version (`m.Version()`).
   - `dirty` state → clear error saying how to fix it (`migrate force`), without forcing automatically.
4. If `MIGRATE_SEED`, run `seed/seed.sql` in a transaction.
5. Exit with 0; any error → `error` log and `os.Exit(1)`.

Useful optional: `migrate down` subcommand via `os.Args[1] == "down"` for development (only `Steps(-1)`).

It does not start an admin server (it is a short-lived Job); a documented exception to the `conventions.md` rule.

### 4. `migrate` Job with Helm hook

Minimal chart `deploy/infra/postgres/migrate/` (`Chart.yaml`, `values.yaml`, `templates/job.yaml`):

```yaml
apiVersion: batch/v1
kind: Job
metadata:
  name: migrate
  annotations:
    "helm.sh/hook": pre-install,pre-upgrade
    "helm.sh/hook-weight": "0"
    "helm.sh/hook-delete-policy": before-hook-creation
spec:
  backoffLimit: 6
  template:
    spec:
      restartPolicy: OnFailure
      containers:
        - name: migrate
          image: "{{ .Values.image.repository }}:{{ .Values.image.tag }}"
          env:
            - { name: SERVICE_NAME, value: migrate }
            - { name: PG_DSN, value: "postgres://rm:rm@postgres.rm-infra.svc:5432/rm?sslmode=disable" }
            - { name: OTEL_EXPORTER_OTLP_ENDPOINT, value: "" }
            - name: POD_NAME                  # injected into all pods (C20)
              valueFrom: { fieldRef: { fieldPath: metadata.name } }
          resources:
            requests: { cpu: 50m, memory: 64Mi }
            limits:   { cpu: 500m, memory: 128Mi }
```

Release `migrate`, namespace `rm`. Since the chart only has hooks, use a trivial non-hook `ConfigMap` (`migrate-info`) so the release actually exists.

### 5. `deploy/infra/postgres/Tiltfile`

```python
load('ext://helm_resource', 'helm_resource')
load('../../kind/lib/Tiltfile', 'deps')

helm_resource('postgres', 'oci://registry-1.docker.io/bitnamicharts/postgresql', namespace='rm-infra',
              flags=['--version', '<version>', '-f', 'values.yaml', '--wait', '--timeout', '10m'],
              port_forwards=['15432:5432'],   # config.md: Postgres on the host at 15432 (C25)
              resource_deps=deps('namespaces'), labels=['infra'])

docker_build('ridematching/migrate', config.main_dir,
             build_args={'SERVICE': 'migrate'},
             only=['go.mod', 'go.sum', 'cmd/migrate', 'internal', 'db'])

helm_resource('migrate', 'migrate', namespace='rm',
              image_deps=['ridematching/migrate'],
              image_keys=[('image.repository', 'image.tag')],
              flags=['--wait', '--timeout', '5m'],
              resource_deps=['postgres'], labels=['infra'])
```

`helm_resource` uses a real `helm upgrade --install`, so the hooks run; with `--wait`, the resource only turns green after the Job finishes. Services that use Postgres (I06) and Temporal (I05) depend on `migrate`/`postgres` via `deps()`.

## Metrics and logs

- `cmd/migrate` logs in JSON: `migrations applied` with `version` and `dirty`, `seed applied` with counts (`drivers`, `passengers` from `SELECT count(*)`).
- No Prometheus metrics (short-lived Job).

## Acceptance criteria

- [x] `tilt up` leaves `postgres` and `migrate` green; `kubectl -n rm get job migrate` with `COMPLETIONS 1/1`. (Tilt itself was not run: the environment has Podman but no Docker CLI for Tilt's `docker_build`. The same Helm releases were applied directly: `postgres-0` Ready and the `migrate` Job `Complete 1/1`; the Tiltfile executes and registers both resources.)
- [x] `psql` (via `kubectl -n rm-infra exec postgres-0 -- psql -U rm -d rm`) shows the 6 tables and `schema_migrations` at version 1, `dirty = f`. (Ran with `PGPASSWORD=rm`: the server asks for a password over TCP.)
- [x] `\d offers` shows the `seq` column and the `UNIQUE (ride_id, seq)` constraint; `\d outbox` shows `traceparent text` (nullable).
- [x] From the host, `psql postgres://rm:rm@localhost:15432/rm -c 'select 1'` works with Tilt running. (Port-forward `15432:5432` reachable and `select 1` succeeded through a psql container; there is no psql binary on the Windows host.)
- [x] The `migrate` Job receives `PG_DSN` and `POD_NAME` (Downward API). (`POD_NAME` is `valueFrom.fieldRef: metadata.name`.)
- [x] `SELECT count(*) FROM drivers` = 2000 and `passengers` = 1000, all drivers `AVAILABLE`.
- [x] `\l` lists `rm`, `temporal`, `temporal_visibility` (owners `rm`).
- [x] Running the Job again (`tilt trigger migrate`) finishes successfully, without duplicating seed (same counts). (No Tilt was running; re-ran with `helm upgrade migrate ...`, which triggers the pre-upgrade hook: Job `Complete 1/1`, counts still 2000/1000.)
- [ ] Integration test for `cmd/migrate` or `db` (`//go:build integration`, `postgres:16` via testcontainers): applies up, applies again (no change), checks the `rides_active` and `outbox_pending` indexes in `pg_indexes`, the uniqueness of `offers (ride_id, seq)` (a second INSERT with the same pair fails) and the `outbox.traceparent` column, applies down and the tables disappear. (Not written: automated tests are out of scope per AGENTS.md. The equivalent checks were run manually against `postgres:16`.)
- [ ] Seed integration test: two runs → 2000/1000. (Not written: tests out of scope; verified manually, two runs kept 2000/1000.)
- [x] `go build ./cmd/migrate` and `docker build --build-arg SERVICE=migrate .` work. (`go build` passed; the Dockerfile built with `podman build --build-arg SERVICE=migrate .`, since Docker is not installed.)

## How to test

```bash
go test -tags=integration ./db/... ./cmd/migrate/... -count=1 -v
make up
kubectl -n rm logs job/migrate
kubectl -n rm-infra exec -it postgres-0 -- psql -U rm -d rm -c '\dt' -c 'select count(*) from drivers' -c 'select * from schema_migrations'
kubectl -n rm-infra exec -it postgres-0 -- psql -U rm -d rm -c '\l'
```

## Pitfalls

- **Service name**: without `fullnameOverride: postgres` the chart creates `postgres-postgresql`, breaking the default `PG_DSN`.
- **Bitnami images**: since 2025 many tags have disappeared from `docker.io/bitnami`. Test the pull first; if it fails, go to Plan B without wasting time.
- **`initdb.scripts` runs only once** (empty volume). If the PVC already existed without the Temporal databases, I05 fails; document `kubectl -n rm-infra delete pvc data-postgres-0`.
- **golang-migrate DSN**: the `pgx/v5` driver registers the `pgx5://` scheme; passing `postgres://` results in "unknown driver".
- **Hooks and `--wait`**: a Job hook with `hook-delete-policy: hook-succeeded` would disappear before Tilt observes it; use `before-hook-creation`.
- **Seed and `SIM_DRIVERS`**: the seed goes up to 2000/1000; do not change it, the simulator depends on it (`database.md#seed-dbseedseedsql-idempotent`).
- **Extensions in `temporal_visibility`**: Temporal's visibility schema for Postgres may create `btree_gin`; since `rm` owns the database and the extension is "trusted" in PG16, it works. Do not restrict `rm`'s permissions.

## Implementer notes

Implemented on branch `task/I03-postgres-migrations` (assignee `subagent-I03`).

### Decisions

- **Chart version**: pinned `postgresql` chart `16.7.27` (last of the 16.x chart line) with image `bitnamilegacy/postgresql:16.6.0-debian-12-r2`. That chart's default `appVersion` is 17.6.0, but `values.yaml` overrides the image to the 16.6.0 tag, so the running server is Postgres 16. `fullnameOverride: postgres` yields the `postgres` Service that `PG_DSN` expects.
- **Plan A worked**: the `bitnamilegacy` image pulls fine (verified in the kind cluster), so no Plan B manifests were added.
- **Seed names**: followed `database.md` (`'Driver ' || id`, `'Passenger ' || id`) instead of the Portuguese names in the task snippet; the repository was translated to English and the contract is the source of truth. Counts (2000/1000) are the same.
- **`deps('postgres')`** is used instead of a literal `resource_deps=['postgres']`, following rule 4 of `deploy/kind/lib/Tiltfile`.
- **`down` subcommand** skips the seed (the tables no longer exist after a down); `MIGRATE_SEED=false` also skips it.
- **DSN**: `postgres[ql]://` is rewritten to `pgx5://` with `net/url` before handing it to golang-migrate.

### Shared files

- `go.mod`/`go.sum`: added `github.com/golang-migrate/migrate/v4 v4.18.3` (with the `iofs` source and `pgx/v5` database driver). The `go` directive moved from `1.23` to `1.23.0` (required by the dependency) and `go mod tidy` bumped a few `golang.org/x/*` indirect versions.

### Verification

- `go build ./...`, `go vet ./...` and `golangci-lint run ./cmd/migrate/... ./db/...` are clean. Repo-wide `golangci-lint run ./...` only flags pre-existing gofmt differences in `internal/platform/{config,logx}` produced by the newer local Go toolchain; those files were not touched.
- Against a throwaway `postgres:16` container: up, up again (`ErrNoChange`), `rides_active`/`outbox_pending` indexes, unique `offers (ride_id, seq)`, nullable `outbox.traceparent`, down (tables gone) and up again.
- In the `kind-rm` cluster: Postgres chart installed, `migrate` Job `Complete 1/1` twice (pre-install and pre-upgrade hook), counts stay 2000/1000, `schema_migrations` at version 1 `dirty=f`, `temporal`/`temporal_visibility` owned by `rm`, port-forward 15432 reachable.

### Open items

- `tilt up` end-to-end was not run because Tilt's image build needs a Docker CLI (only Podman is installed here). The Helm releases and the Tiltfile were validated separately.
- Changing `initdb.scripts` after the PVC exists requires deleting `data-postgres-0` (documented in the task).
