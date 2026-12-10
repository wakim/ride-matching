---
id: I06
title: Chart Helm genérico, values de todos os serviços, builds no Tilt
track: infra
status: todo
assignee: ""
depends_on: [I01]
contracts: [config.md, kafka.md, http-api.md]
---

## Contexto

Os serviços (B01–B12, W01) **não tocam em `deploy/`** (`TODO.md#como-paralelizar`). Esta tarefa cria, de uma vez, o chart genérico que instala qualquer serviço Go, os values de **todos** os serviços de `docs/contracts/config.md` e a seção de serviços do Tilt (build da imagem + deploy + port-forward). Quando um serviço passar a ter `cmd/<svc>/main.go`, ele aparece no Tilt automaticamente, sem ninguém editar deploy.

## Objetivo

`deploy/helm/service` (chart), `deploy/helm/values/<svc>.yaml` para `ingest`, `processor`, `rideapi`, `worker`, `relay`, `gateway`, `simulator`, `panel`, e `deploy/helm/Tiltfile` que constrói e sobe cada serviço existente em `rm` com env, portas, probes, recursos, réplicas, HPA e `PodMonitor` corretos.

## Escopo

**Dentro**

- Chart `deploy/helm/service` (Deployment ou StatefulSet, Services, HPA, PodMonitor, Secret ref, Downward API).
- Values comuns e por serviço.
- Secret de dev `rm-dev` com `DEV_JWT_SECRET`.
- `deploy/helm/Tiltfile` com `docker_build` e deploy de cada serviço, port-forwards e dependências.

**Fora**

- `ScaledObject`s (I08, em `deploy/helm/scaling/**`). Aqui só deixamos as réplicas de `processor` e `worker` sob controle externo.
- OSRM (I09) e o Job `migrate` (I03).
- Dockerfile do painel (W01, em `web/panel/`).
- Código dos serviços.

## Arquivos

Pode criar/alterar:

- `deploy/helm/**` **exceto** `deploy/helm/scaling/**` (que é da I08): `deploy/helm/service/**`, `deploy/helm/values/**`, `deploy/helm/secrets/**`, `deploy/helm/Tiltfile`
- Seção de serviços do Tilt = `deploy/helm/Tiltfile` (já incluído pelo `Tiltfile` da raiz, I01)

## Especificação

### 1. Chart `deploy/helm/service`

`Chart.yaml`: `name: service`, `version: 0.1.0`, `appVersion: dev`.

`values.yaml` (defaults; cada chave documentada em comentário):

```yaml
name: ""                    # obrigatório; = nome do serviço = label service
kind: Deployment            # Deployment | StatefulSet
image:
  repository: ""            # default: ridematching/<name>
  tag: dev
  pullPolicy: IfNotPresent
replicas: 1
manageReplicas: true        # false → o campo replicas é omitido (KEDA/HPA controla)
ports:
  http: 8080                # null para serviços sem API pública
  admin: 9090               # null para o painel
service:
  enabled: true
  port: 8080                # porta do Service
  targetPort: http          # http | admin
headless:
  enabled: false            # StatefulSet: Service "<name>-headless"
simReplicasEnv: false       # true só no simulator: gera SIM_REPLICAS a partir de replicas
env: {}                     # mapa VAR: valor (strings)
secretEnv: []               # [{name: DEV_JWT_SECRET, secret: rm-dev, key: DEV_JWT_SECRET}]
podNameEnv: true            # injeta POD_NAME via Downward API
probes:
  type: admin               # admin (/healthz,/readyz na porta admin) | http (path na porta http) | tcp
  httpPath: /
  readiness: { initialDelaySeconds: 3, periodSeconds: 5, failureThreshold: 3 }
  liveness:  { initialDelaySeconds: 10, periodSeconds: 10, failureThreshold: 6 }
resources:
  requests: { cpu: 50m, memory: 64Mi }
  limits:   { cpu: 500m, memory: 256Mi }
hpa:
  enabled: false
  minReplicas: 1
  maxReplicas: 4
  cpuUtilization: 70
podMonitor:
  enabled: true             # requer CRD do kube-prometheus-stack (I07)
terminationGracePeriodSeconds: 25   # > 20 s de shutdown gracioso (conventions.md)
```

Templates obrigatórios:

- `_helpers.tpl`: labels `app.kubernetes.io/name: <name>`, `app.kubernetes.io/part-of: ride-matching`, `service: <name>`; selector por `app.kubernetes.io/name`.
- `workload.yaml`: `Deployment` ou `StatefulSet` conforme `kind`.
  - `replicas` só se `manageReplicas`.
  - StatefulSet: `serviceName: <name>-headless` (exige `headless.enabled: true`; falhe com `fail` se não), `podManagementPolicy: Parallel`. Se `simReplicasEnv`, **env `SIM_REPLICAS` gerado automaticamente** a partir de `.Values.replicas` (garante a regra de `config.md`: `SIM_REPLICAS` igual a `replicas`). Dois serviços usam StatefulSet: `simulator` e `gateway` (C20); só o `simulator` liga `simReplicasEnv`.
  - Env sempre: `SERVICE_NAME=<name>`, `HTTP_ADDR=:<ports.http>` (se houver), `ADMIN_ADDR=:<ports.admin>` (se houver); depois `env` (ordenado por chave para não gerar diffs falsos); depois `secretEnv` via `secretKeyRef`; `POD_NAME` via `fieldRef: metadata.name` se `podNameEnv`.
  - Portas de container nomeadas `http` e `admin`.
  - Probes: `admin` → readiness `GET /readyz` e liveness `GET /healthz` na porta `admin`; `http` → `GET httpPath` na porta `http`; `tcp` → `tcpSocket`.
  - `securityContext`: `runAsNonRoot: true`, `readOnlyRootFilesystem: true`, `allowPrivilegeEscalation: false` (distroless nonroot). Para o painel, `readOnlyRootFilesystem` configurável (`securityContext.readOnlyRootFilesystem`).
  - Annotation `checksum/env` com hash do `env` para reiniciar pods quando o env muda.
- `service.yaml`: `ClusterIP` `<name>` (se `service.enabled`) com porta `service.port` → `targetPort`. Nome da porta: `http` ou `admin`.
- `headless.yaml`: `<name>-headless`, `clusterIP: None`, `publishNotReadyAddresses: true`, mesma porta.
- `hpa.yaml`: `autoscaling/v2` com CPU `averageUtilization` (se `hpa.enabled`; exige `manageReplicas: false`, falhe com `fail` se ambos true).
- `podmonitor.yaml`: `monitoring.coreos.com/v1 PodMonitor` `<name>` com `podMetricsEndpoints: [{port: admin, path: /metrics, interval: 15s}]` (só se `ports.admin` e `podMonitor.enabled`).

### 2. Values

`deploy/helm/values/_common.yaml` (aplicado a todos os serviços Go, antes do específico):

```yaml
env:
  LOG_LEVEL: info
  KAFKA_BROKERS: redpanda.rm-infra.svc:9092
  VALKEY_ADDR: valkey.rm-infra.svc:6379
  PG_DSN: postgres://rm:rm@postgres.rm-infra.svc:5432/rm?sslmode=disable
  TEMPORAL_ADDR: temporal-frontend.rm-infra.svc:7233
  TEMPORAL_NAMESPACE: default
  OTEL_EXPORTER_OTLP_ENDPOINT: http://otel-collector.rm-obs.svc:4317
  DEV_MODE: "true"
  TIME_WARP: "1"
  SIM_EPOCH_MS: "1767225600000"   # C23; comum a todos os serviços Go
```

Atenção: em Helm, `env` do arquivo específico **mescla** com o comum (mapas fazem merge profundo). Por isso `env` é mapa, não lista.

`deploy/helm/secrets/rm-dev.yaml`: `Secret rm-dev` em `rm`, `stringData.DEV_JWT_SECRET: dev-only-change-me-0123456789abcdef` (32+ bytes; só para dev, comentar isso).

Tabela de values por serviço (valores obrigatórios; env específicos com os defaults de `config.md`, explicitados para ficarem visíveis):

| Serviço | kind | réplicas | ports (http/admin) | Service | probes | resources (req → lim) | HPA / escala | env específicos | secretEnv |
|---|---|---|---|---|---|---|---|---|---|
| `ingest` | Deployment | — (HPA) | 8080/9090 | `ingest:8080`→http | admin | 100m/128Mi → 1/256Mi | HPA min 1, max 4, CPU 70% (`config.md#escala`) | `INGEST_MAX_BATCH: "5000"` | — |
| `processor` | Deployment | 1, `manageReplicas: false` | —/9090 | nenhum (`service.enabled: false`) | admin | 100m/128Mi → 1/256Mi | KEDA (I08), min 1, máx. 12 | `GEOFENCE_RADIUS_M: "50"`, `GEOFENCE_MAX_SPEED_KMH: "5"`, `GEOFENCE_READINGS: "2"`, `MAX_PLAUSIBLE_SPEED_KMH: "150"` | — |
| `rideapi` | Deployment | — (HPA) | 8080/9090 | `rideapi:8080`→http | admin | 100m/128Mi → 1/256Mi | HPA min 1, max 4, CPU 70% | `OFFER_TIMEOUT_S: "10"`, `MAX_ROUNDS: "5"`, `SEARCH_RADII_M: "1000,2000,3000,5000,8000"`, `ARRIVAL_WAIT_S: "300"`, `RIDE_ID_NAMESPACE: "6f1c1f7e-3f1e-4f3a-9f5e-2b7f0c1d2e3a"` | `DEV_JWT_SECRET` de `rm-dev` |
| `worker` | Deployment | 1, `manageReplicas: false` | —/9090 | `worker:9090`→admin | admin | 100m/128Mi → 1/256Mi | KEDA (I08), min 1, máx. 6 | `LOCK_TTL_MS: "30000"`, `DRIVER_STALE_S: "30"` | — |
| `relay` | Deployment | 2 | —/9090 | nenhum | admin | 50m/64Mi → 500m/128Mi | fixa | `RELAY_BATCH: "200"`, `RELAY_POLL_MS: "100"` | — |
| `gateway` | **StatefulSet** (C20) | 2 (`gateway-0`, `gateway-1`) | 8080/9090 | `gateway:8080`→http **e** `gateway-headless` | admin | 100m/128Mi → 1/256Mi | fixa | `GATEWAY_PUSH_MS: "1000"`, `GATEWAY_ALLOWED_ORIGINS: "*"` (dev, com `DEV_MODE`), `GATEWAY_STALE_S: "30"` | — |
| `simulator` | StatefulSet (`simReplicasEnv: true`) | 1 | 8080/9090 | `simulator:8080`→http **e** `simulator-headless` | admin | 200m/128Mi → 1/512Mi | fixa (mudar com simulação pausada) | `SIM_DRIVERS: "500"`, `SIM_PASSENGERS: "200"`, `SIM_TICK_MS: "2000"`, `SIM_SPEED_KMH: "40"`, `SIM_SPEED_MODE: fixed`, `OSRM_URL: http://osrm.rm.svc:5000`, `INGEST_URL: http://ingest.rm.svc:8080`, `RIDEAPI_URL: http://rideapi.rm.svc:8080` (`SIM_REPLICAS` vem do template) | — |
| `panel` | Deployment | 1 | 3000/— | `panel:3000`→http | http `GET /` (ou `tcp`) | 100m/256Mi → 1/512Mi | fixa | `RIDEAPI_URL: http://rideapi.rm.svc:8080`, `GATEWAY_WS_URL: ws://localhost:18083/ws`, `SIMULATOR_URL: http://simulator.rm.svc:8080`, `WORKER_ADMIN_URL: http://worker.rm.svc:9090`, `PORT: "3000"`, `NODE_ENV: production` | — |

Observações:

- `POD_NAME` vai para **todos** os pods, inclusive o painel (default `podNameEnv: true`, nenhum values desliga; C20): o simulador usa para o ordinal, o gateway para o group `gateway-<POD_NAME>` (`kafka.md`) e todos para logs.
- O gateway é StatefulSet para que `gateway-0`/`gateway-1` reaproveitem o consumer group no restart (C20); um Deployment geraria um group novo a cada pod.
- HPA de `ingest`/`rideapi` exige `metrics-server`, instalado pela I08 (C26).
- O painel **não** recebe `_common.yaml` (não é Go); `podMonitor.enabled: false`, `ports.admin: null`, `securityContext.readOnlyRootFilesystem: false`.
- `processor` e `worker` com `manageReplicas: false` e `hpa.enabled: false`: quem controla é o `ScaledObject` (I08). Sem o campo `replicas` no manifest, o Tilt não "briga" com o KEDA.
- `ingest` e `rideapi` com `manageReplicas: false` e `hpa.enabled: true`.

### 3. `deploy/helm/Tiltfile`

```python
load('../kind/lib/Tiltfile', 'deps')

k8s_yaml('secrets/rm-dev.yaml')
k8s_resource(new_name='rm-secrets', objects=['rm-dev:secret'], resource_deps=deps('namespaces'), labels=['services'])

INFRA = {
    'ingest':    deps('redpanda-topics'),
    'processor': deps('redpanda-topics', 'valkey', 'migrate', 'temporal'),
    'rideapi':   deps('temporal', 'valkey', 'migrate'),
    'worker':    deps('temporal', 'valkey', 'migrate'),
    'relay':     deps('migrate', 'redpanda-topics'),
    'gateway':   deps('redpanda-topics'),
    'simulator': deps('valkey', 'redpanda-topics', 'osrm'),
}
EXTRA_DEPS = {'simulator': ['ingest'], 'panel': ['rideapi', 'gateway']}   # só se esses recursos existirem
PORT_FORWARDS = {
    'ingest':    ['18081:8080'],
    'rideapi':   ['18082:8080'],
    'gateway':   ['18083:8080'],
    'simulator': ['18084:8080'],
    'worker':    ['18085:9090'],
    'panel':     ['3000:3000'],
}
present = []

for svc in ['ingest', 'processor', 'rideapi', 'worker', 'relay', 'gateway', 'simulator']:
    if not os.path.exists(os.path.join(config.main_dir, 'cmd', svc, 'main.go')):
        continue
    present.append(svc)
    docker_build('ridematching/' + svc, config.main_dir,
                 dockerfile=os.path.join(config.main_dir, 'Dockerfile'),
                 build_args={'SERVICE': svc},
                 only=['go.mod', 'go.sum', 'cmd/' + svc, 'internal'])
    k8s_yaml(helm('service', name=svc, namespace='rm',
                  values=['values/_common.yaml', 'values/%s.yaml' % svc]))
    k8s_resource(svc, port_forwards=PORT_FORWARDS.get(svc, []),
                 resource_deps=['rm-secrets'] + INFRA[svc] + [d for d in EXTRA_DEPS.get(svc, []) if d in present],
                 labels=['services'])

if os.path.exists(os.path.join(config.main_dir, 'web', 'panel', 'Dockerfile')):
    docker_build('ridematching/panel', os.path.join(config.main_dir, 'web', 'panel'))
    k8s_yaml(helm('service', name='panel', namespace='rm', values=['values/panel.yaml']))
    k8s_resource('panel', port_forwards=PORT_FORWARDS['panel'],
                 resource_deps=[d for d in EXTRA_DEPS['panel'] if d in present], labels=['services'])
```

Notas:

- Ordem do loop importa para `EXTRA_DEPS` (`ingest` antes de `simulator`).
- `helm()` do Tilt é `helm template`: sem hooks, o que é o desejado aqui.
- Se o CRD `PodMonitor` não existir (I07 ainda não pronta), o apply falha. Passe `--set podMonitor.enabled=false` quando `deps('kps')` for vazio (use `set=` no `helm()`), e adicione `deps('kps')` em `resource_deps` quando existir.
- Para iteração rápida, pode-se usar `live_update`? **Não**: imagem distroless sem shell; rebuild completo é aceitável (cache do Docker cobre `go mod download`).

## Métricas e logs

O chart não emite métricas; garante o scrape: `PodMonitor` por serviço Go na porta `admin` `/metrics` a cada 15 s. Labels de pod `service: <name>` permitem `sum by (service)` nos dashboards (Q03).

## Critérios de aceite

- [ ] `helm lint deploy/helm/service -f deploy/helm/values/_common.yaml -f deploy/helm/values/<svc>.yaml` passa para os 7 serviços Go; `helm lint ... -f values/panel.yaml` passa.
- [ ] `helm template` de cada serviço (os 7 Go **e** o painel) gera `POD_NAME` por `fieldRef: metadata.name`; os Go também `SIM_EPOCH_MS`, env com todas as variáveis da tabela, `SERVICE_NAME`, `HTTP_ADDR`/`ADMIN_ADDR` coerentes com as portas; probes corretas; `processor`/`worker`/`ingest`/`rideapi` **sem** campo `replicas`.
- [ ] `helm template simulator` gera `StatefulSet` com `serviceName: simulator-headless`, Services `simulator` (ClusterIP) e `simulator-headless` (`clusterIP: None`), e `SIM_REPLICAS` = `replicas`; com `--set replicas=3`, `SIM_REPLICAS: "3"`.
- [ ] `helm template gateway` gera `StatefulSet` `gateway` com 2 réplicas, `serviceName: gateway-headless`, Services `gateway` (ClusterIP 8080) e `gateway-headless`, env `GATEWAY_ALLOWED_ORIGINS` e `GATEWAY_STALE_S`, e **sem** `SIM_REPLICAS`.
- [ ] `helm template rideapi` contém `secretKeyRef` para `rm-dev/DEV_JWT_SECRET` e `HorizontalPodAutoscaler` min 1 max 4; `helm template ingest` idem (HPA min 1 max 4).
- [ ] `hpa.enabled=true` com `manageReplicas=true` falha no template com mensagem clara.
- [ ] Script `deploy/helm/test.sh` (ou alvo documentado) que roda `helm lint` + `helm template` para todos e valida com `kubeconform -strict -ignore-missing-schemas` (PodMonitor/HPA). Sai ≠ 0 em erro.
- [ ] Com um `cmd/<svc>/main.go` mínimo que use `httpx.NewAdmin` (ex.: criado localmente, sem commitar), `tilt up` constrói `ridematching/<svc>:dev`, o pod fica `Ready` e o port-forward da tabela responde em `/healthz` (via `kubectl port-forward` na 9090) — documente o teste nas notas.
- [ ] Sem nenhum `cmd/*/main.go` nem `web/panel/Dockerfile`, o `Tiltfile` carrega sem erro (só cria `rm-secrets`).

## Como testar

```bash
for s in ingest processor rideapi worker relay gateway simulator; do
  helm lint deploy/helm/service -f deploy/helm/values/_common.yaml -f deploy/helm/values/$s.yaml || exit 1
  helm template $s deploy/helm/service -n rm -f deploy/helm/values/_common.yaml -f deploy/helm/values/$s.yaml \
    | kubeconform -strict -ignore-missing-schemas -summary
done
helm template panel deploy/helm/service -n rm -f deploy/helm/values/panel.yaml | kubeconform -strict -ignore-missing-schemas
helm template simulator deploy/helm/service -f deploy/helm/values/_common.yaml -f deploy/helm/values/simulator.yaml --set replicas=3 | grep -A1 SIM_REPLICAS
make up   # e verificar no Tilt a label "services"
```

## Armadilhas

- **Merge de listas no Helm**: listas são substituídas, não mescladas. Por isso `env` é mapa; não converta para lista de `{name,value}` nos values.
- **Números em env**: valores precisam ser strings no manifest (`"5000"`); use `quote` no template.
- **`replicas` + KEDA/HPA**: se o manifest tiver `replicas`, cada `tilt up` reseta a escala. Omitir o campo é obrigatório para `processor`, `worker`, `ingest` e `rideapi`.
- **`SIM_REPLICAS` no gateway**: o template só gera a variável com `simReplicasEnv`; não acople a geração a `kind: StatefulSet`.
- **`SIM_REPLICAS` divergente** de `replicas` quebra o sharding `driver_id % N` silenciosamente; nunca o coloque em `values/simulator.yaml` à mão.
- **Painel e `GATEWAY_WS_URL`**: o valor é a URL **pública** (`ws://localhost:18083/ws`), usada pelo navegador via port-forward; não troque pela interna.
- **`docker_build` com `only`**: esquecer `internal` quebra o build; incluir `web/` deixa o contexto enorme.
- **`readOnlyRootFilesystem`** pode quebrar bibliotecas que escrevem em `/tmp`; se algum serviço precisar, adicione `emptyDir` em `/tmp` no template (para todos).

## Notas do implementador

