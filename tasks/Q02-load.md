---
id: Q02
title: "Testes de carga com k6"
track: qualidade
status: todo
assignee: ""
depends_on: [B01, B08]
contracts: [http-api.md, events.md, config.md, kafka.md]
---

## Contexto

O projeto promete "escalabilidade de verdade": HPA no Ingest e na Ride API, KEDA no Processor (lag) e no Worker (backlog). Isso só se vê com carga. Esta tarefa cria scripts **k6** para dois caminhos:

1. **Ingestão de GPS** (`POST /v1/locations`, B01) com lotes de 500 itens — exercita Ingest → `locations` → Processor e o escalonamento por lag.
2. **Pedidos de corrida** (`POST /v1/rides`, B08) com aceite automatizado pela API — exercita Temporal, Worker, locks, fence e outbox.

Os scripts rodam do notebook contra os port-forwards do Tilt (rápido de usar, mas o port-forward é gargalo) ou dentro do cluster como Job (números reais).

## Objetivo

`k6 run loadtest/ingest.js` e `k6 run loadtest/rides.js` produzem resultados com thresholds que passam num notebook com o cluster de pé, e a documentação na própria tarefa diz o que observar no Grafana enquanto rodam.

## Escopo

**Dentro**

- `loadtest/ingest.js`, `loadtest/rides.js`, biblioteca comum em `loadtest/lib/`.
- Geração de itens válidos (`events.md`) sem interferir com o simulador e o matching.
- Aceite automatizado de ofertas via API (snapshot + token de motorista).
- Thresholds, métricas customizadas, perfis (`smoke`, `load`, `stress`).
- Execução local (port-forward) e no cluster (Job + ConfigMap em `loadtest/k8s/`).

**Fora**

- Dashboards (Q03). Ajuste de HPA/KEDA (I06/I08) — apenas reportar o que se observou.

## Arquivos

```
loadtest/
  ingest.js
  rides.js
  lib/config.js        leitura de __ENV com defaults
  lib/geo.js           bbox do Rio, hotspots, ponto aleatório
  lib/auth.js          POST /v1/dev/token e cache de tokens
  lib/items.js         geração de LocationItem
  k8s/job.yaml         Job do k6 (imagem grafana/k6) montando os scripts por ConfigMap
  k8s/kustomization.yaml  configMapGenerator com ingest.js, rides.js e lib/*
```

(Opcional e mínimo: alvos `load-ingest` e `load-rides` no `Makefile` da raiz.)

## Especificação

### 1. Configuração comum (`lib/config.js`)

| `__ENV` | Default | Uso |
|---|---|---|
| `INGEST_URL` | `http://localhost:18081` | Ingest |
| `RIDEAPI_URL` | `http://localhost:18082` | Ride API |
| `PROFILE` | `smoke` | `smoke` / `load` / `stress` |
| `BATCH` | `500` | itens por lote (≤ `INGEST_MAX_BATCH`) |
| `ENTITY_BASE` | `100000` | primeiro id sintético |
| `ENTITIES` | `20000` | quantidade de entidades sintéticas |
| `SIM_DRIVERS` | `500` | ids reais dos carros (para aceite) |
| `SIM_PASSENGERS` | `200` | ids reais dos passageiros |
| `RIDE_FLOW` | `cancel` | `cancel` (cancela após `ASSIGNED`) ou `full` (deixa completar) |
| `TIME_WARP` | `1` | mesmo valor do cluster; usado em `sim_ts_ms` e nos thresholds |
| `SIM_EPOCH_MS` | `1767225600000` | época do relógio simulado (`config.md`, CHANGES.md C23) |

### 2. `ingest.js`

- **Entidades sintéticas**: `driver:<ENTITY_BASE + i>` e `passenger:<ENTITY_BASE + i>`. Ids acima do seed (2000/1000) não existem em `drivers`, então o `FindCandidates` os descarta pelo filtro de status no Postgres e o simulador não é afetado. Nunca usar ids 1..2000.
- Cada VU é dono de uma faixa disjunta de entidades (`ENTITIES / VUs`), o que mantém `seq` crescente por entidade sem coordenação: `seq = Date.now() * 1000 + contador local` (sempre crescente para a mesma entidade dentro do VU).
- Item (`events.md`): `entity_id`, `kind`, `seq`, `lat`/`lng` dentro da bbox (perto de um hotspot, com pequeno deslocamento a cada envio para simular movimento), `speed_kmh` 0–60, `heading` 0–360, `sim_ts_ms = SIM_EPOCH_MS + (Date.now() − SIM_EPOCH_MS) × TIME_WARP` (fórmula do contrato, C23), `sent_at_ms = Date.now()`; **sem** `ride_id`/`phase` (não queremos acionar o caminho de corrida do Processor).
- Requisição: `POST {INGEST_URL}/v1/locations` com `{"items":[...BATCH]}`; checks: status 200, `accepted == BATCH`, `rejected.length == 0`. Tag `name: ingest_batch`.
- Cenário `constant-arrival-rate` (lotes/s):

| Perfil | Lotes/s | Itens/s | Duração | VUs pré-alocados |
|---|---|---|---|---|
| `smoke` | 2 | 1 000 | 1 min | 5 |
| `load` | 20 | 10 000 | 10 min | 50 |
| `stress` | `ramping-arrival-rate` 10 → 100 em 10 min | até 50 000 | 12 min | 200 |

- Métricas customizadas: `items_accepted` (Counter), `items_rejected` (Counter), `batch_503` (Counter — `kafka_unavailable`), `batch_413` (Counter — `batch_too_large`/`body_too_large`, não deve ocorrer com `BATCH ≤ INGEST_MAX_BATCH`).
- Thresholds (`load`):
  - `http_req_failed{name:ingest_batch} < 0.01`
  - `http_req_duration{name:ingest_batch}`: `p(95) < 300`, `p(99) < 800` (ms)
  - `items_rejected` count `< 1`
  - `checks > 0.99`
- `stress` não tem thresholds de latência (objetivo é achar o joelho); registrar o lote/s em que p95 passa de 1 s.

### 3. `rides.js`

Dois cenários simultâneos:

- **`requesters`** (`ramping-arrival-rate`): cada iteração
  1. escolhe `passenger_id` aleatório em 1..`SIM_PASSENGERS` (podem repetir; pedidos do mesmo passageiro são permitidos pela API) e `pickup` aleatório perto de um hotspot (raio 1,5 km), `dest` a 1–4 km;
  2. `POST /v1/rides` com token `ops` e `Idempotency-Key = uuidv4()` (`k6/crypto` ou `https://jslib.k6.io/k6-utils/1.4.0/index.js`); check `201`. VUs do k6 não compartilham memória, então o `requester` não passa o `ride_id` adiante: o `acceptor` descobre as corridas pelo snapshot e mede os tempos a partir do `created_at` da `RideView`.
  3. Tag `name: create_ride`.
- **`acceptor`** (1 VU, `constant-vus`, loop a cada 250 ms):
  1. `GET /v1/rides?status=active` com token `ops`;
  2. para cada `OfferView` pendente (`id = <ride_id>:<seq>`, C01) cujo `id` ainda não foi respondido por este VU: obter token do `driver_id` (cache por `driver_id`, `POST /v1/dev/token {"role":"driver","id":N}`), `POST /v1/offers/{encodeURIComponent(id)}/accept`; check `200` **ou** `409 offer_not_current` / `offer_lost` (contados separadamente); tag `name: accept`;
  3. `RIDE_FLOW=cancel`: para corridas `ASSIGNED`, `POST /v1/rides/{id}/cancel {"reason":"k6"}` (libera o motorista para o próximo pedido; mede throughput de matching sem esgotar a frota). `RIDE_FLOW=full`: corridas `ARRIVED` recebem `POST /start`, e o resto o simulador completa.
  4. Métricas: `time_to_offer` (Trend: primeira vez que a oferta aparece − `created_at`; a corrida fica `REQUESTED` até a primeira oferta e então vira `MATCHING`, C10), `time_to_assigned` (Trend: `ASSIGNED` visto − `created_at`), `rides_no_driver` (Counter: `NO_DRIVER` não aparece no snapshot de ativas, então contar corridas que somem do snapshot sem terem sido vistas `ASSIGNED` e confirmar com `GET /v1/rides/{id}`), `accept_conflicts` (Counter por código: `offer_not_current`, `offer_lost`), `dependency_unavailable` (Counter de `503 dependency_unavailable` em qualquer rota, C19).

Perfis:

| Perfil | Pedidos/s | Duração | Frota (`active_drivers`) |
|---|---|---|---|
| `smoke` | 0,2 | 2 min | 500 |
| `load` | 1 → 3 | 10 min | 500 |
| `stress` | 1 → 10 | 10 min | 500 |

Thresholds (`load`):

- `http_req_duration{name:create_ride}`: `p(95) < 500`
- `http_req_duration{name:accept}`: `p(95) < 1500` (o Update espera o `ConfirmRide`)
- `http_req_failed{name:create_ride} < 0.01`
- `time_to_assigned`: `p(95) < 5000` com `TIME_WARP=1` (escala com o timeout da oferta, o intervalo do acceptor e o `RoundBackoff` de 3 s / `TIME_WARP` quando uma rodada não tem candidatos, C09)
- `checks > 0.98`

`setup()`: obtém o token `ops` (`POST /v1/dev/token` → 404 = `DEV_MODE` desligado: abortar), confere `GET /v1/rides?status=active` (aborta em `401 unauthorized`/`403 forbidden`).
`teardown()`: cancela corridas ainda ativas criadas pelo teste (identificadas por `passenger_id`/janela de tempo; aceitável cancelar todas as ativas se o ambiente for só de teste — documentar no topo do script).

### 4. Execução

Local (port-forwards do Tilt):

```bash
k6 run -e PROFILE=smoke loadtest/ingest.js
k6 run -e PROFILE=load  loadtest/ingest.js
k6 run -e PROFILE=load  loadtest/rides.js
# sem k6 instalado
docker run --rm -i -v "$PWD/loadtest:/scripts" grafana/k6 run -e INGEST_URL=http://host.docker.internal:18081 /scripts/ingest.js
```

No cluster (recomendado para `load`/`stress`; evita o gargalo do `kubectl port-forward`):

```bash
kubectl -n rm apply -k loadtest/k8s
kubectl -n rm logs -f job/k6
kubectl -n rm delete -k loadtest/k8s
```

O Job usa `INGEST_URL=http://ingest.rm.svc:8080`, `RIDEAPI_URL=http://rideapi.rm.svc:8080`, `PROFILE` e o script por variável (`SCRIPT=ingest.js`), com `resources.limits.cpu: 2`.

Opcional: enviar métricas do k6 ao Prometheus com `-o experimental-prometheus-rw` e `K6_PROMETHEUS_RW_SERVER_URL` (exige remote-write receiver habilitado pela I07).

### 5. Metas de referência (notebook, 8 núcleos / 16–32 GB, kind)

| Caminho | Meta | Observar |
|---|---|---|
| Ingest via port-forward | ≥ 5 000 itens/s com p95 < 300 ms | o port-forward costuma limitar antes do Ingest |
| Ingest no cluster | ≥ 10 000 itens/s sustentados (perfil `load`); joelho entre 20 000 e 50 000 | HPA do Ingest subindo por CPU; lag do grupo `processor` subindo e KEDA escalando o Processor (`lagThreshold 1000`) até 12; lag volta a ~0 em < 1 min após a carga |
| Pedidos de corrida | 3 pedidos/s sustentados com 500 carros, `time_to_assigned` p95 < 5 s | KEDA do worker pelo backlog da task queue (alvo 20, máx. 6, `config.md`); `rm_worker_lock_denied_total`, `rm_worker_reserve_total{result}` e `rm_worker_fence_lost_total`; `rm_relay_pending_rows` perto de 0 |

Os números reais vão em "Notas do implementador" (máquina, perfil, resultado, gargalo observado).

## Métricas e logs

Métricas k6 customizadas: `items_accepted`, `items_rejected`, `batch_503`, `batch_413`, `time_to_offer`, `time_to_assigned`, `rides_no_driver`, `accept_conflicts{code}`, `dependency_unavailable`. Resumo final com `handleSummary` gravando `loadtest/out/<script>-<perfil>.json` (pasta ignorada pelo git).

## Critérios de aceite

- [ ] `ingest.js` com perfis `smoke`/`load`/`stress`, entidades sintéticas fora da faixa do seed, `seq` crescente por entidade, checks e thresholds da §2.
- [ ] `rides.js` com `requesters` + `acceptor`, aceite com token do motorista da oferta, `RIDE_FLOW` `cancel`/`full`, métricas e thresholds da §3.
- [ ] `setup`/`teardown` deixam o ambiente sem corridas ativas criadas pelo teste.
- [ ] `loadtest/k8s` aplica um Job funcional no namespace `rm`.
- [ ] `smoke` dos dois scripts passa contra o cluster (registrar saída resumida nas notas).
- [ ] `load` do ingest executado no cluster com o resultado e as observações de HPA/KEDA anotados.
- [ ] Durante `ingest.js`, nenhum carro sintético aparece como candidato (verificar: nenhuma `DriverOffered` com `driver_id >= ENTITY_BASE`).

## Como testar

```bash
k6 run -e PROFILE=smoke loadtest/ingest.js
k6 run -e PROFILE=smoke loadtest/rides.js
k6 inspect loadtest/ingest.js     # valida sintaxe/opções
```

## Armadilhas

- **Ids reais nos itens sintéticos**: mover `driver:42` no GEO pelo k6 bagunça o matching e a geofence das corridas reais. Use ids ≥ `ENTITY_BASE`.
- **`seq` compartilhado entre VUs**: duas VUs enviando a mesma entidade quebram a ordem; faixas disjuntas por VU.
- **Itens fora da bbox**: o Ingest rejeita (`outside_area`); o threshold de rejeitados pega.
- **Port-forward como gargalo**: números baixos no notebook podem ser do `kubectl port-forward`, não do serviço. Compare com o Job no cluster.
- **Acceptor lento**: com 1 VU e muitos pedidos, ofertas expiram antes do aceite e o teste mede o acceptor. Acompanhe `accept_conflicts{code="offer_not_current"}`; se crescer, aumente a frequência ou use 2 VUs com partição por `driver_id % 2`.
- **Frota esgotada**: no `RIDE_FLOW=full` os carros ficam ocupados por minutos; com 3 pedidos/s a frota de 500 acaba. Use `cancel` para medir matching.
- **`TIME_WARP`**: com `TIME_WARP=10` a oferta dura 1 s; o acceptor a 250 ms ainda pega a maioria, mas ajuste thresholds. Passe o mesmo `TIME_WARP` do cluster ao k6 para `sim_ts_ms` seguir a fórmula do contrato.
- **Pausa de debug ativa** (W03/Q01): congela todas as reservas do cluster por até 60 s (C05); não rode carga junto.

## Notas do implementador

