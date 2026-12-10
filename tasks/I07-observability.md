---
id: I07
title: Prometheus, Grafana, Tempo, OTel Collector
track: infra
status: todo
assignee: ""
depends_on: [I01]
contracts: [config.md]
---

## Contexto

Todo serviço Go expõe métricas Prometheus (`rm_*`, label `service`) no admin `:9090/metrics` e envia traces OTLP gRPC para `otel-collector.rm-obs.svc:4317` (`docs/conventions.md#observabilidade`, `config.md`). Esta tarefa instala a pilha que recebe tudo isso em `rm-obs` e deixa pronto o carregamento automático de dashboards e regras que a Q03 vai escrever em `deploy/observability/dashboards/` e `deploy/observability/rules/`.

## Objetivo

kube-prometheus-stack (Prometheus + Grafana + operator), Tempo e OpenTelemetry Collector em `rm-obs`; Prometheus descobrindo `PodMonitor`/`ServiceMonitor`/`PrometheusRule` de qualquer namespace; Grafana em `localhost:3001` com datasources Prometheus e Tempo; traces dos serviços visíveis no Tempo.

## Escopo

**Dentro**

- Values de `kube-prometheus-stack`, `grafana/tempo`, `open-telemetry/opentelemetry-collector`.
- `PodMonitor`s da infraestrutura (Redpanda, Valkey, Temporal, Collector).
- Carregador de dashboards (ConfigMaps com label do sidecar do Grafana) e de regras (`PrometheusRule`) a partir das pastas da Q03.
- `deploy/observability/Tiltfile` com recursos `kps`, `tempo`, `otel-collector`, `obs-extras`.

**Fora**

- Conteúdo de `deploy/observability/dashboards/**` e `deploy/observability/rules/**` (Q03).
- `PodMonitor` dos serviços Go (vem do chart da I06).
- metrics-server para HPA (I08, `CHANGES.md` C26).

## Arquivos

Pode criar/alterar:

- `deploy/observability/**` **exceto** `deploy/observability/dashboards/**` e `deploy/observability/rules/**`
  (ex.: `kps-values.yaml`, `tempo-values.yaml`, `otel-collector-values.yaml`, `monitors/*.yaml`, `Tiltfile`)

## Especificação

### 1. kube-prometheus-stack

- Repo `https://prometheus-community.github.io/helm-charts` (nome `prometheus-community`), chart `kube-prometheus-stack`, versão fixada. Release **`kps`**, namespace `rm-obs`.

`kps-values.yaml`:

```yaml
fullnameOverride: kps
alertmanager:
  enabled: false                 # alertas só visíveis no Prometheus/Grafana
kubeEtcd: { enabled: false }     # inacessíveis no kind
kubeControllerManager: { enabled: false }
kubeScheduler: { enabled: false }
kubeProxy: { enabled: false }
prometheus:
  prometheusSpec:
    retention: 2d
    scrapeInterval: 15s
    evaluationInterval: 15s
    serviceMonitorSelectorNilUsesHelmValues: false
    podMonitorSelectorNilUsesHelmValues: false
    ruleSelectorNilUsesHelmValues: false
    serviceMonitorNamespaceSelector: {}
    podMonitorNamespaceSelector: {}
    ruleNamespaceSelector: {}
    enableRemoteWriteReceiver: false
    resources:
      requests: { cpu: 100m, memory: 512Mi }
      limits:   { memory: 1536Mi }
grafana:
  adminUser: admin
  adminPassword: admin
  defaultDashboardsTimezone: browser
  sidecar:
    dashboards:
      enabled: true
      label: grafana_dashboard
      labelValue: "1"
      searchNamespace: ALL
      folderAnnotation: grafana_folder
      provider: { foldersFromFilesStructure: true }
    datasources:
      enabled: true
      defaultDatasourceEnabled: true   # Prometheus como default (uid: prometheus)
  additionalDataSources:
    - name: Tempo
      type: tempo
      uid: tempo
      url: http://tempo.rm-obs.svc:3200
      access: proxy
      jsonData:
        tracesToMetrics: { datasourceUid: prometheus }
        serviceMap: { datasourceUid: prometheus }
        nodeGraph: { enabled: true }
  grafana.ini:
    auth.anonymous: { enabled: true, org_role: Viewer }
prometheus-node-exporter:
  hostRootFsMount: { enabled: false }   # necessário no kind em Docker Desktop
```

Garanta que o datasource Prometheus tenha `uid: prometheus` (chave `grafana.sidecar.datasources.uid` ou equivalente na versão), porque os dashboards da Q03 referenciam esse uid.

### 2. Tempo

- Repo `https://grafana.github.io/helm-charts` (nome `grafana`), chart `grafana/tempo` (monolítico), release **`tempo`**, namespace `rm-obs` → Service `tempo` (3200 HTTP, 4317 OTLP gRPC).

`tempo-values.yaml`:

```yaml
fullnameOverride: tempo
tempo:
  retention: 24h
  receivers:
    otlp:
      protocols:
        grpc: { endpoint: 0.0.0.0:4317 }
        http: { endpoint: 0.0.0.0:4318 }
  metricsGenerator:
    enabled: true
    remoteWriteUrl: http://kps-prometheus.rm-obs.svc:9090/api/v1/write
persistence:
  enabled: false
```

Se habilitar `metricsGenerator`, ligue `prometheus.prometheusSpec.enableRemoteWriteReceiver: true` no kps (e ajuste o item acima); senão desligue o generator. Escolha uma opção e registre.

### 3. OpenTelemetry Collector

- Repo `https://open-telemetry.github.io/opentelemetry-helm-charts` (nome `open-telemetry`), chart `opentelemetry-collector`, release **`otel-collector`**, namespace `rm-obs` → Service `otel-collector` (`fullnameOverride`).

`otel-collector-values.yaml`:

```yaml
fullnameOverride: otel-collector
mode: deployment
replicaCount: 1
image:
  repository: otel/opentelemetry-collector-contrib   # obrigatório nas versões novas do chart
command:
  name: otelcol-contrib
presets:
  kubernetesAttributes: { enabled: true }   # adiciona k8s.pod.name etc.
ports:
  otlp:      { enabled: true, containerPort: 4317, servicePort: 4317, protocol: TCP }
  otlp-http: { enabled: true, containerPort: 4318, servicePort: 4318, protocol: TCP }
  prom-exporter: { enabled: true, containerPort: 8889, servicePort: 8889, protocol: TCP }
  metrics:   { enabled: true, containerPort: 8888, servicePort: 8888, protocol: TCP }
  jaeger-compact: { enabled: false }
  jaeger-thrift:  { enabled: false }
  jaeger-grpc:    { enabled: false }
  zipkin:         { enabled: false }
config:
  receivers:
    otlp:
      protocols:
        grpc: { endpoint: ${env:MY_POD_IP}:4317 }
        http: { endpoint: ${env:MY_POD_IP}:4318 }
  processors:
    memory_limiter: { check_interval: 1s, limit_percentage: 80, spike_limit_percentage: 25 }
    batch: {}
  exporters:
    otlp/tempo:
      endpoint: tempo.rm-obs.svc:4317
      tls: { insecure: true }
    prometheus:
      endpoint: ${env:MY_POD_IP}:8889
      namespace: otel
      resource_to_telemetry_conversion: { enabled: true }
    debug: { verbosity: basic }
  service:
    pipelines:
      traces:  { receivers: [otlp], processors: [memory_limiter, batch], exporters: [otlp/tempo] }
      metrics: { receivers: [otlp], processors: [memory_limiter, batch], exporters: [prometheus] }
      logs:    { receivers: [otlp], processors: [memory_limiter, batch], exporters: [debug] }
resources:
  requests: { cpu: 50m, memory: 128Mi }
  limits:   { memory: 512Mi }
```

Métricas OTLP dos serviços (ex.: do SDK do Temporal) ficam com prefixo `otel_` no Prometheus via o exporter `prometheus` (porta 8889), separadas das métricas `rm_*` que vêm do scrape direto.

### 4. Monitores de infraestrutura (`monitors/*.yaml`, recurso `obs-extras`)

| Arquivo | Kind | Namespace alvo | Selector | Endpoint |
|---|---|---|---|---|
| `redpanda.yaml` | PodMonitor | rm-infra | `app.kubernetes.io/name: redpanda` | port `admin` (9644), path `/public_metrics` |
| `valkey.yaml` | PodMonitor | rm-infra | `app.kubernetes.io/name: valkey` | port `metrics` (9121), `/metrics` |
| `temporal.yaml` | PodMonitor | rm-infra | `app.kubernetes.io/name: temporal` | port `metrics` (9090), `/metrics` |
| `otel-collector.yaml` | ServiceMonitor | rm-obs | `app.kubernetes.io/name: opentelemetry-collector` | ports `prom-exporter` e `metrics` |

Os `PodMonitor` ficam em `rm-obs` com `namespaceSelector.matchNames: [rm-infra]`. Se o nome da porta no pod for outro (charts variam), use `targetPort` numérico.

### 5. Dashboards e regras da Q03 (carregadores)

No `Tiltfile`, para cada `dashboards/**/*.json` existente: gerar um `ConfigMap` em `rm-obs` com label `grafana_dashboard: "1"` e annotation `grafana_folder: ride-matching` (use `local('kubectl create configmap ... --dry-run=client -o yaml')` ou `blob()` com YAML montado em Starlark). Para cada `rules/*.yaml` existente (que a Q03 escreverá como `PrometheusRule`), `k8s_yaml(f)`. Ambos no recurso `obs-extras`. Pastas inexistentes = nada a fazer, sem erro.

### 6. `deploy/observability/Tiltfile`

```python
load('ext://helm_resource', 'helm_resource', 'helm_repo')
load('../kind/lib/Tiltfile', 'deps')

helm_repo('prometheus-community', 'https://prometheus-community.github.io/helm-charts', resource_name='repo-prometheus', labels=['obs'])
helm_repo('grafana', 'https://grafana.github.io/helm-charts', resource_name='repo-grafana', labels=['obs'])
helm_repo('open-telemetry', 'https://open-telemetry.github.io/opentelemetry-helm-charts', resource_name='repo-otel', labels=['obs'])

helm_resource('kps', 'prometheus-community/kube-prometheus-stack', namespace='rm-obs',
              flags=['--version', '<v>', '-f', 'kps-values.yaml', '--wait', '--timeout', '15m'],
              resource_deps=['repo-prometheus'] + deps('namespaces'), labels=['obs'])
helm_resource('tempo', 'grafana/tempo', namespace='rm-obs',
              flags=['--version', '<v>', '-f', 'tempo-values.yaml', '--wait'],
              resource_deps=['repo-grafana'] + deps('namespaces'), labels=['obs'])
helm_resource('otel-collector', 'open-telemetry/opentelemetry-collector', namespace='rm-obs',
              flags=['--version', '<v>', '-f', 'otel-collector-values.yaml', '--wait'],
              resource_deps=['repo-otel', 'tempo'], labels=['obs'])
# Port-forward do Grafana: 3001 -> svc/kps-grafana:80 (ex.: local_resource com serve_cmd ou k8s_resource extra)
# obs-extras: monitors + dashboards + rules, resource_deps=['kps']
```

O requisito é: `http://localhost:3001` abre o Grafana.

## Métricas e logs

- Prometheus deve ter alvos `UP` para: cada serviço Go presente (via PodMonitor da I06), redpanda, valkey, temporal, otel-collector, kubelet/cAdvisor, node-exporter, kube-state-metrics.
- Nomes que a Q03 vai usar dependem desta pilha: `rm_*` (serviços), `container_cpu_usage_seconds_total`, `kube_deployment_status_replicas`, `kube_statefulset_status_replicas` (gateway e simulator são StatefulSets, C20), `kube_horizontalpodautoscaler_status_current_replicas`, métricas `redis_*`, `redpanda_*`.

## Critérios de aceite

- [ ] `tilt up` deixa `kps`, `tempo`, `otel-collector`, `obs-extras` verdes.
- [ ] `http://localhost:3001` (admin/admin) abre o Grafana; datasources Prometheus (uid `prometheus`, default) e Tempo (uid `tempo`) passam em "Save & test".
- [ ] `kubectl -n rm-obs port-forward svc/kps-prometheus 9090` e a página Targets mostra `UP` para redpanda, valkey, temporal e otel-collector (quando os componentes existirem).
- [ ] `kubectl get svc -n rm-obs otel-collector` expõe 4317; de um pod em `rm`, `nc -zv otel-collector.rm-obs.svc 4317` conecta.
- [ ] Trace de ponta a ponta: enviar um span de teste com `telemetrygen` (`kubectl run -n rm tg --rm -it --image=ghcr.io/open-telemetry/opentelemetry-collector-contrib/telemetrygen:latest -- traces --otlp-endpoint otel-collector.rm-obs.svc:4317 --otlp-insecure --traces 5`) e encontrá-lo no Grafana → Explore → Tempo (service `telemetrygen`).
- [ ] Um `PodMonitor` em `rm` (ex.: criado pela I06) é descoberto sem labels extras (seletores nil).
- [ ] Colocar um JSON de dashboard qualquer em `deploy/observability/dashboards/test.json` (localmente) faz o dashboard aparecer na pasta `ride-matching` do Grafana; remover depois.
- [ ] Um `PrometheusRule` de teste em `deploy/observability/rules/` aparece em Prometheus → Rules.

## Como testar

```bash
make up
kubectl -n rm-obs get pods,svc
kubectl -n rm-obs port-forward svc/kps-prometheus 9090 &   # http://localhost:9090/targets
open http://localhost:3001
kubectl run -n rm tg --rm -it --image=ghcr.io/open-telemetry/opentelemetry-collector-contrib/telemetrygen:latest -- \
  traces --otlp-endpoint otel-collector.rm-obs.svc:4317 --otlp-insecure --traces 5
```

## Armadilhas

- **Seletores do Prometheus**: sem os `*SelectorNilUsesHelmValues: false`, o Prometheus só enxerga monitores com a label `release: kps` e ignora os da I06.
- **node-exporter no Docker Desktop/WSL** falha com `hostRootFsMount`; desligue.
- **Imagem do Collector**: versões recentes do chart exigem `image.repository` explícito; o `contrib` é necessário para `prometheus` exporter e `k8sattributes`.
- **`MY_POD_IP`** é injetado pelo chart; usar `0.0.0.0` também funciona, mas gera aviso.
- **Nome do Service do Collector**: sem `fullnameOverride` vira `otel-collector-opentelemetry-collector`, e o default `OTEL_EXPORTER_OTLP_ENDPOINT` quebra.
- **CRDs grandes** do kube-prometheus-stack podem estourar o limite de annotation do `kubectl apply`; `helm_resource` usa `helm install` e evita isso. Não converta para `k8s_yaml(helm(...))`.
- **Memória**: Prometheus + Grafana ~1 GB; mantenha retenção curta.

## Notas do implementador

