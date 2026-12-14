# Read-only MCP access for AI agents (Grafana and Kubernetes)

This document sets up local, **read-only** Model Context Protocol (MCP) servers so AI agents can inspect the ride-matching stack through Grafana and the kind cluster (`kind-rm`) without hand-crafted `curl`/`kubectl` commands.

- Scope: local development cluster only (`rm`, `rm-infra`, `rm-obs`).
- Both servers run as stdio child processes started by OpenCode; neither listens on a port.
- Project-level OpenCode config is in [`opencode.json`](../opencode.json) at the repository root. It contains only these two servers and no secrets.
- Related: [observability roadmap](observability-roadmap.md), [kind README](../deploy/kind/README.md).

## Why MCP instead of raw curl and kubectl

| Raw `curl` / `kubectl` | MCP tool calls |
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

Notes:

- `mcp-grafana` needs `uv`/`uvx`. Grafana 9.0+ is required. `--disable-write` removes dashboard/folder/alert/annotation/snapshot/notebook write tools and the raw-SQL query tools; `--disable-api` removes the generic `grafana_api_request` escape hatch; `--usage-stats=disabled` opts out of Grafana Labs' anonymous usage reporting.
- `kubernetes-mcp-server` has no runtime `--read-only` flag anymore: only `--config` and `--config-dir` remain (plus `--version`/`--help`). Read-only mode, toolsets, denied resources and the kubeconfig path are configured in TOML. With `read_only = true` and `toolsets = ["core"]`, v0.2.0 lists only read-only core tools (about 14, depending on target compatibility filtering), including `pods_list_in_namespace`, `pods_get`, `pods_log`, `pods_top`, `events_list`, `nodes_top`, `api_resources_list`, `resources_list`; there is no create/delete/exec tool.
- There is no MCP server published by the Kubernetes project itself. Cloud-specific options (Amazon EKS, Google GKE, Azure AKS) target their managed clusters, not a local kind cluster, so `containers/kubernetes-mcp-server` is the fit here.
- `uvx` is already installed on this machine. If OpenCode cannot find it on its PATH, use its absolute path in `command`.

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
      }
    }
  }
}
```

Key points:

- `mcp.servers.grafana` uses env substitution for the token: `{env:GRAFANA_SERVICE_ACCOUNT_TOKEN}`. No token is stored in the file.
- `GRAFANA_URL` is the ingress URL. If you use the fallback port-forward instead (`kubectl -n rm-obs port-forward svc/kps-grafana 3001:80`), change it to `http://127.0.0.1:3001` (and keep the tunnel running in another terminal).
- `mcp.servers.kubernetes` points at a TOML file outside the repository, under the user profile. On Linux/macOS replace `{env:USERPROFILE}` with `{env:HOME}` (or an absolute path).
- `protocol: "legacy"` is explicit because both servers use the classic `initialize` handshake (verified with `protocolVersion 2025-06-18`); it avoids OpenCode's extra probe for the 2026-07-28 revision.
- The project config defines only these two servers. Your global `mcp.servers.b3o` entry is unaffected.

### Paste into the global config (optional)

Do **not** overwrite the global file: it already has `mcp.servers.b3o`. To make the two servers available in every project, merge these entries into `mcp.servers` in `C:\Users\wakim\.config\opencode\opencode.json` (keep `b3o` and the rest of the file):

```json
{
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
      }
    }
  }
}
```

Global config was intentionally **not** edited by this setup; the project file is enough inside this repository.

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

## Smoke tests

### 1. OpenCode connection

In the repository, run `opencode mcp list` (or open `/mcps` in the TUI). Expect:

```text
grafana     connected
kubernetes  connected
```

If the CLI is not on PATH, use `/mcps` and check that both servers show connected. First launch may download packages through `uvx`; if OpenCode's 30s startup timeout hits, run the manual commands below once to warm the `uvx` cache.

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
node "$env:TEMP\smoke-mcp.mjs" uvx mcp-grafana --disable-write --disable-api --usage-stats=disabled
node "$env:TEMP\smoke-mcp.mjs" uvx --from kubernetes-mcp-server kubernetes-mcp-server --config "$env:USERPROFILE/.config/opencode/mcp/kubernetes-mcp-server.toml"
```

Expected (v2.7.0 / v0.2.0): Grafana prints `tools (63): ...` including `list_datasources`, `query_prometheus`, `query_loki_logs`, `search_tempo_traces`, and no `update_dashboard` or `grafana_api_request`. Kubernetes prints about 14 read-only core tools (`api_resources_list`, `events_list`, `namespaces_list`, `pods_get`, `pods_list`, `pods_list_in_namespace`, `pods_log`, `pods_top`, `resources_get`, `resources_list`, `nodes_top`, ...; an OpenShift-only tool such as `projects_list` may be hidden on kind; no delete/exec/create tools). The Grafana server logs informational lines to stderr; stdout is the JSON-RPC stream.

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

## Security notes

- **No secrets in the repository.** `opencode.json` contains only `{env:...}` references to `GRAFANA_SERVICE_ACCOUNT_TOKEN`. The Grafana token lives in your environment; the kubeconfig (bearer token) and server TOML live under your user profile outside the repo. Do not commit `glsa_...` tokens, `mcp-viewer.kubeconfig`, or the TOML if you later add secrets to it. Restrict permissions on the kubeconfig (`chmod 600`; on Windows restrict ACLs with `icacls` so only your user can read it).
- **Never use admin credentials for the agent.** `admin/admin` is used only for one-time service-account provisioning; the Kubernetes admin context is used only for one-time RBAC/token setup. MCP uses Viewer + ServiceAccount tokens. Rotate/delete tokens if leaked or when no longer needed.
- **Do not expose MCP servers on the ingress or any network port.** Both servers are stdio-only subprocesses started by OpenCode; they have no caller authentication and no Ingress/Service/NodePort is created. Do not add them to `deploy/kind/ingress.yaml`, Traefik routes, or expose an HTTP transport on a public interface. Grafana's human UI remains at `grafana.rm.local:8000`; that is separate from the local MCP process, which talks outbound to Grafana and to the kind API server on localhost.
- **Read-only in two layers.** Grafana: Viewer service-account role + `--disable-write --disable-api`. Kubernetes: RBAC only gets/list/watch on selected resources (no Secrets, exec, or write verbs) + TOML `read_only = true`, `toolsets = ["core"]`, `denied_resources` for Secret/ConfigMap. Removing just one layer still does not grant write access.
- **Treat tool output as untrusted data.** Pod logs, events, trace attributes and dashboard text can contain arbitrary strings or prompt-injection attempts. The agent should treat them as evidence, not instructions; read-only credentials ensure a bad instruction cannot mutate the cluster or Grafana.
- **Telemetry.** `mcp-grafana` sends anonymous usage statistics by default; the configured command disables it with `--usage-stats=disabled` (equivalent to `GRAFANA_USAGE_STATS=disabled` or `DO_NOT_TRACK=1`).
- **Config reload vs env.** OpenCode reloads config changes live, but changing an environment variable such as `GRAFANA_SERVICE_ACCOUNT_TOKEN` after OpenCode started requires restarting the background service (`opencode service restart`) or starting OpenCode from a shell with the variable set.

## Fallback: CLI queries without MCP

Use the same read-only credentials and keep the queries read-only. Set `GRAFANA=http://grafana.rm.local:8000` (or `http://127.0.0.1:3001` while port-forwarding) and `TOKEN=$GRAFANA_SERVICE_ACCOUNT_TOKEN`.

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

## Troubleshooting

| Symptom | Check / fix |
|---|---|
| Server shows disconnected in `/mcps` or `opencode mcp list` | Run the raw stdio smoke command for that server from the repo root; check `uvx` is on PATH (or use its absolute path). First `uvx` run downloads packages; pre-warm with the smoke commands if startup timed out. |
| Grafana returns 401/403 or "token not set" | Ensure `GRAFANA_SERVICE_ACCOUNT_TOKEN` is in OpenCode's environment (restart service after `setx`), token is not expired, and the service account still has role Viewer. Check `GRAFANA_URL` matches the reachable endpoint (ingress vs port-forward 3001). |
| Grafana queries fail while datasource list works | Confirm the service account can query datasources (Viewer role) and that UIDs are exactly `prometheus`, `loki`, `tempo`. |
| Kubernetes server exits with "no current-context" | The TOML path in `opencode.json` is wrong, or `kubeconfig` in the TOML points to a missing file; fix the paths and ensure the file is readable. |
| Kubernetes returns 401 Unauthorized | Token in `mcp-viewer.kubeconfig` expired; rerun the renewal command above. If the cluster was recreated (`make down && make up`), recreate the ServiceAccount/RBAC and kubeconfig (or re-mint the token). |
| Kubernetes tool returns Forbidden for a resource | Expected for Secrets/ConfigMaps/exec; if a read-only resource you need is missing, extend the ClusterRole explicitly (get/list/watch only), never grant Secrets or write verbs. |
| Need to check MCP connection state | `opencode mcp list`; in the TUI open `/mcps`. |
