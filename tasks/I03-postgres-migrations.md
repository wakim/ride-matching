---
id: I03
title: Postgres, migrations, seed e Job cmd/migrate
track: infra
status: todo
assignee: ""
depends_on: [I01, F02]
contracts: [database.md, config.md]
---

## Contexto

O Postgres é o árbitro do double-match (ADR-02) e a origem da outbox (ADR-04). Um único servidor Postgres 16 em `rm-infra` hospeda o banco da aplicação `rm` e os bancos do Temporal (`temporal`, `temporal_visibility`, usados pela I05). O schema e o seed estão em `docs/contracts/database.md` e são aplicados pelo binário `cmd/migrate`, executado como Job (hook do Helm `pre-install,pre-upgrade`).

## Objetivo

Postgres acessível em `postgres.rm-infra.svc:5432` (usuário `rm`, senha `rm`, banco `rm`) e no host por port-forward `15432` (`config.md`, C25), bancos `temporal` e `temporal_visibility` criados, migrations `001_init` e seed aplicados por um Job `migrate` idempotente.

## Escopo

**Dentro**

- Values do chart Bitnami PostgreSQL (com plano B documentado).
- `db/migrations/001_init.{up,down}.sql`, `db/seed/seed.sql`, `db/embed.go`.
- `cmd/migrate/main.go` (golang-migrate + seed).
- Chart mínimo do Job `migrate` com hooks e o `Tiltfile` do componente (incluindo o `docker_build` de `ridematching/migrate`).

**Fora**

- Temporal (I05), que só consome os bancos criados aqui.
- Qualquer escrita de negócio nas tabelas.

## Arquivos

Pode criar/alterar:

- `deploy/infra/postgres/**` (`values.yaml`, `Tiltfile`, `migrate/` chart)
- `db/**` (`migrations/`, `seed/`, `embed.go`)
- `cmd/migrate/**`
- `go.mod`, `go.sum` (acréscimo de `github.com/golang-migrate/migrate/v4`)

## Especificação

### 1. Postgres (chart Bitnami)

- Chart: `oci://registry-1.docker.io/bitnamicharts/postgresql`, linha 16.x do chart (Postgres 16). Fixe a versão.
- Release `postgres`, namespace `rm-infra`.

`deploy/infra/postgres/values.yaml`:

```yaml
fullnameOverride: postgres            # Service "postgres" → postgres.rm-infra.svc:5432
image:
  # Desde 2025 a Bitnami restringiu as tags gratuitas em docker.io/bitnami; use o espelho legado
  repository: bitnamilegacy/postgresql
  tag: "16.6.0-debian-12-r2"          # fixe uma tag 16.x existente
global:
  security:
    allowInsecureImages: true         # exigido pelo chart ao trocar o repositório da imagem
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

**Plano B** (se a imagem Bitnami não puder ser baixada): substituir o chart por manifests próprios em `deploy/infra/postgres/manifests/` com imagem oficial `postgres:16`: `StatefulSet postgres` (1 réplica, PVC 5Gi, env `POSTGRES_USER=rm`, `POSTGRES_PASSWORD=rm`, `POSTGRES_DB=rm`), `ConfigMap` com `/docker-entrypoint-initdb.d/00-temporal.sql` igual ao acima, `Service postgres` porta 5432, readiness `pg_isready -U rm -d rm`. O resultado observável deve ser idêntico. Registre a escolha nas notas.

O script de initdb só roda com o volume vazio; documente que mudar isso exige `make down`/apagar o PVC.

### 2. Migrations e seed

`db/migrations/001_init.up.sql`: **exatamente** o SQL da seção "Schema" de `database.md` (tabelas `drivers`, `passengers`, `rides`, `offers`, `payments`, `outbox` e os índices `rides_active`, `outbox_pending`). Atenção às colunas da rodada 2: `offers.seq integer NOT NULL` com `UNIQUE (ride_id, seq)` (C01) e `outbox.traceparent text NULL` (C13).

`db/migrations/001_init.down.sql`:

```sql
DROP TABLE IF EXISTS outbox;
DROP TABLE IF EXISTS payments;
DROP TABLE IF EXISTS offers;
DROP TABLE IF EXISTS rides;
DROP TABLE IF EXISTS passengers;
DROP TABLE IF EXISTS drivers;
```

`db/seed/seed.sql` (idempotente):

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

Fluxo:

1. `cfg, _ := config.Load("migrate")`; logger `logx.New`. Flags/env específicos: `MIGRATE_SEED` (bool, default `true`), `MIGRATE_TIMEOUT_S` (default `120`).
2. Esperar o Postgres: `pgx.NewPool` (F02) com ctx de `MIGRATE_TIMEOUT_S`.
3. Aplicar migrations com `github.com/golang-migrate/migrate/v4`:
   - fonte: `source/iofs` sobre `db.Migrations` (subdir `migrations`);
   - banco: driver `database/pgx/v5`; converta o DSN `postgres://…` para `pgx5://…`.
   - `m.Up()`; `migrate.ErrNoChange` é sucesso. Log com versão final (`m.Version()`).
   - Estado `dirty` → erro claro dizendo como corrigir (`migrate force`), sem forçar automaticamente.
4. Se `MIGRATE_SEED`, executar `seed/seed.sql` numa transação.
5. Sair com 0; qualquer erro → log `error` e `os.Exit(1)`.

Opcional útil: subcomando `migrate down` via `os.Args[1] == "down"` para desenvolvimento (só `Steps(-1)`).

Não sobe servidor admin (é um Job de vida curta); exceção documentada à regra de `conventions.md`.

### 4. Job `migrate` com hook do Helm

Chart mínimo `deploy/infra/postgres/migrate/` (`Chart.yaml`, `values.yaml`, `templates/job.yaml`):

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
            - name: POD_NAME                  # injetado em todos os pods (C20)
              valueFrom: { fieldRef: { fieldPath: metadata.name } }
          resources:
            requests: { cpu: 50m, memory: 64Mi }
            limits:   { cpu: 500m, memory: 128Mi }
```

Release `migrate`, namespace `rm`. Como o chart só tem hooks, use um `ConfigMap` não-hook trivial (`migrate-info`) para o release existir de fato.

### 5. `deploy/infra/postgres/Tiltfile`

```python
load('ext://helm_resource', 'helm_resource')
load('../../kind/lib/Tiltfile', 'deps')

helm_resource('postgres', 'oci://registry-1.docker.io/bitnamicharts/postgresql', namespace='rm-infra',
              flags=['--version', '<versão>', '-f', 'values.yaml', '--wait', '--timeout', '10m'],
              port_forwards=['15432:5432'],   # config.md: Postgres no host em 15432 (C25)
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

`helm_resource` usa `helm upgrade --install` de verdade, então os hooks rodam; com `--wait`, o recurso só fica verde depois do Job terminar. Serviços que usam Postgres (I06) e o Temporal (I05) dependem de `migrate`/`postgres` via `deps()`.

## Métricas e logs

- `cmd/migrate` loga em JSON: `migrations applied` com `version` e `dirty`, `seed applied` com contagens (`drivers`, `passengers` de `SELECT count(*)`).
- Sem métricas Prometheus (Job curto).

## Critérios de aceite

- [ ] `tilt up` deixa `postgres` e `migrate` verdes; `kubectl -n rm get job migrate` com `COMPLETIONS 1/1`.
- [ ] `psql` (via `kubectl -n rm-infra exec postgres-0 -- psql -U rm -d rm`) mostra as 6 tabelas e `schema_migrations` na versão 1, `dirty = f`.
- [ ] `\d offers` mostra a coluna `seq` e a constraint `UNIQUE (ride_id, seq)`; `\d outbox` mostra `traceparent text` (nullable).
- [ ] Do host, `psql postgres://rm:rm@localhost:15432/rm -c 'select 1'` funciona com o Tilt de pé.
- [ ] O Job `migrate` recebe `PG_DSN` e `POD_NAME` (Downward API).
- [ ] `SELECT count(*) FROM drivers` = 2000 e `passengers` = 1000, todos os motoristas `AVAILABLE`.
- [ ] `\l` lista `rm`, `temporal`, `temporal_visibility` (donos `rm`).
- [ ] Rodar o Job de novo (`tilt trigger migrate`) termina com sucesso, sem duplicar seed (contagens iguais).
- [ ] Teste de integração `cmd/migrate` ou `db` (`//go:build integration`, `postgres:16` via testcontainers): aplica up, aplica de novo (sem mudança), confere índices `rides_active` e `outbox_pending` em `pg_indexes`, a unicidade de `offers (ride_id, seq)` (segundo INSERT com mesmo par falha) e a coluna `outbox.traceparent`, aplica down e as tabelas somem.
- [ ] Teste de integração do seed: duas execuções → 2000/1000.
- [ ] `go build ./cmd/migrate` e `docker build --build-arg SERVICE=migrate .` funcionam.

## Como testar

```bash
go test -tags=integration ./db/... ./cmd/migrate/... -count=1 -v
make up
kubectl -n rm logs job/migrate
kubectl -n rm-infra exec -it postgres-0 -- psql -U rm -d rm -c '\dt' -c 'select count(*) from drivers' -c 'select * from schema_migrations'
kubectl -n rm-infra exec -it postgres-0 -- psql -U rm -d rm -c '\l'
```

## Armadilhas

- **Nome do Service**: sem `fullnameOverride: postgres` o chart cria `postgres-postgresql`, quebrando o default `PG_DSN`.
- **Imagens Bitnami**: desde 2025 muitas tags sumiram de `docker.io/bitnami`. Teste o pull antes; se falhar, vá para o Plano B sem perder tempo.
- **`initdb.scripts` só roda uma vez** (volume vazio). Se o PVC já existia sem os bancos do Temporal, a I05 falha; documente `kubectl -n rm-infra delete pvc data-postgres-0`.
- **DSN do golang-migrate**: o driver `pgx/v5` registra o esquema `pgx5://`; passar `postgres://` resulta em "unknown driver".
- **Hooks e `--wait`**: Job hook com `hook-delete-policy: hook-succeeded` sumiria antes de o Tilt observá-lo; use `before-hook-creation`.
- **Seed e `SIM_DRIVERS`**: o seed vai até 2000/1000; não mude, o simulador depende disso (`database.md#seed`).
- **Extensões no `temporal_visibility`**: o schema de visibilidade do Temporal para Postgres pode criar `btree_gin`; como `rm` é dono do banco e a extensão é "trusted" no PG16, funciona. Não restrinja permissões do `rm`.

## Notas do implementador

