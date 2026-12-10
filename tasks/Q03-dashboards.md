---
id: Q03
title: "Dashboards Grafana e alertas"
track: qualidade
status: todo
assignee: ""
depends_on: [I07]
contracts: [config.md, kafka.md, temporal.md, valkey.md]
---

## Contexto

Cada serviço Go expõe métricas `rm_*` com label `service` em `:9090/metrics` (`docs/conventions.md#observabilidade`). A I07 instala kube-prometheus-stack, Tempo e o OTel Collector em `rm-obs` e deixa prontos os **carregadores**:

- todo `deploy/observability/dashboards/**/*.json` vira um ConfigMap em `rm-obs` com label `grafana_dashboard: "1"` e annotation `grafana_folder: ride-matching` (sidecar do Grafana);
- todo `deploy/observability/rules/*.yaml` é aplicado com `k8s_yaml` (deve ser um `PrometheusRule`; o Prometheus seleciona regras de qualquer namespace/label: `ruleSelectorNilUsesHelmValues: false`);
- datasource Prometheus com `uid: prometheus`; Tempo com `uid: tempo`.

Esta tarefa escreve o **conteúdo**: seis dashboards e as regras de alerta, para que os cenários de estudo (contenção, pausa do worker, queda do relay, reinício do Valkey, carga do k6) sejam visíveis no Grafana (`localhost:3001`).

## Objetivo

Abrir o Grafana e, na pasta `ride-matching`, ver em tempo real: fluxo de GPS e lag do Kafka, matching (ofertas, aceites, tempo até atribuir), locks e fence, relay/outbox, gateway e simulador; e ter alertas para lag alto, relay sem líder e pico de fence perdido.

## Escopo

**Dentro**

- 6 dashboards JSON: `overview`, `kafka-lag`, `matching`, `locks-fence`, `gateway`, `simulator`.
- `PrometheusRule` com alertas (lag alto, relay sem líder, dois líderes, pico de fence perdido, outbox atrasada, simulador sem conseguir enviar, processor com mensagens ruins).
- Testes das regras com `promtool test rules` e verificação dos JSON.

**Fora**

- Instalação e carregadores (I07); `ServiceMonitor`/`PodMonitor` dos serviços (I06/I07).
- Criar ou renomear métricas nos serviços. Se um nome não existir na implementação, ajustar o dashboard (não o serviço) e registrar.

## Arquivos

```
deploy/observability/dashboards/
  overview.json
  kafka-lag.json
  matching.json
  locks-fence.json
  gateway.json
  simulator.json
  check.sh                 valida JSON, uid único, datasource, lista de métricas usadas
  metrics.txt              inventário de métricas usadas (gerado/conferido pelo check.sh)
deploy/observability/rules/
  ride-matching.yaml       PrometheusRule (namespace rm-obs)
  tests/ride-matching.test.yaml   testes promtool (fora do glob rules/*.yaml, não é aplicado)
  check.sh                 extrai .spec do PrometheusRule e roda promtool check/test
```

## Especificação

### 1. Convenções dos dashboards

- JSON de dashboard do Grafana 11 (schemaVersion ≥ 39), **sem** `id` (null) e com `uid` fixo `rm-<nome>` (ex.: `rm-overview`), `title` "RM · <Nome>", `tags: ["ride-matching"]`, `refresh: "5s"`, `time: { from: "now-15m", to: "now" }`.
- Datasource sempre `{"type":"prometheus","uid":"prometheus"}` (ou variável `${datasource}` com default `prometheus`); nenhum uid aleatório exportado de outra instância.
- Variáveis: `service` (`label_values(up{namespace="rm"}, service)` — quando aplicável), `pod` (`label_values(..., pod)`), multi + "All".
- Painéis com unidade correta (`s`, `ops`, `short`, `percentunit`), descrição curta em português explicando o que observar, thresholds visuais onde houver alerta correspondente.
- Links entre dashboards (`links` com tag `ride-matching`) e, nos painéis de latência, exemplars/link para o Tempo (`uid: tempo`) quando o histograma tiver exemplars.
- Rate em janelas de `1m` (`$__rate_interval` onde fizer sentido); scrape é 15 s.

### 2. Inventário de métricas

Nomes tirados das tarefas B01–B12 (seção "Métricas e logs" de cada uma, conferidos com a versão alinhada a `docs/contracts/CHANGES.md`) e dos contratos. **Os serviços são implementados em paralelo; os nomes podem mudar na implementação.** Antes de fechar a tarefa, conferir com `curl :9090/metrics` de cada serviço no cluster e reconciliar (`check.sh` lista o que o dashboard usa; comparar com `kubectl -n rm port-forward` + `curl`).

| Serviço | Métricas usadas (fonte) |
|---|---|
| ingest (B01) | `rm_ingest_items_total{result}`, `rm_ingest_rejected_total{reason}`, `rm_ingest_batches_total{code}`, `rm_ingest_batch_size`, `rm_ingest_produce_duration_seconds{result}`, `rm_ingest_request_duration_seconds{code}` |
| processor (B02, B03) | B02: `rm_processor_records_total{result=ok\|bad}`, `rm_processor_bad_messages_total` (`kafka.md`), `rm_processor_batch_duration_seconds`, `rm_processor_batch_records`, `rm_processor_partition_duration_seconds`, `rm_processor_batch_retries_total`, `rm_processor_lag_records{partition}`, `rm_processor_commit_errors_total`, `rm_processor_fetch_errors_total`, `rm_processor_geo_writes_total{key}`, `rm_processor_partitions_assigned`, `rm_processor_rebalances_total{event}`. B03: `rm_processor_trip_items_total{result=applied\|passenger_ignored}`, `rm_processor_trip_results_total{code}`, `rm_processor_trip_init_total{result,phase}`, `rm_processor_trip_state_lost_total`, `rm_processor_updates_total{update,result}` (`result` = `accepted`, `rejected_invalid_state`, `rejected_too_far`, `not_found`, `manual_skip`, `gave_up`), `rm_processor_update_retries_total{update}`, `rm_processor_update_duration_seconds{update}`, `rm_processor_trip_script_duration_seconds` |
| rideapi (B08) | `rm_rideapi_requests_total{route,code}`, `rm_rideapi_request_seconds{route}`, `rm_rideapi_workflow_starts_total{result}`, `rm_rideapi_updates_total{update,result}` (`update` inclui `set-mode`, C11), `rm_rideapi_trip_fallback_total` |
| worker (B05, B06, B07) | `rm_worker_lock_denied_total` (`valkey.md`), `rm_worker_lock_errors_total`, `rm_worker_fence_lost_total`, `rm_worker_fenced_noop_total{activity}`, `rm_worker_offers_total{result}`, `rm_worker_reserve_total{result}`, `rm_worker_activity_idempotent_total{activity}`, `rm_worker_invalid_state_total{activity}`, `rm_worker_candidates`, `rm_ride_matching_seconds{result}`, `rm_worker_pause_active` (gauge: `ReserveDriver` parados no ponto de pausa no pod), `rm_worker_pause_blocked_total` (sem label: só o `ReserveDriver` pausa, C05), `rm_rides_finished_total{status}`, `rm_ride_fare_cents`, `rm_payments_captured_total`, `rm_worker_ready`, `rm_worker_debug_pause_total` |
| relay (B09) | `rm_relay_is_leader`, `rm_relay_leader_changes_total{transition}`, `rm_relay_published_total{type}`, `rm_relay_errors_total{stage}`, `rm_relay_pending_rows`, `rm_relay_oldest_pending_seconds`, `rm_relay_batch_size`, `rm_relay_publish_duration_seconds` |
| gateway (B10) | `rm_gateway_connections`, `rm_gateway_connections_total`, `rm_gateway_messages_sent_total{t}`, `rm_gateway_client_messages_total{t,result}`, `rm_gateway_dropped_total{kind}`, `rm_gateway_slow_client_closes_total{reason}`, `rm_gateway_ride_events_total{result}`, `rm_gateway_location_records_total`, `rm_gateway_bad_messages_total{topic}`, `rm_gateway_entities`, `rm_gateway_push_duration_seconds`, `rm_gateway_push_items` |
| simulator (B11, B12) | `rm_sim_tick_seconds`, `rm_sim_entities{kind,state}`, `rm_sim_ingest_errors_total{reason}`, `rm_sim_osrm_seconds{endpoint,result}`, `rm_sim_ingest_items_total{result}`, `rm_sim_tick_overruns_total`, `rm_sim_paused`, `rm_sim_ride_events_total{type,result}`, `rm_sim_rides_tracked{phase}`, `rm_sim_ride_conflicts_total`, `rm_sim_recovered_rides{phase}`, `rm_sim_recovery_seconds`, `rm_sim_follow_lookup_errors_total` |
| todos os serviços HTTP (F01, `httpx`) | `rm_http_requests_total{route,method,code}`, `rm_http_request_duration_seconds{route,method}`, `rm_http_inflight_requests` (alternativa genérica às métricas por serviço) |
| Redpanda (I02) | `redpanda_kafka_consumer_group_lag_sum{redpanda_group}` e `redpanda_kafka_consumer_group_lag_max{redpanda_group}` (exigem as métricas de consumer group habilitadas no Redpanda; nome exato depende da versão — conferir em `/public_metrics`) |
| KEDA / k8s | `kube_deployment_status_replicas{namespace="rm"}`, `kube_horizontalpodautoscaler_status_desired_replicas`, `keda_scaler_metrics_value` |

Todas as métricas `rm_*` têm o label `service`; dashboards agregam por `service` e/ou `pod`.

### 3. Dashboards (painéis e PromQL)

**3.1 `overview.json` — RM · Visão geral**

| Painel | Tipo | PromQL |
|---|---|---|
| Serviços de pé | stat por serviço | `sum by (service) (up{namespace="rm"})` |
| Réplicas | time series | `sum by (deployment) (kube_deployment_status_replicas{namespace="rm"})` e `kube_statefulset_status_replicas{namespace="rm"}` |
| Itens GPS/s aceitos | time series | `sum(rate(rm_ingest_items_total{result="accepted"}[1m]))` |
| Itens rejeitados/s por motivo | time series | `sum by (reason) (rate(rm_ingest_rejected_total[1m]))` |
| Lag do processor | time series | `sum(redpanda_kafka_consumer_group_lag_sum{redpanda_group="processor"})` e, alternativa, `sum(rm_processor_lag_records)` |
| Corridas terminadas/min por status | time series empilhado | `sum by (status) (increase(rm_rides_finished_total[1m]))` |
| Tempo até atribuir p50/p95 | time series | `histogram_quantile(0.95, sum by (le) (rate(rm_ride_matching_seconds_bucket{result="assigned"}[5m])))` |
| Fence perdido (5 min) | stat | `sum(increase(rm_worker_fence_lost_total[5m]))` |
| Líder do relay | stat | `sum(rm_relay_is_leader)` (verde = 1, vermelho ≠ 1) |
| Outbox pendente | stat | `max(rm_relay_pending_rows)` e `max(rm_relay_oldest_pending_seconds)` |
| Conexões WS | stat | `sum(rm_gateway_connections)` |
| Ride API: req/s e 5xx | time series | `sum by (code) (rate(rm_rideapi_requests_total[1m]))` |

**3.2 `kafka-lag.json` — RM · Kafka e Processor**

- Lag por consumer group: `sum by (redpanda_group) (redpanda_kafka_consumer_group_lag_sum)` (grupos `processor`, `gateway-*`).
- Lag do `processor` por partição (do próprio serviço): `max by (partition) (rm_processor_lag_records)`.
- Réplicas do processor vs. desejadas pelo KEDA: `kube_deployment_status_replicas{namespace="rm",deployment="processor"}`, `kube_horizontalpodautoscaler_status_desired_replicas{horizontalpodautoscaler="keda-hpa-processor"}`.
- Partições por pod: `rm_processor_partitions_assigned` por `pod`; rebalances: `sum by (event) (increase(rm_processor_rebalances_total[5m]))`.
- Throughput: `sum(rate(rm_processor_records_total{result="ok"}[1m]))` vs. `sum(rate(rm_ingest_items_total{result="accepted"}[1m]))` (as duas linhas devem se sobrepor em regime).
- Duração do lote p95: `histogram_quantile(0.95, sum by (le) (rate(rm_processor_batch_duration_seconds_bucket[5m])))`.
- Mensagens ruins: `sum(rate(rm_processor_bad_messages_total[5m]))`.
- Ingest: produce p95 `histogram_quantile(0.95, sum by (le) (rate(rm_ingest_produce_duration_seconds_bucket[5m])))`, lotes por código `sum by (code) (rate(rm_ingest_batches_total[1m]))` (503 = Kafka indisponível).
- Geofence/Updates: `sum by (update, result) (rate(rm_processor_updates_total[5m]))` (`manual_skip` = corrida em modo manual), retries `sum by (update) (rate(rm_processor_update_retries_total[5m]))`, `sum by (code) (rate(rm_processor_trip_results_total[5m]))`, `increase(rm_processor_trip_state_lost_total[15m])` (sobe depois de `make chaos-valkey`).

**3.3 `matching.json` — RM · Matching e corridas**

- Pedidos/s: `sum(rate(rm_rideapi_workflow_starts_total[1m])) by (result)`.
- Ofertas por resultado: `sum by (result) (rate(rm_worker_offers_total[1m]))` (`offered`, `accepted`, `rejected`, `expired`, `lost`; um `lost` também gera `expired`, pois o workflow chama `ExpireOffer`, C04).
- Taxa de aceite: `sum(rate(rm_worker_offers_total{result="accepted"}[5m])) / sum(rate(rm_worker_offers_total{result="offered"}[5m]))`.
- Reservas: `sum by (result) (rate(rm_worker_reserve_total[1m]))`.
- Candidatos por busca p50/p95: `histogram_quantile(0.5|0.95, sum by (le) (rate(rm_worker_candidates_bucket[5m])))`.
- Tempo até atribuir / até `NO_DRIVER`: heatmap `sum by (le) (rate(rm_ride_matching_seconds_bucket{result="assigned"}[1m]))`; quantis por `result`.
- Updates da Ride API: `sum by (update, result) (rate(rm_rideapi_updates_total[1m]))` (`rejected` = 409 do validator).
- Latência da Ride API p95 por rota: `histogram_quantile(0.95, sum by (le, route) (rate(rm_rideapi_request_seconds_bucket[5m])))`.
- Corridas terminadas por status, tarifa média `sum(rate(rm_ride_fare_cents_sum[15m])) / sum(rate(rm_ride_fare_cents_count[15m]))`, pagamentos `sum(increase(rm_payments_captured_total[15m]))`.
- Fallback de distância (modo manual sem `trip:*`): `sum(increase(rm_rideapi_trip_fallback_total[15m]))`.
- Activities idempotentes/estado inválido: `sum by (activity) (rate(rm_worker_activity_idempotent_total[5m]))`, `sum by (activity) (rate(rm_worker_invalid_state_total[5m]))`.

**3.4 `locks-fence.json` — RM · Locks, fence e outbox**

Feito para acompanhar "Dois pedidos no mesmo ponto" e "Pausar reservas 35 s" (W03 4.4, Q01 6.5; pausa global do `ReserveDriver`, CHANGES.md C05).

- Lock negado/s: `sum(rate(rm_worker_lock_denied_total[1m]))`; erros de lock (Valkey fora, fail-open): `sum(rate(rm_worker_lock_errors_total[1m]))`.
- Fence perdido (contador e taxa): `sum(increase(rm_worker_fence_lost_total[1m]))`.
- Escritas condicionadas sem efeito por activity: `sum by (activity) (increase(rm_worker_fenced_noop_total[1m]))`.
- Pausa: `ReserveDriver` parados agora `sum by (pod) (rm_worker_pause_active)` (anotação de região quando a soma > 0; a pausa é global, então todos os pods com reservas em curso param juntos) e reservas que pararam `sum(increase(rm_worker_pause_blocked_total[1m]))`.
- Reservas por resultado `sum by (result) (increase(rm_worker_reserve_total[1m]))`: na demonstração da pausa, um `taken` ao fim (a escrita atrasada recebe `ErrDriverTaken`) e `lock_denied` enquanto o lock da primeira corrida vale.
- Relay: `rm_relay_is_leader` por `pod` (state timeline), `sum by (transition) (increase(rm_relay_leader_changes_total[5m]))`, `max(rm_relay_pending_rows)`, `max(rm_relay_oldest_pending_seconds)`, publicados/s por tipo `sum by (type) (rate(rm_relay_published_total[1m]))`, erros por etapa `sum by (stage) (rate(rm_relay_errors_total[1m]))`, p95 de publicação.
- Duplicatas vistas pelos consumidores: `sum(rate(rm_gateway_ride_events_total{result="duplicate"}[5m]))` e `sum(rate(rm_sim_ride_events_total{result="duplicate"}[5m]))` (sobem depois de `make chaos-relay`).
- Conflitos no simulador (deveria ser 0): `sum(increase(rm_sim_ride_conflicts_total[15m]))`.

**3.5 `gateway.json` — RM · Gateway**

- Conexões por pod: `rm_gateway_connections`; novas conexões/min `sum(increase(rm_gateway_connections_total[1m]))`.
- Mensagens enviadas/s por tipo: `sum by (t) (rate(rm_gateway_messages_sent_total[1m]))`.
- Eventos de corrida por resultado: `sum by (result) (rate(rm_gateway_ride_events_total[1m]))` (`forwarded`, `duplicate`, `stale`, `dlq`).
- Posições consumidas/s: `sum by (pod) (rate(rm_gateway_location_records_total[1m]))`; entidades no store: `rm_gateway_entities`.
- Push: p95 `histogram_quantile(0.95, sum by (le) (rate(rm_gateway_push_duration_seconds_bucket[5m])))`, itens por mensagem p95.
- Clientes lentos: `sum by (kind) (rate(rm_gateway_dropped_total[5m]))`, `sum by (reason) (increase(rm_gateway_slow_client_closes_total[15m]))`.
- Lag dos groups `gateway-*`: `sum by (redpanda_group) (redpanda_kafka_consumer_group_lag_sum{redpanda_group=~"gateway-.*"})`.
- Mensagens ruins: `sum by (topic) (rate(rm_gateway_bad_messages_total[5m]))`.

**3.6 `simulator.json` — RM · Simulador**

- Entidades por estado (empilhado): `sum by (kind, state) (rm_sim_entities)`; por pod em tabela.
- Pausado: `max(rm_sim_paused)`.
- Tick p50/p95/max: `histogram_quantile(0.95, sum by (le) (rate(rm_sim_tick_seconds_bucket[5m])))` com linha de referência em 2 s; overruns `sum by (pod) (increase(rm_sim_tick_overruns_total[5m]))`.
- Envio ao Ingest: itens/s por resultado `sum by (result) (rate(rm_sim_ingest_items_total[1m]))`; erros por motivo `sum by (reason) (rate(rm_sim_ingest_errors_total[1m]))`.
- OSRM p95 por endpoint e taxa de erro: `histogram_quantile(0.95, sum by (le, endpoint) (rate(rm_sim_osrm_seconds_bucket[5m])))`, `sum by (endpoint) (rate(rm_sim_osrm_seconds_count{result="error"}[5m]))`.
- Corridas acompanhadas por fase: `sum by (phase) (rm_sim_rides_tracked)`; eventos por tipo/resultado `sum by (type, result) (rate(rm_sim_ride_events_total[5m]))`; recuperadas no último boot `sum by (phase) (rm_sim_recovered_rides)`.

### 4. Alertas (`rules/ride-matching.yaml`)

```yaml
apiVersion: monitoring.coreos.com/v1
kind: PrometheusRule
metadata:
  name: ride-matching
  namespace: rm-obs
  labels: { app.kubernetes.io/part-of: ride-matching }
spec:
  groups:
    - name: ride-matching.kafka
      rules: [...]
    - name: ride-matching.relay
      rules: [...]
    - name: ride-matching.matching
      rules: [...]
    - name: ride-matching.simulator
      rules: [...]
```

| Alerta | Expressão | `for` | Severidade | Resumo |
|---|---|---|---|---|
| `RmProcessorLagHigh` | `sum(redpanda_kafka_consumer_group_lag_sum{redpanda_group="processor"}) > 5000` (alternativa se a métrica do Redpanda não existir: `sum(rm_processor_lag_records) > 5000`) | `2m` | warning | Processor atrasado: geofence e GEO desatualizados |
| `RmProcessorLagCritical` | mesma expressão `> 50000` | `5m` | critical | Processor não acompanha a ingestão |
| `RmGatewayLagHigh` | `max by (redpanda_group) (redpanda_kafka_consumer_group_lag_sum{redpanda_group=~"gateway-.*"}) > 2000` | `2m` | warning | Gateway atrasado (painel vê posições velhas) |
| `RmRelayNoLeader` | `sum(rm_relay_is_leader) < 1` **ou** `absent(rm_relay_is_leader)` | `30s` | critical | Nenhum relay publicando: eventos parados na outbox |
| `RmRelayTwoLeaders` | `sum(rm_relay_is_leader) > 1` | `0m` | critical | Dois líderes (não deveria ser possível; ADR-04) |
| `RmOutboxStuck` | `max(rm_relay_oldest_pending_seconds) > 30` | `1m` | warning | Evento pendente há mais de 30 s |
| `RmFenceLostSpike` | `sum(increase(rm_worker_fence_lost_total[5m])) > 5` | `0m` | warning | Muitas confirmações perdidas por fence (disputa ou worker lento) |
| `RmSimConflicts` | `sum(increase(rm_sim_ride_conflicts_total[10m])) > 0` | `0m` | critical | Carro recebeu duas corridas ativas (possível double-match) |
| `RmSimIngestFailing` | `sum(rate(rm_sim_ingest_errors_total[1m])) > 0` | `2m` | warning | Simulador não consegue enviar ao Ingest |
| `RmProcessorBadMessages` | `sum(rate(rm_processor_bad_messages_total[5m])) > 0` | `5m` | warning | Mensagens inválidas em `locations` |

Cada regra com `labels: { severity, service }` e `annotations: { summary, description, dashboard: "/d/rm-<nome>" }` em português.

### 5. Testes e verificação

- `rules/check.sh`: extrai `.spec` do `PrometheusRule` (`yq '.spec'`) para um arquivo temporário, roda `promtool check rules` e `promtool test rules tests/ride-matching.test.yaml` (o teste referencia o arquivo extraído). Pode rodar com `docker run --rm -v ... prom/prometheus --entrypoint promtool` se o `promtool` não estiver instalado.
- `tests/ride-matching.test.yaml` cobre, com `input_series`:
  - `RmRelayNoLeader` dispara com `rm_relay_is_leader` = 0 nos dois pods por 1 min e **não** dispara com um pod em 1;
  - `RmRelayTwoLeaders` dispara com os dois em 1;
  - `RmProcessorLagHigh` dispara com lag 6000 por 3 min e não dispara com 6000 por 1 min;
  - `RmFenceLostSpike` dispara com 6 incrementos em 5 min e não com 3.
- `dashboards/check.sh`: para cada JSON, `jq empty` (JSON válido), `uid` começa com `rm-` e é único, nenhum `datasource.uid` diferente de `prometheus`/`${datasource}`/`tempo`, `id` nulo; extrai todos os `rm_[a-z0-9_]+` das expressões e grava/compara com `metrics.txt` (ordenado).

## Métricas e logs

Não se aplica (esta tarefa consome métricas). `metrics.txt` é o inventário que deve ser reconciliado com os serviços.

## Critérios de aceite

- [ ] Seis dashboards com os painéis da §3, uid `rm-*`, datasource `prometheus`, aparecendo na pasta `ride-matching` do Grafana após `tilt up` (carregador da I07).
- [ ] `PrometheusRule` aplicado e visível em `Prometheus → Alerts` com os alertas da §4.
- [ ] `rules/check.sh` passa (`promtool check rules` + `promtool test rules` com os casos da §5).
- [ ] `dashboards/check.sh` passa e `metrics.txt` está atualizado.
- [ ] Reconciliação feita: cada métrica de `metrics.txt` existe em pelo menos um `/metrics` do cluster (listar divergências e o ajuste em "Notas do implementador").
- [ ] Demonstração: `make chaos-relay` mostra a troca de líder em `locks-fence`; `k6 run loadtest/ingest.js` (Q02) mostra lag subir e cair em `kafka-lag`; "Pausar reservas 35 s" (W03) mostra a pausa (`rm_worker_pause_active`) e a reserva atrasada como `rm_worker_reserve_total{result="taken"}`.
- [ ] Nenhum painel com "No data" no cluster em M4 com o simulador rodando (exceto contadores de eventos raros, que mostram 0).

## Como testar

```bash
deploy/observability/rules/check.sh
deploy/observability/dashboards/check.sh
make up    # ou tilt up; abrir http://localhost:3001 (admin/admin), pasta ride-matching
kubectl -n rm-obs get prometheusrules ride-matching
kubectl -n rm-obs port-forward svc/kps-prometheus 9091:9090   # nome do Service conforme a I07
# Prometheus → Status → Rules / Alerts
```

## Armadilhas

- **Nomes divergentes**: as métricas vieram das especificações, não do código. Um painel vazio geralmente é nome errado ou label ausente; confira no `/metrics` antes de mudar a query.
- **Métrica de lag do Redpanda**: as métricas de consumer group podem precisar ser habilitadas (configuração de cluster do Redpanda, I02) e o nome varia entre versões. Mantenha a alternativa `rm_processor_lag_records` no painel e na regra.
- **`rm_processor_lag_records` some com 0 réplicas**: se o processor cair, o gauge desaparece e o alerta baseado nele não dispara; por isso o principal é o do Redpanda, e vale um `absent()` complementar.
- **`absent()` e múltiplos pods**: `sum(rm_relay_is_leader) < 1` não dispara se não houver série nenhuma; combine com `absent(rm_relay_is_leader)`.
- **uid/id exportados**: exportar um dashboard da UI traz `id` numérico e uids de datasource da instância; limpe antes de commitar (o `check.sh` pega).
- **Histogramas**: `histogram_quantile` precisa de `sum by (le)`; esquecer o `le` dá séries vazias.
- **Glob do carregador**: a I07 aplica `rules/*.yaml` (só o nível de cima). Os testes do promtool ficam em `rules/tests/` para não serem aplicados como manifesto.

## Notas do implementador

