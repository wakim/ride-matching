# Read-only MCP access for AI agents (Grafana, Kubernetes, Postgres and Temporal)

This document sets up local, **read-only** Model Context Protocol (MCP) servers so AI agents can inspect the ride-matching stack through Grafana, the kind cluster (`kind-rm`), Postgres and Temporal without hand-crafted `curl`/`kubectl`/`psql` commands. Kafka/Redpanda does not have a verified host-side MCP server here; its read-only `rpk`/Console/DLQ fallback is documented below.

- Scope: local development cluster only (`rm`, `rm-infra`, `rm-obs`).
- The configured servers (Grafana, Kubernetes, Postgres, Temporal) run as stdio child processes started by OpenCode; none listens on a port. Kafka is **fallback only**.
- Project-level OpenCode config is in [`opencode.json`](../opencode.json) at the repository root. It contains only these four servers and no secrets.
- Related: [observability roadmap](observability-roadmap.md), [kind README](../deploy/kind/README.md).

## Why MCP instead of raw curl and kubectl

| Raw `curl` / `kubectl` / `psql` / Temporal CLI | MCP tool calls |
|---|---|
| Agent must remember Grafana API paths, datasource UIDs, PromQL/LogQL/TraceQL syntax, and PowerShell/bash quoting. | The server exposes typed tools with schemas the agent can list at runtime (`list_datasources`, `query_prometheus`, `pods_list_in_namespace`, `pods_log`, ...). |
| Each question is several shell round trips; one wrong flag or unquoted brace breaks the query. | One tool call per query, structured JSON results and errors, works the same on Windows and Linux. |
| Credentials and destructive verbs depend on what the agent chooses to type. | Read-only filters remove write/exec tools from the tool list, and the credentials behind the server are scoped read-only. |
| Fallback still works with the same credentials. | MCP does not replace RBAC or Grafana RBAC: it is a typed wrapper over the same Grafana HTTP API and Kubernetes API. |

MCP is the default path for read-only investigation. The [CLI fallback](#fallback-cli-queries-without-mcp) covers raw API calls, bulk output, or when a server is unavailable. Neither path gives an agent write access.

## Recommended servers (verified 2026-12-14)

| Purpose | Server / repository | Verified package and version | Command used here (stdio) | Required config / env | Read-only controls |
|---|---|---|---|---|---|
| Grafana: dashboards, Prometheus, Loki, Tempo | [grafana/mcp-grafana](https://github.com/grafana/mcp-grafana) (Grafana Labs, official, Apache-2.0) | PyPI `mcp-grafana` **2.7.0** (`uvx mcp-grafana --version`) | `uvx mcp-grafana --disable-write --disable-api --usage-stats=disabled` | `GRAFANA_URL`, `GRAFANA_SERVICE_ACCOUNT_TOKEN` (or `GRAFANA_SERVICE_ACCOUNT_TOKEN_FILE`) | Grafana **Viewer** service account + `--disable-write`; optionally `--disable-api`; `--disable-query` for metadata-only. |
| Kubernetes: pods, logs, events, top, resources | [containers/kubernetes-mcp-server](https://github.com/containers/kubernetes-mcp-server) (Apache-2.0, active; used as the example server by [kubernetes-sigs/mcp-lifecycle-operator](https://github.com/kubernetes-sigs/mcp-lifecycle-operator)) | PyPI/npm `kubernetes-mcp-server` **0.2.0** (`uvx --from kubernetes-mcp-server kubernetes-mcp-server --version`) | `uvx --from kubernetes-mcp-server kubernetes-mcp-server --config <toml>` (upstream also documents `npx -y kubernetes-mcp-server@latest`) | TOML file with `kubeconfig` path and `read_only = true` | Dedicated ServiceAccount + read-only ClusterRole, TOML `read_only = true`, `toolsets = ["core"]`, `denied_resources` for Secret/ConfigMap. |
| Postgres `rm`: rides, offers, drivers, outbox, payments | [bytebase/dbhub](https://github.com/bytebase/dbhub) (MIT, active; npm package featured in the Claude Code docs as the maintained replacement for the archived reference Postgres server) | npm `@bytebase/dbhub` **2.2.0** (`npx -y @bytebase/dbhub@2.2.0 --version`) | `npx -y @bytebase/dbhub@2.2.0 --transport stdio --config <dbhub.toml>` | TOML outside the repo using `dsn = "${MCP_POSTGRES_DSN}"`; `MCP_POSTGRES_DSN` in the process env; Node.js >= 22.5 | Dedicated SELECT-only role `mcp_ro` with `default_transaction_read_only = on`, plus DBHub `execute_sql` `readonly = true`, `max_rows = 200`, `query_timeout = 15`; only `execute_sql` and `search_objects` are exposed. |
| Temporal `default`: `RideWorkflow` runs, history, search attributes, task queue | [temporalio/temporal-mcp](https://github.com/temporalio/temporal-mcp) (Temporal official, MIT, pre-release **v0.0.8**, released 2026-11-30) | Source build `go install github.com/temporalio/temporal-mcp@v0.0.8` (verified with Go 1.27.5; release binaries are macOS/Linux only) | `temporal-mcp --stdio --watch-config --config <yaml>` | YAML outside the repo with target `address: 127.0.0.1:7233`, `namespace: default`, `allow_writes: false`; port-forward to `temporal-frontend`; Temporal Server >= 1.28 (repo runs 1.32.3) | `allow_writes: false` (no `start_workflow`; 9 listed tools are all `readOnlyHint: true`) + loopback-only port-forward; plaintext local server has no auth/RBAC. |
| Kafka / Redpanda: topics, lag, DLQ messages | **None configured — fallback only.** No verified first-party read-only MCP server for self-managed Redpanda; the broker is not reachable from the host. | n/a | Use `kubectl -n rm-infra exec redpanda-0 -c redpanda -- rpk ...`, Redpanda Console, and `make dlq-list` (see [Kafka / Redpanda](#kafka--redpanda-no-mcp-server-cliconsole-fallback)). | `kubectl` context `kind-rm` (not the read-only kube MCP: `pods/exec` is intentionally denied there) | Read-only `rpk` subcommands only (`cluster info`, `topic list/describe/consume`, `group list/describe`); no `produce`, `topic delete`, `group seek`, or `make dlq-replay` (except `DRY_RUN=1` inspection). |

Notes:

- `mcp-grafana` needs `uv`/`uvx`. Grafana 9.0+ is required. `--disable-write` removes dashboard/folder/alert/annotation/snapshot/notebook write tools and the raw-SQL query tools; `--disable-api` removes the generic `grafana_api_request` escape hatch; `--usage-stats=disabled` opts out of Grafana Labs' anonymous usage reporting.
- `kubernetes-mcp-server` has no runtime `--read-only` flag anymore: only `--config` and `--config-dir` remain (plus `--version`/`--help`). Read-only mode, toolsets, denied resources and the kubeconfig path are configured in TOML. With `read_only = true` and `toolsets = ["core"]`, v0.2.0 lists only read-only core tools (about 14, depending on target compatibility filtering), including `pods_list_in_namespace`, `pods_get`, `pods_log`, `pods_top`, `events_list`, `nodes_top`, `api_resources_list`, `resources_list`; there is no create/delete/exec tool.
- There is no MCP server published by the Kubernetes project itself. Cloud-specific options (Amazon EKS, Google GKE, Azure AKS) target their managed clusters, not a local kind cluster, so `containers/kubernetes-mcp-server` is the fit here.
- `uvx` is already installed on this machine. If OpenCode cannot find it on its PATH, use its absolute path in `command`.
- Postgres: the old reference server `@modelcontextprotocol/server-postgres` is archived and unmaintained and was not used. DBHub connects eagerly at startup: if `localhost:15432` is down, the server exits with `ECONNREFUSED` and OpenCode shows it disconnected; start the cluster first (or reconnect). Its read-only mode is a guardrail, not a permission boundary, so the real boundary is the dedicated `mcp_ro` Postgres role. `max_rows`/`readonly` are only valid on the `execute_sql` tool entry, not on `search_objects`.
- Temporal: `temporal-mcp` is pre-release and requires Temporal Server >= 1.28 (this repo's chart 1.9.0 runs server 1.32.3). v0.0.8 publishes macOS/Linux archives and the install script only supports Darwin/Linux; on Windows use `go install`. A local source build prints `temporal-mcp dev` for `--version`; it was built from tag `v0.0.8`. The server has no custom-query tool: workflow query `state` is still read through the Temporal UI or Temporal CLI (see fallback).
- Kafka/Redpanda: Redpanda's official MCP offering (Agentic Data Plane managed Kafka type) exposes only `produce` and targets Redpanda Cloud, so it is neither read-only nor applicable to this self-managed kind cluster. A third-party `redpanda-console-mcp` exists but is unofficial/young and was not verified against Console v3 here; it is intentionally not registered in `opencode.json`.

## OpenCode configuration

OpenCode V2 stores MCP servers under `mcp.servers` (server names are **not** placed directly under `mcp`; that V1 shape is deprecated). Local servers use `type: "local"` with `command` as an executable-plus-arguments array, and `environment` for env vars. See the official docs: [MCP servers](https://opencode.ai/docs/mcp-servers) and [Config](https://opencode.ai/docs/config).

Project-level config is supported in the repository root as `opencode.json` (or `.opencode/opencode.json`), merges over the global config, and reloads live. This repository now contains [`opencode.json`](../opencode.json):

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "servers": {
      "grafana": {
        "type": "local",
        "command": [
          "uvx",
          "mcp-grafana",
          "--disable-write",
          "--disable-api",
          "--usage-stats=disabled"
        ],
        "environment": {
          "GRAFANA_URL": "http://grafana.rm.local:8000",
          "GRAFANA_SERVICE_ACCOUNT_TOKEN": "{env:GRAFANA_SERVICE_ACCOUNT_TOKEN}"
        },
        "protocol": "legacy"
      },
      "kubernetes": {
        "type": "local",
        "command": [
          "uvx",
          "--from",
          "kubernetes-mcp-server",
          "kubernetes-mcp-server",
          "--config",
          "{env:USERPROFILE}/.config/opencode/mcp/kubernetes-mcp-server.toml"
        ],
        "protocol": "legacy"
      },
      "postgres": {
        "type": "local",
        "command": [
          "npx",
          "-y",
          "@bytebase/dbhub@2.2.0",
          "--transport",
          "stdio",
          "--config",
          "{env:USERPROFILE}/.config/opencode/mcp/dbhub.toml"
        ],
        "environment": {
          "MCP_POSTGRES_DSN": "{env:MCP_POSTGRES_DSN}"
        },
        "protocol": "legacy"
      },
      "temporal": {
        "type": "local",
        "command": [
          "temporal-mcp",
          "--stdio",
          "--watch-config",
          "--config",
          "{env:USERPROFILE}/.config/opencode/mcp/temporal-mcp.yaml"
        ],
        "protocol": "legacy"
      }
    }
  }
}
```

Key points:

- `mcp.servers.grafana` uses env substitution for the token: `{env:GRAFANA_SERVICE_ACCOUNT_TOKEN}`. No token is stored in the file.
- `GRAFANA_URL` is the ingress URL. If you use the fallback port-forward instead (`kubectl -n rm-obs port-forward svc/kps-grafana 3001:80`), change it to `http://127.0.0.1:3001` (and keep the tunnel running in another terminal).
- `mcp.servers.kubernetes`, `mcp.servers.postgres` and `mcp.servers.temporal` point at config files outside the repository, under the user profile. On Linux/macOS replace `{env:USERPROFILE}` with `{env:HOME}` (or an absolute path).
- `mcp.servers.postgres` uses `{env:MCP_POSTGRES_DSN}`; the DSN, including the `mcp_ro` password, lives only in your environment. On Windows, if OpenCode cannot spawn `npx`, use `npx.cmd` (or the absolute path to `npx.cmd`) in `command`.
- `mcp.servers.temporal` assumes `temporal-mcp` is on OpenCode's PATH (see the Temporal section for installing it). Replace `temporal-mcp` with an absolute path if PATH is not inherited after `setx`/install. The Temporal port-forward on `127.0.0.1:7233` must be running while the server is in use.
- `protocol: "legacy"` is explicit because all four servers use the classic `initialize` handshake (verified with `protocolVersion 2025-06-18`; Temporal negotiates `2025-11-25` and DBHub `2025-06-18`); it avoids OpenCode's extra probe for the 2026-07-28 revision.
- The project config defines only these four servers. Your global `mcp.servers.b3o` entry is unaffected.

### Paste into the global config (optional)

Do **not** overwrite the global file: it already has `mcp.servers.b3o`. To make the four servers available in every project, merge the `grafana`, `kubernetes`, `postgres` and `temporal` entries from [`opencode.json`](../opencode.json) into `mcp.servers` in `C:\Users\wakim\.config\opencode\opencode.json` (keep `b3o` and the rest of the file). This setup intentionally **did not** edit the global config; the project file is enough inside this repository.

## Read-only scoping: Grafana

Use a dedicated **Viewer** service account token; never `admin/admin` and never an Editor/Admin service account.

1. Make sure Grafana is reachable. With the `*.rm.local` hosts entries (`make hosts`): `http://grafana.rm.local:8000/api/health`. Otherwise start the port-forward from the [kind README](../deploy/kind/README.md) (`kubectl -n rm-obs port-forward svc/kps-grafana 3001:80`) and use `http://127.0.0.1:3001`.
2. Create a Viewer service account (one-time admin call; export the local dev admin credentials as `GRAFANA_USER`/`GRAFANA_PASSWORD` from `deploy/observability/kps-values.yaml`; in Windows PowerShell 5.1 use `curl.exe` explicitly). UI alternative: **Administration -> Users and access -> Service accounts -> Add service account**, role **Viewer**, then **Add token**.

   ```bash
   GRAFANA=http://grafana.rm.local:8000
   GRAFANA_USER=...       # local dev admin user from kps-values.yaml; do not commit
   GRAFANA_PASSWORD=...   # local dev admin password from kps-values.yaml; do not commit
   curl -sS -u "$GRAFANA_USER:$GRAFANA_PASSWORD" -H 'Content-Type: application/json' \
     -d '{"name":"mcp-readonly","role":"Viewer","isDisabled":false}' \
     "$GRAFANA/api/serviceaccounts"
   ```

   Note the returned `id` (call it `<SA_ID>`).
3. Create a token for that service account. `secondsToLive` is in seconds (2592000 = 30 days; omit it for a non-expiring local token).

   ```bash
   curl -sS -u "$GRAFANA_USER:$GRAFANA_PASSWORD" -H 'Content-Type: application/json' \
     -d '{"name":"mcp-opencode","secondsToLive":2592000}' \
     "$GRAFANA/api/serviceaccounts/<SA_ID>/tokens"
   ```

   The response contains `"key": "glsa_..."`. That value is the bearer token; it is not shown again.
4. Export it for OpenCode (in PowerShell: `setx GRAFANA_SERVICE_ACCOUNT_TOKEN "glsa_..."` or `$env:GRAFANA_SERVICE_ACCOUNT_TOKEN = "glsa_..."`; on bash: `export GRAFANA_SERVICE_ACCOUNT_TOKEN='glsa_...'`). `setx` only affects new processes: if OpenCode was already running, restart its background service (`opencode service restart`) or start OpenCode from a shell that has the variable. Never put the token in `opencode.json`, docs, or shell history in the repository.
5. Verify the token can read and cannot write:

   ```bash
   curl -sS -H "Authorization: Bearer $GRAFANA_SERVICE_ACCOUNT_TOKEN" "$GRAFANA/api/datasources"
   # Expect datasource UIDs prometheus, tempo, loki.

   curl -sS -o /dev/null -w '%{http_code}\n' -X POST \
     -H "Authorization: Bearer $GRAFANA_SERVICE_ACCOUNT_TOKEN" -H 'Content-Type: application/json' \
     -d '{"dashboard":{"title":"mcp-write-test"},"overwrite":false}' \
     "$GRAFANA/api/dashboards/db"
   # Expect 403: Viewer cannot create dashboards.
   ```

Defense in depth: the Viewer role blocks writes at Grafana's API; `--disable-write` removes the MCP write tools before the agent ever sees them; `--disable-api` removes the generic API tool that could otherwise reach arbitrary Grafana routes. If you only need discovery (no query execution), add `--disable-query` and give the token `datasources:read` only. Note that this study setup also enables Grafana anonymous Viewer access in `kps-values.yaml`; still use the named service account so the agent has a revocable, attributable identity.

## Read-only scoping: Kubernetes

The same two-layer rule applies: Kubernetes RBAC is the real boundary, and the server config hides write tools as a guardrail. Never point the agent at your cluster-admin kubeconfig.

The commands below provision the identity manually in the running kind cluster (they are not applied by `make up`). Run them with your admin kubeconfig/context `kind-rm` (from Git Bash on Windows, or adapt the quoting to PowerShell).

1. Create a dedicated ServiceAccount, a read-only ClusterRole and its binding. It grants `get/list/watch` on pods, `pods/log`, events, services, endpoints, namespaces, PVCs, nodes, workloads (Deployments/StatefulSets/DaemonSets/ReplicaSets/Jobs/CronJobs), HPAs, Ingresses/NetworkPolicies, Service/PodMonitors and PrometheusRules, plus read on `metrics.k8s.io` pods/nodes. It grants **no** Secrets, ConfigMaps, `pods/exec`, `pods/attach`, or any write verb.

   ```bash
   kubectl apply -f - <<'EOF'
   apiVersion: v1
   kind: ServiceAccount
   metadata:
     name: mcp-viewer
     namespace: rm-obs
   ---
   apiVersion: rbac.authorization.k8s.io/v1
   kind: ClusterRole
   metadata:
     name: mcp-viewer-readonly
   rules:
     - apiGroups: [""]
       resources: ["pods", "pods/log", "services", "endpoints", "events", "namespaces", "persistentvolumeclaims", "nodes"]
       verbs: ["get", "list", "watch"]
     - apiGroups: ["events.k8s.io"]
       resources: ["events"]
       verbs: ["get", "list", "watch"]
     - apiGroups: ["apps"]
       resources: ["deployments", "statefulsets", "daemonsets", "replicasets"]
       verbs: ["get", "list", "watch"]
     - apiGroups: ["batch"]
       resources: ["jobs", "cronjobs"]
       verbs: ["get", "list", "watch"]
     - apiGroups: ["autoscaling"]
       resources: ["horizontalpodautoscalers"]
       verbs: ["get", "list", "watch"]
     - apiGroups: ["networking.k8s.io"]
       resources: ["ingresses", "networkpolicies"]
       verbs: ["get", "list", "watch"]
     - apiGroups: ["metrics.k8s.io"]
       resources: ["pods", "nodes"]
       verbs: ["get", "list"]
     - apiGroups: ["monitoring.coreos.com"]
       resources: ["podmonitors", "servicemonitors", "prometheusrules"]
       verbs: ["get", "list", "watch"]
     - apiGroups: ["keda.sh"]
       resources: ["scaledobjects"]
       verbs: ["get", "list", "watch"]
   ---
   apiVersion: rbac.authorization.k8s.io/v1
   kind: ClusterRoleBinding
   metadata:
     name: mcp-viewer-readonly
   subjects:
     - kind: ServiceAccount
       name: mcp-viewer
       namespace: rm-obs
   roleRef:
     apiGroup: rbac.authorization.k8s.io
     kind: ClusterRole
     name: mcp-viewer-readonly
   EOF
   ```

2. Mint a time-bound token and build a **dedicated** kubeconfig at `~/.kube/mcp-viewer.kubeconfig` (outside the repository). It contains only the ServiceAccount bearer token, not your admin client certificate.

   ```bash
   kubectl config use-context kind-rm
   KCFG="$HOME/.kube/mcp-viewer.kubeconfig"
   API_SERVER="$(kubectl config view --minify --raw -o jsonpath='{.clusters[0].cluster.server}')"
   CA_FILE="$(mktemp)"
   kubectl config view --minify --raw -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 -d > "$CA_FILE"
   TOKEN="$(kubectl -n rm-obs create token mcp-viewer --duration=24h)"
   kubectl config --kubeconfig="$KCFG" set-cluster kind-rm \
     --server="$API_SERVER" --certificate-authority="$CA_FILE" --embed-certs=true
   kubectl config --kubeconfig="$KCFG" set-credentials mcp-viewer --token="$TOKEN"
   kubectl config --kubeconfig="$KCFG" set-context mcp-viewer --cluster=kind-rm --user=mcp-viewer
   kubectl config --kubeconfig="$KCFG" use-context mcp-viewer
   rm -f "$CA_FILE"
   chmod 600 "$KCFG"
   ```

   The token expires after 24h. Renew it by updating only the user entry (the server detects kubeconfig changes; reconnect if needed):

   ```bash
   kubectl config --kubeconfig="$HOME/.kube/mcp-viewer.kubeconfig" set-credentials mcp-viewer \
     --token="$(kubectl -n rm-obs create token mcp-viewer --duration=24h)"
   ```

3. Verify RBAC with the read-only kubeconfig:

   ```bash
   RO="$HOME/.kube/mcp-viewer.kubeconfig"
   kubectl --kubeconfig "$RO" auth can-i list pods -n rm          # yes
   kubectl --kubeconfig "$RO" auth can-i get pods/log -n rm      # yes
   kubectl --kubeconfig "$RO" auth can-i delete pods -n rm       # no
   kubectl --kubeconfig "$RO" auth can-i create pods/exec -n rm  # no
   kubectl --kubeconfig "$RO" auth can-i get secrets -n rm       # no
   kubectl --kubeconfig="$RO" -n rm get pods -o wide
   ```

4. Create the server TOML config outside the repository, at `%USERPROFILE%\.config\opencode\mcp\kubernetes-mcp-server.toml` (Linux/macOS: `~/.config/opencode/mcp/kubernetes-mcp-server.toml`). Use an absolute `kubeconfig` path with forward slashes on Windows, and a path that matches the `--config` argument in `opencode.json`:

   ```powershell
   New-Item -ItemType Directory -Force "$env:USERPROFILE\.config\opencode\mcp" | Out-Null
   ```

   ```toml
   # Read-only guardrails for kubernetes-mcp-server (v0.2.0).
   # Kubernetes RBAC is still the real access-control boundary.
   read_only = true
   toolsets = ["core"]
   kubeconfig = 'C:/Users/YOU/.kube/mcp-viewer.kubeconfig'

   [[denied_resources]]
   group = ""
   version = "v1"
   kind = "Secret"

   [[denied_resources]]
   group = ""
   version = "v1"
   kind = "ConfigMap"
   ```

   Replace `C:/Users/YOU` with your home directory. `toolsets = ["core"]` excludes the `config` toolset (which can expose kubeconfig contents), Helm/Tekton/KubeVirt tools, etc. `denied_resources` rejects Secret/ConfigMap calls even if credentials or a future tool were misconfigured; keep both entries.

## Postgres (read-only)

### What an agent can answer

- Ride status and ownership: the `rides` row (`status`, `driver_id`, `fence`, `version`, `updated_at`), active-ride invariants and stuck rides.
- Driver state and fencing: `drivers.status`, `drivers.fence`, `drivers.offer_ride`, reservations and fence/ownership history.
- Offers and payments: `offers` per ride/driver (`PENDING`/`ACCEPTED`/`REJECTED`/`EXPIRED`), `payments` rows.
- Outbox: pending `outbox` rows (`published_at IS NULL`), oldest pending age, event type/version/traceparent per ride.
- Schema discovery: table/column definitions through `search_objects` or `information_schema`/`pg_catalog` SELECTs.
- It does **not** replace traces/logs/metrics; use it to confirm the source of truth after finding a `ride_id`/`driver_id`.

All SQL recipes in [docs/debugging.md](debugging.md) (§3 and §4) are valid through the `postgres` server; send them to `execute_sql` with `{"sql": "SELECT ..."}`. Keep queries bounded (`LIMIT`) and use the read-only role.

### Verified server and config

Verified 2026-12-14: **DBHub** `@bytebase/dbhub@2.2.0` (MIT, Node.js >= 22.5), invoked over stdio:

```text
npx -y @bytebase/dbhub@2.2.0 --transport stdio --config <dbhub.toml>
```

`tools/list` returns exactly two read-only tools (`annotations.readOnlyHint: true` / `destructiveHint: false`):

| Tool | Inputs | Use |
|---|---|---|
| `execute_sql` | `sql` (string; may contain multiple `;`-separated statements) | Run `SELECT` / `WITH` / `EXPLAIN`; DBHub enforces read-only and caps rows. |
| `search_objects` | `object_type` (`schema`, `table`, `view`, `column`, `procedure`, `function`, `index`), optional `pattern`, `schema`, `table`, `detail_level` (`names`/`summary`/`full`), `limit` | Explore schema/tables/columns. |

Create `%USERPROFILE%\.config\opencode\mcp\dbhub.toml` (Linux/macOS: `~/.config/opencode/mcp/dbhub.toml`; the directory already exists if you set up Kubernetes MCP):

```toml
# Read-only DBHub config for the local Postgres rm database (v2.2.0).
# Guardrail only: the real boundary is the SELECT-only Postgres role mcp_ro.
[[sources]]
id = "rm"
description = "Ride-matching local Postgres database rm (read-only)."
dsn = "${MCP_POSTGRES_DSN}"
connection_timeout = 10
query_timeout = 15

[[tools]]
name = "execute_sql"
source = "rm"
readonly = true
max_rows = 200

[[tools]]
name = "search_objects"
source = "rm"
```

`${MCP_POSTGRES_DSN}` is DBHub's TOML env interpolation (the variable must be set or startup fails naming the missing variable). Do not add `readonly` or `max_rows` to the `search_objects` entry: v2.2.0 rejects the config (`search_objects cannot have readonly or max_rows fields`). `query_timeout = 15` caps slow queries, and `max_rows = 200` truncates oversized `SELECT` results (the result carries `"truncated": true`).

### Prerequisites and read-only scoping

Two layers, same rule as Kubernetes: the Postgres role is the access boundary; DBHub's read-only mode rejects writes as a guardrail.

1. Start the stack (`make up`). Postgres is published by the kind node on `localhost:15432` (NodePort 30432); no port-forward is needed. On this host `psql` may not be installed, so run the one-time provisioning inside the CNPG pod:

   ```bash
   kubectl -n rm-infra exec -i postgres-1 -c postgres -- psql -U postgres -d rm <<'SQL'
   CREATE ROLE mcp_ro LOGIN PASSWORD '<DB_PASSWORD>';
   GRANT CONNECT ON DATABASE rm TO mcp_ro;
   GRANT USAGE ON SCHEMA public TO mcp_ro;
   GRANT SELECT ON ALL TABLES IN SCHEMA public TO mcp_ro;
   ALTER DEFAULT PRIVILEGES FOR ROLE rm IN SCHEMA public GRANT SELECT ON TABLES TO mcp_ro;
   ALTER ROLE mcp_ro SET default_transaction_read_only = on;
   SQL
   ```

   Replace `<DB_PASSWORD>` with a local password and URL-encode it in the DSN if it has reserved characters. (`postgres-1` is the CNPG instance pod; the superuser password is the local dev secret `postgres-superuser` in `deploy/infra/postgres/postgres.yaml`; if the local psql invocation prompts for a password, set `PGPASSWORD` from that secret.) Do **not** use `rm:rm` for the agent: `rm` owns the schema and can write. If new tables are added later, re-run the `GRANT SELECT` (the default privileges cover tables created by `rm`). This role only gets `SELECT` and read-only transactions.

2. Verify the role cannot write:

   ```bash
   kubectl -n rm-infra exec -i postgres-1 -c postgres -- psql -U mcp_ro -d rm \
     -c "CREATE TABLE mcp_write_test (id int);"
   # Expect ERROR: cannot execute CREATE TABLE in a read-only transaction
   kubectl -n rm-infra exec -i postgres-1 -c postgres -- psql -U mcp_ro -d rm \
     -c "SELECT count(*) FROM rides;"
   # Expect a number.
   ```

3. Export the DSN for OpenCode. Use the read-only role, not `rm`:

   ```powershell
   $env:MCP_POSTGRES_DSN = "postgres://mcp_ro:<DB_PASSWORD>@localhost:15432/rm?sslmode=disable"
   setx MCP_POSTGRES_DSN "postgres://mcp_ro:<DB_PASSWORD>@localhost:15432/rm?sslmode=disable"
   ```

   On bash: `export MCP_POSTGRES_DSN='postgres://mcp_ro:...@localhost:15432/rm?sslmode=disable'`. `setx` affects new processes only; restart the OpenCode background service (`opencode service restart`) or start OpenCode from a shell that has the variable. DBHub connects eagerly: if `localhost:15432` is unreachable when a fresh server process starts, it exits with `ECONNREFUSED`; start the cluster first.

4. Ensure Node.js >= 22.5 and `npx` work (verified Node 26.14.0). The first `npx` run downloads `@bytebase/dbhub@2.2.0`; warm it with the smoke command below if OpenCode's startup timeout is hit. On Windows, if OpenCode cannot spawn `npx`, change the command to `npx.cmd`.

Read-only layers:

- Postgres: `mcp_ro` has only `SELECT` on `public` tables and `default_transaction_read_only = on`; sessions cannot write even if a client asks.
- DBHub: `execute_sql` has `readonly = true`; PostgreSQL statements are parsed by `libpg-query`, only read statements pass, and they run in a `BEGIN READ ONLY` transaction. `search_objects` is inherently read-only; there is no write tool in the tool list.
- Row/query limits: `max_rows = 200`, `query_timeout = 15`, `connection_timeout = 10`.
- Read-only mode is still a guardrail: it cannot stop privileged Postgres functions if granted; keep `mcp_ro` unprivileged (no superuser, no `CREATE`, no `pg_read_server_files`/`COPY PROGRAM`).

### Smoke test

Raw stdio handshake (after exporting `MCP_POSTGRES_DSN`; Node/npx cached):

```powershell
node "$env:TEMP\smoke-mcp.mjs" npx -y @bytebase/dbhub@2.2.0 --transport stdio --config "$env:USERPROFILE/.config/opencode/mcp/dbhub.toml"
```

Expected: `tools (2): execute_sql, search_objects` (startup banner/logs go to stderr; stdout is JSON-RPC). Through OpenCode in this repository, ask the `postgres` MCP server to:

- run `SELECT event_id, ride_id, type, created_at FROM outbox WHERE published_at IS NULL ORDER BY created_at LIMIT 10;`
- run `SELECT id, status, driver_id, fence, version FROM rides WHERE id = '<ride_id>';`
- run `SELECT id, status, fence, offer_ride FROM drivers WHERE id = <driver_id>;`
- call `search_objects` with `object_type: "table"`, `schema: "public"`, `pattern: "%"` to list tables.

Denied mutation checks:

- `execute_sql` with `INSERT INTO rides ...` or `DROP TABLE rides` must return `code: "READONLY_VIOLATION"` / `Read-only mode is enabled. Only the following SQL operations are allowed: select, with, values, table, explain, show` (verified with v2.2.0).
- As a second layer, the role itself rejects writes with `cannot execute ... in a read-only transaction`; the tool list has no write tool. Even if someone set `readonly = false` in the TOML, `mcp_ro` still blocks writes.

### Fallback

If DBHub is unavailable, use psql with the same read-only role and DSN (never the `rm` owner for agent queries):

```bash
psql "$MCP_POSTGRES_DSN" -c "SELECT now() - min(created_at) AS age FROM outbox WHERE published_at IS NULL;"
psql "$MCP_POSTGRES_DSN" -c "SELECT id,status,driver_id,fence FROM rides WHERE id='<ride_id>';"
```

When `psql` is not installed on the host (this machine), run it inside the CNPG pod with the same role:

```bash
kubectl -n rm-infra exec -i postgres-1 -c postgres -- psql -U mcp_ro -d rm \
  -c "SELECT id,status,driver_id,fence FROM rides WHERE id='<ride_id>';"
```

See [debugging.md §3](debugging.md) for all SQL recipes.

## Kafka / Redpanda (no MCP server; CLI/Console fallback)

No Kafka/Redpanda MCP server is added to `opencode.json`:

- The broker advertises its internal address (`redpanda.rm-infra.svc:9092`) and has no host port mapping. A host-side Kafka MCP server configured for `localhost:9092` will **not** connect (see [kind README](../deploy/kind/README.md)).
- Redpanda's official MCP offering (Agentic Data Plane, managed Kafka type) targets Redpanda Cloud and exposes only `produce` (no read tools), so it is neither read-only nor applicable here.
- The third-party `redpanda-console-mcp` (npm, unofficial) proxies Redpanda Console's HTTP API, but it is not first-party/verified against this Console v3 deployment and is not configured. Do not add an unverified server just to fill the gap.

Use the read-only fallbacks below instead. Kafka is not the source of truth for ride state; Postgres (`outbox`/`rides`) and metrics/logs remain the primary debugging entry points.

### What an agent can answer

With `rpk` inside `redpanda-0`:

- Topic health and partitions: `locations` (12 partitions), `ride-events` (12), `ride-events.dlq` (1); per-partition leaders, high watermarks and log start offsets.
- Consumer groups and lag: `group list`; `group describe processor` shows per-partition current/end offsets and lag; `gateway-<POD_NAME>` groups are one per gateway pod (simulator consumes `ride-events` with no group).
- Bounded message inspection: first/latest few records of `ride-events` or `locations` (JSON envelope with key and headers including `traceparent`, `event_id`, `type`).
- DLQ contents: `make dlq-list LIMIT=20` prints `offset`, key, `error`/`type` headers and summary `listed n`; `make dlq-replay LIMIT=5 DRY_RUN=1` is read-only (prints what would be replayed). `make dlq-replay` without `DRY_RUN=1` **produces to `ride-events`**; only run it with human approval.
- Redpanda Console UI (`http://redpanda.rm.local:8000` or `http://localhost:8080` via `make forwards`) for browsing topics/messages and consumer groups; it is the easiest way to inspect the latest messages. Console is a human UI; prefer the read-only CLI commands for agent evidence.

### Verified read-only commands (Redpanda v24.2.7, rpk 24.2)

No host `rpk` binary is required; run it in the existing `redpanda-0` container (namespace `rm-infra`):

```bash
K="kubectl -n rm-infra exec redpanda-0 -c redpanda --"
$K rpk cluster info
$K rpk topic list
$K rpk topic describe locations -p
$K rpk topic describe ride-events -p
$K rpk group list
$K rpk group describe processor
$K rpk group describe -r '^gateway-.*'
# Bounded reads only: --num makes rpk exit; -o -5 reads from 5 before the end
$K rpk topic consume ride-events --offset -5 --num 5
$K rpk topic consume ride-events.dlq --offset start --num 5
```

DLQ tool (runs an in-cluster pod; builds/loads `ridematching/dlq:dev` on first use):

```bash
make dlq-list LIMIT=20
make dlq-replay LIMIT=5 DRY_RUN=1   # inspection only; do not run the replay without approval
```

The read-only verbs above are `cluster info`, `topic list`, `topic describe`, `topic consume` (without `--group`), `group list`, `group describe`. Do **not** run mutating verbs (`rpk topic produce`, `topic delete`, `topic alter-config`, `topic add-partitions`, `rpk group seek`, `group delete`, etc.) or `make dlq-replay` without `DRY_RUN=1` as an agent. The Kubernetes MCP server intentionally denies `pods/exec`, so these commands run through your admin/`kind-rm` `kubectl` shell, not through the read-only `kubernetes` MCP server.

### Prerequisites

- Running cluster (`make up`) and `kubectl` context `kind-rm` (admin kubeconfig; `redpanda-0` is the StatefulSet pod in `rm-infra`).
- No port-forward is needed for `kubectl exec`/`rpk`. For Console: add `redpanda.rm.local` to hosts (`make hosts`) and open `http://redpanda.rm.local:8000`, or run `make forwards` and use `http://localhost:8080`.
- For `make dlq-list`: a container runtime for the image build/load (`IMAGE_TAG=dev` default) and permission to create a one-off pod in namespace `rm`. `make dlq-list` itself only consumes from `ride-events.dlq`.
- Do not configure a host Kafka client for `localhost:9092`; it will fail by design.

### Smoke test

```bash
$K rpk cluster info
$K rpk topic list
# Expect locations (12 partitions), ride-events (12), ride-events.dlq (1)
$K rpk group list
# Expect the processor group and one gateway-<pod> group per gateway pod
$K rpk group describe processor
# Expect per-partition CURRENT-OFFSET, LOG-END-OFFSET, LAG
$K rpk topic describe ride-events -p
make dlq-list LIMIT=5
# Expect listed n (n may be 0 when the DLQ is empty)
```

If `rpk` commands work and only Console fails, check the hosts entry / port-forward. There is no `kafka` entry in `opencode mcp list`; absence is expected.

### Fallback

The CLI commands and Console UI above are the fallback (and the only supported path today). Prometheus metrics remain the fastest aggregate signal: `redpanda_kafka_consumer_group_lag_sum{redpanda_group="processor"}`, `rm_processor_lag_records`, `rm_processor_bad_messages_total`, `rm_gateway_ride_events_total{result="dlq"}` (see [debugging.md §3.5](debugging.md)).

## Temporal (read-only)

### What an agent can answer

With `temporal-mcp` v0.0.8 and the `local` target (`namespace: default`):

- Find ride workflows by search attributes: `search_workflows` with Visibility queries such as `RideStatus = "ASSIGNED"`, `PassengerID = "7"`, `DriverID = "<id>"`, `RideID = "<uuid>"`, or `WorkflowType = "RideWorkflow" AND ExecutionStatus = "Running"`; `fields` selects attributes returned (e.g. `RideStatus`, `RideID`, `PassengerID`, `DriverID`, built-ins).
- Count workflows / status distribution: `count_workflows` with `group_by: "ExecutionStatus"` (approximate).
- Current execution state and close result/failure: `get_workflows` for up to 50 runs (e.g. `workflow_id: "ride-<ride_id>"`), including failure details for closed runs.
- Retrying/stuck activities and pending work: `get_workflow_history_summary` (counts activity types, timers, updates, markers, signals) and `get_workflow_history` (events with optional `event_types: ["failures"]` or `["ActivityTaskFailed","ActivityTaskTimedOut"]`, `event_range`, `order`, `limit`, `continuation`).
- Worker/task queue health: `get_task_queues` with `task_queues: ["ride"]` and `types: ["workflow","activity"]` shows pollers and backlog (use alongside `rm_worker_ready`).
- Connection/config discovery: `list_available_targets`, `list_search_attributes` (expects `RideID`, `PassengerID`, `DriverID`, `RideStatus`), `check_connection`.

Important limit: v0.0.8 does **not** expose Temporal's custom workflow query tool. The `state` query (`{Status, Sub, Round, CurrentOffer, DriverID, Mode}` from the contract) must still be read in the Temporal UI or with the Temporal CLI (fallback below). History is paged (max 100 events per call with `continuation`); use the summary first. `allow_writes: false` means there is no `start_workflow` tool.

### Verified server and config

Verified 2026-12-14: **Temporal MCP** `github.com/temporalio/temporal-mcp` **v0.0.8** (Temporal official, MIT, pre-release; release 2026-11-30; requires Temporal Server >= 1.28; this repo runs 1.32.3 via chart 1.9.0).

Install on Windows (the upstream `curl ... | sh` install script only supports macOS/Linux and v0.0.8 has no Windows release asset):

```powershell
# Go 1.27.4+ is required; this machine has Go 1.27.5.
go install github.com/temporalio/temporal-mcp@v0.0.8
# Binary is %USERPROFILE%\go\bin\temporal-mcp.exe (or %GOBIN%\temporal-mcp.exe).
# Add that directory to PATH, or use the absolute path in opencode.json.
```

On macOS/Linux: `curl -sSfL https://temporal.download/mcp.sh | sh` installs `~/.temporalio/bin/temporal-mcp` (add it to PATH). Docker image `temporalio/temporal-mcp:<version>` is also published upstream. A source build reports `--version` as `temporal-mcp dev`; the verified build is from tag `v0.0.8`.

Create `%USERPROFILE%\.config\opencode\mcp\temporal-mcp.yaml`:

```yaml
# Read-only Temporal MCP config for the local kind cluster (temporal-mcp v0.0.8).
# The target address is the local port-forward to svc/temporal-frontend.
targets:
  - name: local
    aliases: [kind]
    description: Local kind cluster Temporal, namespace default.
    address: 127.0.0.1:7233
    namespace: default
    payload_handling: passthrough
allow_writes: false
```

The server is launched as `temporal-mcp --stdio --watch-config --config <this file>` (the YAML path can be absolute; `--watch-config` reloads edits without restarting the agent; unknown YAML keys stop startup). `payload_handling: passthrough` lets the agent see JSON workflow/activity payloads in this local unencrypted cluster; use `omit` (the default) to hide payload data while still seeing status, failure messages, stack traces and search attribute values. Verified: 9 tools, all `readOnlyHint: true`, `idempotentHint: true`, no `start_workflow`.

### Prerequisites and read-only scoping

1. Start the stack (`make up`). Verify the Temporal UI at `http://temporal.rm.local:8000` (`temporal-web`, namespace `default`) or via `kubectl -n rm-infra port-forward svc/temporal-web 8233:8080` (what `make forwards` uses for local port 8233).
2. The frontend gRPC service is in-cluster only (`temporal-frontend.rm-infra.svc:7233`); `make forwards` does **not** forward 7233. Keep a loopback port-forward running in a separate terminal while using Temporal MCP:

   ```bash
   kubectl -n rm-infra port-forward svc/temporal-frontend 7233:7233
   ```

   `temporal-mcp` connects to `127.0.0.1:7233` in plaintext (no TLS/API key, matching the local server config). If the port-forward is stopped, `check_connection` fails and tool calls error; restart it and retry.
3. Install `temporal-mcp` and create the YAML above; ensure `temporal-mcp` is on OpenCode's PATH or use an absolute path in `opencode.json`.

Read-only scoping:

- Server config: `allow_writes: false` is explicit (and the default); v0.0.8 removes the `start_workflow` tool unless writes are enabled and workflows are listed. All 9 exposed tools are read-only (`search`, `count`, `get`, `list`, `check_connection`); none starts, signals, updates, cancels or terminates a workflow.
- Network/identity: the local Temporal server has no auth/TLS (kind dev). The security boundary is the loopback-only `kubectl port-forward` (binds `127.0.0.1` by default) plus not exposing any MCP HTTP transport. Do not set `allow_writes: true`, do not add a `workflows:` list for the agent, and do not expose port 7233 beyond localhost. In a cluster with auth, give the MCP identity a read-only Temporal role/API key (Temporal Cloud API keys have a Read permission); the local root config carries no credentials.
- Do not use the Temporal UI's mutate buttons (cancel/terminate/signal) from an agent; read workflow history/query only.

### Smoke test

Raw stdio handshake (with the port-forward and binary installed):

```powershell
node "$env:TEMP\smoke-mcp.mjs" temporal-mcp --stdio --watch-config --config "$env:USERPROFILE/.config/opencode/mcp/temporal-mcp.yaml"
```

Expected: `tools (9): check_connection, count_workflows, get_task_queues, get_workflow_history, get_workflow_history_summary, get_workflows, list_available_targets, list_search_attributes, search_workflows` (all `readOnlyHint: true`; no `start_workflow`).

Through OpenCode in this repository, ask the `temporal` MCP server to:

- `list_available_targets` -> `local`; `check_connection` with `{"target":"local"}` -> connected to Temporal and namespace `default`.
- `list_search_attributes` `{"target":"local"}` -> includes `RideID`, `PassengerID`, `DriverID`, `RideStatus`.
- `search_workflows` `{"target":"local","query":"RideStatus = \"ASSIGNED\"","fields":["RideID","PassengerID","DriverID","RideStatus"],"page_size":5}` (empty is fine if no ride is in that status).
- `get_workflows` `{"target":"local","workflows":[{"workflow_id":"ride-<ride_id>"}]}` -> status/result/failure.
- `get_workflow_history_summary` `{"target":"local","workflow_id":"ride-<ride_id>"}` -> activity/timer/update counts; then `get_workflow_history` with `event_types:["failures"]` if needed.
- `get_task_queues` `{"target":"local","task_queues":["ride"],"types":["workflow","activity"]}` -> pollers/backlog.

Denied mutation: there is no `start_workflow` tool in `tools/list`; `allow_writes` stays `false`. The only write-like capability would require editing the YAML (not done) and restarting.

### Fallback

- **Temporal UI**: `http://temporal.rm.local:8000` (or `http://localhost:8233` with `make forwards`), namespace `default`, WorkflowID `ride-<ride_id>`, workflow type `RideWorkflow`, query `state` -> `{Status, Sub, Round, CurrentOffer, DriverID, Mode}`; search attributes can be queried in the UI (`RideStatus = "ASSIGNED" AND PassengerID = "7"`). This is the fallback for the `state` query that `temporal-mcp` does not expose.
- **Dev ride search** (only when `DEV_MODE=true` on rideapi and an `ops` token is available): `GET /v1/dev/rides/search?query=...` (see [debugging.md §3.1](debugging.md)).
- **Temporal CLI** (not installed on this machine; install from Temporal docs): point it at the same port-forward:

  ```bash
  temporal workflow query --address 127.0.0.1:7233 --namespace default --workflow-id ride-<ride_id> --type state
  temporal workflow list --address 127.0.0.1:7233 --namespace default --query 'RideStatus = "ASSIGNED"'
  temporal workflow show --address 127.0.0.1:7233 --namespace default --workflow-id ride-<ride_id>
  ```

- **Metrics/logs/traces** in Grafana/Tempo/Loki (existing MCP servers) for retries and failures.

## Smoke tests

### 1. OpenCode connection

In the repository, run `opencode mcp list` (or open `/mcps` in the TUI). Expect:

```text
grafana     connected
kubernetes  connected
postgres    connected
temporal    connected
```

If the CLI is not on PATH, use `/mcps` and check that the four servers show connected (there is no `kafka` entry: Kafka is CLI/Console fallback only). Expect `postgres` disconnected if Postgres is down (`ECONNREFUSED` on `localhost:15432`, because DBHub connects eagerly) and `temporal` connected only if `temporal-mcp` is installed/on PATH. First launch may download packages through `uvx`/`npx`; if OpenCode's 30s startup timeout hits, run the manual commands below once to warm the caches. `temporal` needs the port-forward in another terminal only for tool calls, not for `tools/list`.

### 2. Raw stdio handshake (without OpenCode)

Save this as `%TEMP%\smoke-mcp.mjs` (Node.js; already present on this machine). It sends `initialize`, `notifications/initialized` and `tools/list`, prints the tool names, and exits 0 when the server answers:

```js
import { spawn } from "node:child_process";
const [cmd, ...args] = process.argv.slice(2);
const p = spawn(cmd, args, { stdio: ["pipe", "pipe", "inherit"], shell: process.platform === "win32" });
let buf = "";
p.stdout.on("data", (d) => {
  buf += d.toString();
  for (let i; (i = buf.indexOf("\n")) >= 0; ) {
    const line = buf.slice(0, i).trim(); buf = buf.slice(i + 1);
    if (!line) continue;
    try {
      const msg = JSON.parse(line);
      if (msg.id === 2) {
        const names = (msg.result?.tools ?? []).map((t) => t.name);
        console.log("tools (" + names.length + "): " + names.join(", "));
        p.kill(); process.exit(0);
      }
    } catch {}
  }
});
p.on("error", (e) => { console.error(e.message); process.exit(1); });
p.stdin.write(JSON.stringify({ jsonrpc: "2.0", id: 1, method: "initialize", params: { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "smoke", version: "1" } } }) + "\n");
p.stdin.write(JSON.stringify({ jsonrpc: "2.0", method: "notifications/initialized" }) + "\n");
p.stdin.write(JSON.stringify({ jsonrpc: "2.0", id: 2, method: "tools/list", params: {} }) + "\n");
setTimeout(() => { console.error("timeout"); p.kill(); process.exit(1); }, 30000);
```

```powershell
$env:GRAFANA_URL = "http://grafana.rm.local:8000"
$env:GRAFANA_SERVICE_ACCOUNT_TOKEN = "glsa_..."   # or use the inherited env var
$env:MCP_POSTGRES_DSN = "postgres://mcp_ro:...@localhost:15432/rm?sslmode=disable"   # or use the inherited env var
node "$env:TEMP\smoke-mcp.mjs" uvx mcp-grafana --disable-write --disable-api --usage-stats=disabled
node "$env:TEMP\smoke-mcp.mjs" uvx --from kubernetes-mcp-server kubernetes-mcp-server --config "$env:USERPROFILE/.config/opencode/mcp/kubernetes-mcp-server.toml"
node "$env:TEMP\smoke-mcp.mjs" npx -y @bytebase/dbhub@2.2.0 --transport stdio --config "$env:USERPROFILE/.config/opencode/mcp/dbhub.toml"
node "$env:TEMP\smoke-mcp.mjs" temporal-mcp --stdio --watch-config --config "$env:USERPROFILE/.config/opencode/mcp/temporal-mcp.yaml"
```

Expected: Grafana (v2.7.0) prints `tools (63): ...` including `list_datasources`, `query_prometheus`, `query_loki_logs`, `search_tempo_traces`, and no `update_dashboard` or `grafana_api_request`. Kubernetes (v0.2.0) prints about 14 read-only core tools (`api_resources_list`, `events_list`, `namespaces_list`, `pods_get`, `pods_list`, `pods_list_in_namespace`, `pods_log`, `pods_top`, `resources_get`, `resources_list`, `nodes_top`, ...; an OpenShift-only tool such as `projects_list` may be hidden on kind; no delete/exec/create tools). Postgres (DBHub v2.2.0) prints `tools (2): execute_sql, search_objects`. Temporal (v0.0.8) prints `tools (9): check_connection, count_workflows, get_task_queues, get_workflow_history, get_workflow_history_summary, get_workflows, list_available_targets, list_search_attributes, search_workflows` (no `start_workflow`). The Grafana/DBHub servers log informational lines/banners to stderr; stdout is the JSON-RPC stream.

### 3. Grafana functional smoke test (through OpenCode)

In a session in this repository, ask the agent to use the `grafana` MCP tools for:

- list datasources: expect UIDs `prometheus`, `tempo`, `loki` and the `search_dashboards` results for the dashboards in `deploy/observability/dashboards/`;
- PromQL on `prometheus`: `up{namespace="rm"}`;
- LogQL on `loki`: `{namespace="rm"} | json | service="processor"` (and optionally filter by `trace_id`);
- Tempo on `tempo`: search traces with TraceQL `{ status = error }` (or inspect a returned trace by ID).

Denied mutation: there is no write tool available; if you try to call `tools.grafana.update_dashboard` or `tools.grafana.grafana_api_request`, the tool is absent. As a second check, the Viewer-token `POST /api/dashboards/db` curl in the scoping section returns 403. Delete any accidental test dashboard if you ran the request as admin.

### 4. Kubernetes functional smoke test (through OpenCode and kubectl)

With the cluster running (`make up`) and the read-only kubeconfig configured:

```bash
RO="$HOME/.kube/mcp-viewer.kubeconfig"
kubectl --kubeconfig "$RO" -n rm get pods -o wide
kubectl --kubeconfig "$RO" -n rm get events --sort-by=.lastTimestamp
kubectl --kubeconfig "$RO" -n rm top pods
# Pick a pod, check describe/logs/restart counts:
kubectl --kubeconfig "$RO" -n rm describe pod <POD>
kubectl --kubeconfig "$RO" -n rm logs <POD> --tail=100
kubectl --kubeconfig "$RO" -n rm logs <POD> --previous --tail=100   # after a crash/OOMKill
```

Then ask the agent to use the `kubernetes` MCP tools to: list pods in namespace `rm` with status and restart counts, show events for a restarted/OOMKilled pod, and fetch its recent logs (use `pods_list_in_namespace`, `pods_get`, `events_list`, `pods_log`). Confirm the answer matches the kubectl output. For denial checks, the same kubeconfig must return no for `delete pods`, `create pods/exec`, `get secrets`; the MCP `tools/list` output above must contain no write/exec tools.

### 5. Postgres functional smoke test (through OpenCode and psql)

With the cluster running, the `mcp_ro` role created, and `MCP_POSTGRES_DSN` exported, ask the `postgres` MCP server to:

- list tables via `search_objects` (`object_type: "table"`, `schema: "public"`): expect `drivers`, `passengers`, `rides`, `offers`, `payments`, `outbox`;
- run `SELECT count(*) FROM rides;` and the pending-outbox query from [debugging.md §3.7](debugging.md);
- run `SELECT id,status,driver_id,fence,version FROM rides WHERE id='<ride_id>';` and confirm it matches the psql fallback output.

Denied mutation: `execute_sql` with `INSERT INTO rides ...` or `DROP TABLE rides` must fail with `READONLY_VIOLATION`; the `mcp_ro` role itself rejects writes (read-only transaction) and has no write grants. The raw handshake must show only the two read-only tools.

### 6. Kafka / Redpanda smoke test (no MCP server)

Run the commands in [Kafka / Redpanda > Smoke test](#smoke-test-1): `rpk topic list` must show `locations` (12 partitions), `ride-events` (12), `ride-events.dlq` (1); `rpk group list` shows `processor` and `gateway-<pod>` groups; `rpk group describe processor` shows partitions with current/end offsets and lag; `make dlq-list LIMIT=5` prints `listed n`. There is no Kafka MCP entry in `opencode.json`; do not add a host-side server on `localhost:9092`.

### 7. Temporal functional smoke test (through OpenCode)

With the `temporal-frontend` port-forward running on `127.0.0.1:7233`:

- `list_available_targets` -> `local`; `check_connection` `{"target":"local"}` -> reachable namespace `default`;
- `list_search_attributes` `{"target":"local"}` -> includes `RideID`, `PassengerID`, `DriverID`, `RideStatus`;
- `search_workflows` with `query: "ExecutionStatus = \"Running\""`, `fields: ["RideID","RideStatus"]`, `page_size: 5` and `get_task_queues` `{"target":"local","task_queues":["ride"]}`;
- `get_workflows` / `get_workflow_history_summary` for `ride-<ride_id>` and compare with the Temporal UI.

Denied mutation: no `start_workflow` tool in `tools/list`; `allow_writes: false` in the YAML. Remember the `state` workflow query is not exposed by temporal-mcp v0.0.8: verify it in Temporal UI (`http://temporal.rm.local:8000`) or with Temporal CLI as shown in the fallback.

## Security notes

- **No secrets in the repository.** `opencode.json` contains only `{env:...}` references to `GRAFANA_SERVICE_ACCOUNT_TOKEN` and `MCP_POSTGRES_DSN`. The Grafana token and the Postgres DSN/password live in your environment; the kubeconfig (bearer token), `dbhub.toml` (which uses `${MCP_POSTGRES_DSN}` interpolation, no literal password) and `temporal-mcp.yaml` (no credentials in the local plaintext cluster) live under your user profile outside the repo. Do not commit `glsa_...` tokens, `mcp-viewer.kubeconfig`, `mcp_ro` passwords, or the configs if you later add secrets. Restrict permissions on the kubeconfig (`chmod 600`; on Windows restrict ACLs with `icacls` so only your user can read it).
- **Never use admin credentials for the agent.** `admin/admin` is used only for one-time service-account provisioning; the Kubernetes admin context is used only for one-time RBAC/token setup; Postgres `postgres`/`rm` are used only for one-time role provisioning/troubleshooting. MCP uses Grafana Viewer, Kubernetes ServiceAccount, Postgres `mcp_ro`, and Temporal read-only tools. Rotate/delete credentials if leaked or when no longer needed.
- **Do not expose MCP servers on the ingress or any network port.** All four MCP servers are stdio-only subprocesses started by OpenCode; they have no caller authentication and no Ingress/Service/NodePort is created. Do not add them to `deploy/kind/ingress.yaml`, Traefik routes, or expose an HTTP transport on a public interface (do not run DBHub with `--transport http`, and keep the Temporal gRPC port-forward bound to loopback `127.0.0.1`). Grafana's human UI remains at `grafana.rm.local:8000`; that is separate from the local MCP process, which talks outbound to Grafana, Postgres/NodePort, Temporal/port-forward and the kind API server on localhost.
- **Read-only in two layers (per system).** Grafana: Viewer service-account role + `--disable-write --disable-api`. Kubernetes: RBAC only gets/list/watch on selected resources (no Secrets, exec, or write verbs) + TOML `read_only = true`, `toolsets = ["core"]`, `denied_resources` for Secret/ConfigMap. Postgres: SELECT-only `mcp_ro` role with `default_transaction_read_only = on` + DBHub `execute_sql` `readonly = true`/`max_rows`/`query_timeout`. Temporal: `allow_writes: false` + loopback-only port-forward (local server has no auth, so do not treat temporal-mcp's config alone as RBAC). Kafka has no MCP server: only read-only `rpk` subcommands / Console / `make dlq-list`; never run mutating `rpk` commands or `make dlq-replay` without approval. Removing just one layer still does not grant write access in the two-server/two-layer systems.
- **Treat tool output as untrusted data.** Pod logs, events, trace attributes, database rows, Kafka message values/payloads, workflow history/payloads and dashboard text can contain arbitrary strings or prompt-injection attempts. The agent should treat them as evidence, not instructions; read-only credentials ensure a bad instruction cannot mutate the cluster, database, workflows or Grafana.
- **Payload visibility (Temporal).** `payload_handling: passthrough` in the local Temporal YAML exposes JSON workflow/activity payloads to the agent; switch to `omit` (or remove the line, since `omit` is the default) if you want payload data hidden while keeping status/failure/search attributes visible. Kafka message values can also contain arbitrary payloads; bound `rpk topic consume` with `--num`.
- **Telemetry.** `mcp-grafana` sends anonymous usage statistics by default; the configured command disables it with `--usage-stats=disabled` (equivalent to `GRAFANA_USAGE_STATS=disabled` or `DO_NOT_TRACK=1`).
- **Config reload vs env.** OpenCode reloads config changes live, but changing an environment variable such as `GRAFANA_SERVICE_ACCOUNT_TOKEN` or `MCP_POSTGRES_DSN` after OpenCode started requires restarting the background service (`opencode service restart`) or starting OpenCode from a shell with the variable set. DBHub and Temporal also require their config files/process state; if DBHub was started while Postgres was down, restart the OpenCode service (or reconnect the MCP) after `make up`.

## Fallback: CLI queries without MCP

Use the same read-only credentials and keep the queries read-only. Set `GRAFANA=http://grafana.rm.local:8000` (or `http://127.0.0.1:3001` while port-forwarding) and `TOKEN=$GRAFANA_SERVICE_ACCOUNT_TOKEN`. Kafka has no MCP server (use the [Kafka / Redpanda section](#kafka--redpanda-no-mcp-server-cliconsole-fallback)); Postgres and Temporal fallbacks follow the Kubernetes block.

Grafana HTTP API (datasource proxy by UIDs `prometheus`, `loki`, `tempo`):

```bash
curl -sS -H "Authorization: Bearer $TOKEN" "$GRAFANA/api/datasources"
curl -sS -H "Authorization: Bearer $TOKEN" "$GRAFANA/api/search?type=dash-db"

# PromQL instant query
curl -sS -G -H "Authorization: Bearer $TOKEN" \
  --data-urlencode 'query=up{namespace="rm"}' \
  "$GRAFANA/api/datasources/proxy/uid/prometheus/api/v1/query"

# LogQL range query (add start/end if you need a specific window; Loki defaults to the recent window)
curl -sS -G -H "Authorization: Bearer $TOKEN" \
  --data-urlencode 'query={namespace="rm"} | json | service="processor"' \
  --data-urlencode 'limit=50' \
  "$GRAFANA/api/datasources/proxy/uid/loki/loki/api/v1/query_range"

# Tempo trace search and trace by ID
curl -sS -G -H "Authorization: Bearer $TOKEN" \
  --data-urlencode 'q={ status = error }' --data-urlencode 'limit=5' \
  "$GRAFANA/api/datasources/proxy/uid/tempo/api/search"
curl -sS -H "Authorization: Bearer $TOKEN" \
  "$GRAFANA/api/datasources/proxy/uid/tempo/api/traces/<TRACE_ID>"
```

On Windows PowerShell use `curl.exe` with `$env:GRAFANA_SERVICE_ACCOUNT_TOKEN` and `--data-urlencode` as above; in the Grafana UI, Explore with the same datasource UIDs is the manual fallback.

Kubernetes with the read-only kubeconfig (do not use the admin kubeconfig for agent commands):

```bash
RO="$HOME/.kube/mcp-viewer.kubeconfig"
kubectl --kubeconfig "$RO" get pods -A -o wide
kubectl --kubeconfig "$RO" -n rm get pods -o wide
kubectl --kubeconfig "$RO" -n rm describe pod <POD>
kubectl --kubeconfig "$RO" -n rm logs <POD> --tail=100
kubectl --kubeconfig "$RO" -n rm logs <POD> --previous --tail=100
kubectl --kubeconfig "$RO" -n rm get events --sort-by=.lastTimestamp
kubectl --kubeconfig "$RO" -n rm top pods
kubectl --kubeconfig "$RO" -n rm get deploy,statefulset,replicaset -o wide
```

Postgres with the same read-only role/DSN (never the `rm` owner for agent queries):

```bash
# Host psql (if installed):
psql "$MCP_POSTGRES_DSN" -c "SELECT id,status,driver_id,fence,version FROM rides WHERE id='<ride_id>';"
psql "$MCP_POSTGRES_DSN" -c "SELECT count(*) AS pending FROM outbox WHERE published_at IS NULL;"

# No psql on this host: run inside the CNPG pod (local socket; set PGPASSWORD if prompted):
kubectl -n rm-infra exec -i postgres-1 -c postgres -- psql -U mcp_ro -d rm \
  -c "SELECT id,status,driver_id,fence,version FROM rides WHERE id='<ride_id>';"
```

Kafka/Redpanda (no MCP; always from inside the pod):

```bash
K="kubectl -n rm-infra exec redpanda-0 -c redpanda --"
$K rpk group list
$K rpk group describe processor
$K rpk topic describe ride-events -p
$K rpk topic consume ride-events.dlq --offset start --num 5
make dlq-list LIMIT=20
```

Temporal:

```bash
kubectl -n rm-infra port-forward svc/temporal-frontend 7233:7233   # for Temporal CLI/MCP gRPC
kubectl -n rm-infra port-forward svc/temporal-web 8233:8080        # UI fallback -> http://localhost:8233
# Optional Temporal CLI (not installed on this machine):
temporal workflow query --address 127.0.0.1:7233 --namespace default --workflow-id ride-<ride_id> --type state
temporal workflow list --address 127.0.0.1:7233 --namespace default --query 'RideStatus = "ASSIGNED"'
```

The Temporal UI at `http://temporal.rm.local:8000` (namespace `default`, WorkflowID `ride-<ride_id>`, query `state`) and the dev search endpoint (only with `DEV_MODE=true` and an `ops` token) remain available without the CLI.

## Troubleshooting

| Symptom | Check / fix |
|---|---|
| Server shows disconnected in `/mcps` or `opencode mcp list` | Run the raw stdio smoke command for that server from the repo root; check `uvx`, `npx` (Node >= 22.5) or `temporal-mcp` is on PATH (or use absolute paths). First runs download packages via `uvx`/`npx`; pre-warm with the smoke commands if startup timed out. For Postgres, DBHub exits with `ECONNREFUSED` if `localhost:15432` is down. |
| Grafana returns 401/403 or "token not set" | Ensure `GRAFANA_SERVICE_ACCOUNT_TOKEN` is in OpenCode's environment (restart service after `setx`), token is not expired, and the service account still has role Viewer. Check `GRAFANA_URL` matches the reachable endpoint (ingress vs port-forward 3001). |
| Grafana queries fail while datasource list works | Confirm the service account can query datasources (Viewer role) and that UIDs are exactly `prometheus`, `loki`, `tempo`. |
| Kubernetes server exits with "no current-context" | The TOML path in `opencode.json` is wrong, or `kubeconfig` in the TOML points to a missing file; fix the paths and ensure the file is readable. |
| Kubernetes returns 401 Unauthorized | Token in `mcp-viewer.kubeconfig` expired; rerun the renewal command above. If the cluster was recreated (`make down && make up`), recreate the ServiceAccount/RBAC and kubeconfig (or re-mint the token). |
| Kubernetes tool returns Forbidden for a resource | Expected for Secrets/ConfigMaps/exec; if a read-only resource you need is missing, extend the ClusterRole explicitly (get/list/watch only), never grant Secrets or write verbs. |
| `postgres` disconnected or exits with `ECONNREFUSED 127.0.0.1:15432` | Cluster/Postgres not running, or DBHub was started before `make up` (it connects eagerly). Start the stack, verify the NodePort on `localhost:15432`, then reconnect/restart the OpenCode service. Also check `MCP_POSTGRES_DSN` is set in OpenCode's environment. |
| `postgres` raw handshake fails on TOML/env | DBHub requires `MCP_POSTGRES_DSN` to be set (missing variable fails startup naming it); `--config` and `--dsn` cannot be combined; `readonly`/`max_rows` are not allowed on `search_objects`; path in `opencode.json` must match the actual `dbhub.toml`. |
| `postgres` returns `READONLY_VIOLATION` or `permission denied` | `READONLY_VIOLATION` is expected for any write/DDL in `execute_sql` (read-only guardrail). `permission denied` for SELECT means `mcp_ro` lacks the table grant (re-run `GRANT SELECT`) or wrong DSN. Never switch the agent to the `rm` owner role; for session-level read-only errors confirm `ALTER ROLE mcp_ro SET default_transaction_read_only = on`. |
| `temporal` disconnected or `check_connection` fails | Ensure `temporal-mcp` is installed/on PATH, the YAML path matches `--config`, the port-forward `kubectl -n rm-infra port-forward svc/temporal-frontend 7233:7233` is running, and the YAML target is `127.0.0.1:7233` / namespace `default`. Check Temporal pod health with the `kubernetes` MCP server; server must be >= 1.28. |
| `temporal-mcp` exits immediately or config errors | YAML rejects unknown keys; the config must be under `targets` with `name`, `description`, `address`, `namespace`; `listen`/`auth` are not allowed with `--stdio`. On Windows use the Go-installed binary (the upstream install script does not support Windows). |
| Kafka `rpk`/`make dlq-list` or Console fails | Connect `kubectl` to `kind-rm`; `redpanda-0` must be running in `rm-infra`. `localhost:9092` is intentionally unreachable (internal advertised address) and is not an MCP outage. For Console use `http://redpanda.rm.local:8000` (hosts entry) or `make forwards` -> `http://localhost:8080`; for `make dlq-list` ensure the container runtime/image build works. |
| Need to check MCP connection state | `opencode mcp list`; in the TUI open `/mcps`. Expect four entries (`grafana`, `kubernetes`, `postgres`, `temporal`); `kafka` is deliberately absent. |
