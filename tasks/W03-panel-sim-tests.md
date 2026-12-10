---
id: W03
title: "Painel: controles do simulador e aba de testes"
track: web
status: todo
assignee: ""
depends_on: [W01]
contracts: [http-api.md, temporal.md, events.md, config.md, database.md]
---

## Contexto

O projeto existe para estudar contenção e falhas: dois pedidos disputando o mesmo carro, aceite duplicado, aceite no limite do timer, reserva congelada pela pausa de debug com lock expirado, Valkey reiniciando. Esta tarefa dá ao painel duas abas para provocar e observar isso:

- **Simulador**: lê e altera `SimConfig` (`GET/PUT /v1/sim/config`) e mostra `GET /v1/sim/stats` de cada pod.
- **Testes**: cenários de um clique que chamam a mesma API do painel (Ride API, simulador, admin do worker), registram uma linha do tempo dos eventos e dão um veredito sobre o invariante "nenhum motorista em duas corridas", além de mostrar os comandos `make chaos-*` (definidos pela Q01, CHANGES.md C26).

Base: W01 (store, cliente WS, `rideApi`, `getToken`, `internalFetch`, contexto do mapa). Os cenários que aceitam ofertas reutilizam a lógica de aceite — mas os arquivos de W02 não são compartilhados: esta tarefa tem suas próprias server functions.

Marco: M5 (Qualidade).

## Objetivo

Ajustar a simulação ao vivo e rodar, pelo painel, os quatro cenários de contenção com resultado verificável na tela, sem precisar de terminal (exceto os comandos de caos, exibidos para copiar).

## Escopo

**Dentro**

- Formulário de `SimConfig` com validação e envio parcial; atalhos (Pausar/Retomar, "Poucos carros").
- Painel de stats por pod (poll).
- Motor de cenários (passos, log, timeout, cancelamento, veredito) e os cenários: "Dois pedidos no mesmo ponto", "Aceitar duas vezes", "Aceitar no segundo 9,9", "Pausar reservas 35 s" (pausa de debug global, C05).
- Verificador contínuo de invariantes no estado do painel.
- Cartões com `make chaos-valkey`, `make chaos-worker`, `make chaos-relay` (copiar, o que esperar).
- Server functions próprias: `getSimConfig`, `putSimConfig`, `getSimStats`, `pauseWorker`, `scenarioRequestRide`, `scenarioAccept`, `scenarioCancel`.

**Fora**

- Executar comandos `make`/`kubectl` a partir do painel (só exibir).
- Corridas manuais e ofertas (W02).

## Arquivos

- `web/panel/src/features/sim/**` (substitui o stub da W01). Sugestão:
  - `index.tsx` — exporta `SimTab`, `TestsTab`
  - `server.ts` — server functions
  - `sim-config-form.tsx`, `sim-stats.tsx`
  - `scenarios/engine.ts` — tipos `Scenario`, `StepLog`, runner
  - `scenarios/two-requests.ts`, `scenarios/double-accept.ts`, `scenarios/accept-at-edge.ts`, `scenarios/pause-worker.ts`
  - `scenarios/pick.ts` — escolha de carro isolado, passageiros livres, pontos
  - `invariants.ts` — checagens sobre o store
  - `chaos.tsx`
  - `*.test.ts`

## Especificação

### 1. Server functions (`server.ts`)

| Função | Chamada | Observações |
|---|---|---|
| `getSimConfig()` | `GET {SIMULATOR_URL}/v1/sim/config` | `internalFetch('simulator', …)` |
| `putSimConfig(patch)` | `PUT {SIMULATOR_URL}/v1/sim/config` com o **patch** (só campos alterados) | resposta `200 SimConfig` completo |
| `getSimStats()` | `GET {SIMULATOR_URL}/v1/sim/stats` | responde **um** pod por chamada (Service ClusterIP balanceia); o painel agrega (C24) |
| `pauseWorker({seconds})` | `POST {WORKER_ADMIN_URL}/debug/pause` com `{"seconds": n}` (padrão 35, 1–60) | `204`; `404` se `DEV_MODE=false`. A pausa é global (grava `debug:pause_until_ms` no Valkey), então chamar um pod qualquer pelo Service basta |
| `scenarioRequestRide({passenger_id, pickup, dest, idempotencyKey})` | `POST /v1/rides` (`ops`, `Idempotency-Key`) | igual à W02 |
| `scenarioAccept({offerId, driverId})` | `POST /v1/offers/{encodeURIComponent(offerId)}/accept` (token do motorista) | devolve também `server_ms` medido (`Date.now()` no servidor antes e depois) |
| `scenarioAcceptTwice({offerId, driverId})` | duas chamadas de accept **disparadas juntas no servidor** (`Promise.all`) | evita que a latência navegador→servidor serialize as duas |
| `scenarioCancel({rideId})` | `POST /v1/rides/{id}/cancel` `{reason:"cenario de teste"}` | limpeza |

Todas devolvem `ApiResult` (W01), nunca lançam.

### 2. Aba Simulador

- Carrega `getSimConfig()` ao abrir; formulário:

| Campo | Controle | Limites (iguais aos da B11) |
|---|---|---|
| `paused` | switch + botão grande "Pausar/Retomar" | — |
| `speed_kmh` | slider + número | 5–120 |
| `speed_mode` | select `fixed` / `osrm` | — |
| `speed_jitter` | slider | 0–0,5 |
| `stops` | switch | — |
| `gps_noise_m` | número | 0–50 |
| `active_drivers` | número | 0–`SIM_DRIVERS` (máximo desconhecido no painel: aceitar e mostrar o `400 invalid_body` da API) |
| `active_passengers` | número | idem |

- "Aplicar" envia só os campos alterados (diff contra o último `SimConfig` recebido). Sucesso → toast "Aplicado; todos os pods em ≤ 1 s" e o formulário recebe o `SimConfig` devolvido. Erro → toast com `message`.
- Atalhos: "Pausar" (`{paused:true}`), "Retomar", "Poucos carros (20)" (`{active_drivers:20}`), "Frota cheia" (restaura o valor anterior guardado em `localStorage`).
- `TIME_WARP` não está em `SimConfig` (é env de vários serviços): só leitura no painel (C24); mostrar texto fixo "TIME_WARP é definido no deploy (Tilt/Helm) e exige restart" — não editar.
- **Stats**: poll de `getSimStats()` a cada 2 s; como cada chamada cai num pod, manter uma tabela por `pod` com a última resposta e a idade dela (`drivers`, `passengers`, `on_trip`, `ticks`, `last_tick_ms` — instante Unix em ms — como "há 1,2 s"). Pod sem resposta há > 30 s fica cinza. Total somado no rodapé (aproximado; explicar no tooltip).
- Contadores do próprio painel ao lado (carros no viewport, corridas ativas por status, ofertas pendentes).

### 3. Motor de cenários (`scenarios/engine.ts`)

```ts
interface ScenarioCtx {
  store: PanelStoreApi;                                 // store da W01 (leitura + subscribe)
  waitForEvent(pred: (e: Envelope) => boolean, timeoutMs: number): Promise<Envelope>;
  log(level: 'info' | 'ok' | 'warn' | 'fail', msg: string, data?: unknown): void;
  signal: AbortSignal;                                  // botão "Parar"
  serverNow(): number;
}
interface Scenario { id: string; title: string; description: string; expected: string;
                     run(ctx: ScenarioCtx): Promise<'pass' | 'fail' | 'inconclusive'> }
```

- `waitForEvent` assina os `ride_event` do store da W01 (adicionar à W01, de forma retrocompatível, um `subscribeEvents(cb)` se não existir) e resolve com o primeiro que satisfaz o predicado, ou rejeita no timeout.
- Um cenário por vez. Cada cenário mostra: descrição, o que se espera, botão Rodar/Parar, log com horário relativo (ms) e veredito colorido.
- **Limpeza** obrigatória no `finally`: cancelar corridas criadas pelo cenário que ainda estejam em `REQUESTED`/`MATCHING`/`ASSIGNED`/`ARRIVED`; restaurar `SimConfig` alterado.
- Idempotency-Keys dos cenários com prefixo `scenario-<id>-` + UUID (facilita achar no banco e no Temporal).
- Timeouts escalados: o painel não conhece `TIME_WARP`; usar timeouts generosos (60 s para oferta, 5 min para ciclo) e mostrar o tempo decorrido.

### 4. Cenários

**4.1 Dois pedidos no mesmo ponto** (`two-requests`)

Objetivo: dois pedidos simultâneos com embarques quase idênticos ao lado de **um único** carro disponível. Demonstra lock + fence: só um pedido recebe aquele carro.

1. Escolher (`pick.ts`) um carro `d` disponível (sem `driverStatus`, com posição) cujo vizinho disponível mais próximo esteja a > 1000 m (raio da 1ª rodada, `SEARCH_RADII_M`). Se não existir, oferecer o botão "Reduzir para 20 carros e tentar" (`putSimConfig({active_drivers:20})`, esperar 35 s — `DRIVER_STALE_S` = 30 — e procurar de novo).
2. Escolher dois passageiros sem corrida ativa. `P` = posição de `d` deslocada 30 m; `P2` = `P` deslocado 5 m. Destino de ambos: ponto a ~2 km (outro passageiro).
3. Disparar os dois `scenarioRequestRide` com `Promise.all`.
4. Política de aceite durante o cenário: aceitar automaticamente qualquer `DriverOffered` dessas duas corridas (via `scenarioAccept`), registrando cada oferta (`driver_id`, `seq`, `round`).
5. Esperar as duas corridas chegarem a `ASSIGNED` ou `NO_DRIVER` (timeout 3 min).
6. Veredito `pass` se: exatamente uma corrida termina com `driver_id == d`; a outra ficou com outro motorista ou `NO_DRIVER`; **em nenhum momento** houve duas ofertas pendentes simultâneas para `d` (calculado pela linha do tempo de `DriverOffered`/`OfferExpired`/`OfferRejected`/`DriverAssigned`); o verificador de invariantes (§5) não disparou. Caso contrário `fail`, com o trecho da linha do tempo.

**4.2 Aceitar duas vezes** (`double-accept`)

1. Criar uma corrida (passageiro livre, destino a ~2 km) e esperar o primeiro `DriverOffered`.
2. `scenarioAcceptTwice({offerId, driverId})`.
3. Resultados aceitáveis: ambas `200 {status:"ASSIGNED"}` (o Temporal deduplica o Update pelo `UpdateID = offer_id`) **ou** uma `200` e outra `409 offer_not_current`. Nunca 5xx, nunca duas `200` com status diferentes.
4. Esperar 3 s e contar eventos `DriverAssigned` dessa corrida vistos pelo painel (deduplicados por `event_id`): deve ser exatamente 1.
5. Limpeza: cancelar a corrida.

**4.3 Aceitar no segundo 9,9** (`accept-at-edge`)

1. Criar corrida e esperar `DriverOffered`.
2. Calcular `alvo = Date.parse(expires_at) - 100 ms` no relógio do servidor; agendar o clique para `alvo - rttEstimado/2` (estimar o RTT com uma chamada leve antes, ex.: `getSimConfig`). Mostrar quanto faltava no envio e o `server_ms` de chegada.
3. Resultados aceitáveis, mutuamente exclusivos:
   - `200 ASSIGNED` → depois deve vir `DriverAssigned` e **nunca** `OfferExpired` dessa oferta;
   - `409 offer_not_current` → deve vir `OfferExpired` (ou já ter vindo) e a corrida segue para outro candidato;
   - `409 offer_lost` → aceitável (fence perdido); a oferta não pode virar `ASSIGNED` e recebe `OfferExpired` (o workflow chama `ExpireOffer` no `LOST`, C04).
   O `409 offer_not_current` também cobre o aceite que chega enquanto o loop já está expirando a oferta (subestado `EXPIRING`, C03).
4. `fail` se aparecerem `DriverAssigned` **e** `OfferExpired` para a mesma oferta, ou se o carro ficar `ON_TRIP` sem corrida `ASSIGNED` (verificador §5).
5. Repetir N vezes (campo, default 5) e mostrar a contagem de cada desfecho. Com `TIME_WARP > 1` a janela é proporcionalmente menor: mostrar a duração real da oferta observada.

**4.4 Pausar reservas 35 s** (`pause-worker`)

Reproduz a demonstração de `temporal.md#pausa-de-debug` (CHANGES.md C05): o lock no Valkey falha (expira), o Postgres decide e a escrita atrasada recebe `ErrDriverTaken`.

1. Escolher carro isolado `d` (como em 4.1) e dois passageiros livres.
2. `pauseWorker({seconds: 35})` (mostrar `204`, ou o erro `404` explicando que exige `DEV_MODE=true`). A pausa é global: todo `ReserveDriver`, em qualquer pod, que esteja entre adquirir o lock e o `UPDATE` no Postgres espera até o fim.
3. Criar a corrida A ao lado de `d`. O `ReserveDriver` de A pega `lock:driver:{d}` e congela: **nenhum** `DriverOffered` chega (mostrar contagem regressiva da pausa).
4. Aos ~31 s da pausa (o lock de 30 s de A expirou), criar a corrida B no mesmo ponto e aceitar automaticamente ofertas de B. B pega o lock de `d` e chega ao ponto de pausa.
5. Esperar o fim da pausa + 15 s. Veredito `pass` se: exatamente uma das duas corridas recebeu `DriverOffered` para `d` (o `ReserveDriver` da outra devolveu `ErrDriverTaken` e ela seguiu para outro candidato, outra rodada ou `NO_DRIVER`); nunca houve duas ofertas pendentes para `d`; `d` está em no máximo uma corrida ativa; o verificador (§5) não disparou. Mostrar a sequência real de eventos para estudo.
6. Texto do cenário: o desfecho narrado no contrato é "B reserva, A recebe `ErrDriverTaken`"; como B também passa pelo ponto de pausa enquanto ela está ativa, A e B acordam juntas e qualquer uma pode vencer. O cenário avalia o invariante (um só vencedor), não qual corrida venceu.
7. Não há mais pausa por pod: não sugerir reduzir réplicas do worker.

### 5. Verificador de invariantes (`invariants.ts`)

Função pura sobre o estado do store, reavaliada a cada mudança (throttle 500 ms) e mostrada no topo da aba Testes:

- **I1** nenhum `driver_id` aparece em mais de uma corrida ativa com status `ASSIGNED`/`ARRIVED`/`IN_PROGRESS`;
- **I2** nenhum motorista com duas ofertas pendentes;
- **I3** toda corrida `ASSIGNED`/`ARRIVED`/`IN_PROGRESS` tem `driverStatus[driver_id] == 'ON_TRIP'`.

Violação → banner vermelho com os ids e horário; fica registrada até "limpar". (É uma visão do painel, sujeita a atraso de eventos: uma violação que some em < 2 s aparece como "transitória".)

### 6. Caos (`chaos.tsx`)

Cartões com comando (botão copiar), o que acontece e o que observar. Os alvos `make chaos-*` são da Q01 (C26); o painel só exibe.

| Comando | Efeito | O que observar |
|---|---|---|
| `make chaos-valkey` | reinicia o Valkey: perde locks, GEO, `trip:*`, `sim:config`, `ride:*:mode`, `debug:pause_until_ms` | carros somem do matching por ~2 s; corridas em andamento terminam (trips recriados); `SimConfig` volta aos defaults das env vars |
| `make chaos-worker` | mata um pod do worker | workflows continuam em outro pod; ofertas/aceites em voo completam por retry |
| `make chaos-relay` | mata o líder do relay | outro pod assume o advisory lock; eventos podem chegar duplicados ao gateway (dedupe por `event_id`) mas nenhum se perde |

## Métricas e logs

Sem métricas no painel. O log de cada cenário pode ser exportado como JSON (botão "copiar log") para anexar em issues.

## Critérios de aceite

- [ ] Formulário carrega o `SimConfig`, envia só o diff, mostra erros `400 invalid_body`; Pausar/Retomar funcionam e os carros param/voltam em ≤ 1 s em todos os pods.
- [ ] Stats agregadas por `pod` com idade de cada resposta.
- [ ] Teste de `pick.ts`: escolhe carro isolado corretamente (fixture de posições), retorna nada quando não há; desloca pontos em metros corretamente.
- [ ] Teste de `invariants.ts` para I1, I2, I3 com estados fixos.
- [ ] Teste do motor de cenários: `waitForEvent` resolve/expira; `finally` executa limpeza mesmo com `Parar`.
- [ ] Testes dos vereditos (funções puras de avaliação) de cada cenário com linhas do tempo fixas: casos `pass` e `fail` da especificação.
- [ ] "Dois pedidos no mesmo ponto", "Aceitar duas vezes", "Aceitar no segundo 9,9" e "Pausar reservas 35 s" rodam contra o cluster (M4) e mostram veredito.
- [ ] Teste do veredito de "Pausar reservas 35 s" com linhas do tempo fixas: `pass` com B vencendo, `pass` com A vencendo, `fail` com `DriverOffered` para `d` nas duas corridas.
- [ ] Stats agregadas por pod; `TIME_WARP` exibido só como texto (C24).
- [ ] Comandos de caos exibidos com botão copiar.
- [ ] `pnpm typecheck && pnpm lint && pnpm test && pnpm build` passam.

## Como testar

```bash
cd web/panel && pnpm test -- features/sim
RIDEAPI_URL=http://localhost:18082 GATEWAY_WS_URL=ws://localhost:18083/ws \
SIMULATOR_URL=http://localhost:18084 WORKER_ADMIN_URL=http://localhost:18085 pnpm dev
# aba Simulador: pausar, mudar velocidade; aba Testes: rodar cada cenário
```

## Armadilhas

- **Dois accepts serializados pelo navegador**: dois `fetch` do navegador para a mesma origem podem sair juntos, mas a server function de cada um adiciona latência variável. Dispare as duas chamadas à Ride API **no servidor** (`scenarioAcceptTwice`).
- **"Carro isolado" com carros parados mas ainda frescos**: ao reduzir `active_drivers`, os carros desativados continuam no GEO e com `last_seen` válido por até 30 s; espere esse tempo antes de escolher.
- **Pausa é global** (C05): durante os 35 s nenhuma corrida do cluster recebe oferta nova (todas as reservas congelam). Avise na UI e não rode outros cenários em paralelo.
- **Esquecer de restaurar `SimConfig`**: o próximo usuário do painel encontra 20 carros. Restaure no `finally` e guarde o valor anterior.
- **Passageiro "teleportado"**: nos cenários o embarque é ao lado do carro, não na posição do passageiro; o passageiro salta para o carro no `TripStarted`. É aceitável para teste; explicar no texto do cenário.
- **Veredito com eventos atrasados**: o gateway entrega ao vivo, mas não há ordem entre corridas; avalie por corrida e por `version`, não pela ordem global de chegada.

## Notas do implementador

