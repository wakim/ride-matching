---
id: W02
title: "Painel: pedir corrida, ofertas, ciclo, modo"
track: web
status: todo
assignee: ""
depends_on: [W01]
contracts: [http-api.md, events.md, temporal.md, config.md]
---

## Contexto

No painel você é o passageiro **e** o motorista (ADR-08). Esta tarefa entrega as interações de corrida sobre a base da W01: pedir corrida clicando num passageiro e num destino, ver as ofertas com contagem regressiva, aceitar ou recusar **em nome do motorista da oferta**, conduzir o ciclo (Cheguei, Iniciar, Finalizar, Cancelar) e alternar o modo `auto`/`manual` por corrida.

Tudo passa pela mesma API que um app real usaria (`http-api.md#ride-api-rideapi-base-v1`). O estado exibido vem do store da W01 (snapshot + `ride-events`); as ações só disparam comandos e mostram o resultado síncrono (200/409). Os fluxos 2, 3 e 4 de `docs/architecture.md` são o que o usuário vê acontecer aqui.

Marco: M3 (Matching) e M4 (ciclo).

## Objetivo

Pelo painel é possível pedir uma corrida, aceitar a oferta no tempo, ver o carro buscar o passageiro e levá-lo ao destino (modo `auto`) ou conduzir manualmente, cancelar, e entender cada recusa por um toast com o código do contrato.

## Escopo

**Dentro**

- Seleção de passageiro + destino no mapa e `POST /v1/rides` com `Idempotency-Key` gerada no cliente.
- Aba **Ofertas**: cartões com motorista, corrida, rodada, distância ao embarque, contagem até `expires_at` corrigida pelo relógio do servidor, botões Aceitar/Recusar.
- Aba **Corridas**: lista de ativas e terminadas recentes, status, modo, motorista, ações válidas para o estado, link para a UI do Temporal.
- Toggle de modo por corrida (via `PUT /mode` → Update `set-mode`, refletido pelo evento `RideModeChanged`; CHANGES.md C11) e "modo padrão para novas corridas".
- Server functions das ações (com token `ops` ou do motorista).
- Marcadores de embarque/destino no mapa para a corrida selecionada.
- Toasts de erro mapeando os códigos 4xx.
- Testes Vitest da lógica (ações válidas, contagem, idempotência, mapeamento de erros).

**Fora**

- Mapa base, WebSocket, store, reconciliação, cliente da Ride API, tokens (W01). Se faltar algo lá, acrescentar de forma retrocompatível em `web/panel/src/{lib,map,server}` e citar no PR.
- Cenários de teste automatizados (W03).

## Arquivos

- `web/panel/src/features/rides/**` (substitui o stub da W01). Sugestão:
  - `index.tsx` — exporta `RidesTab`, `OffersTab`
  - `server.ts` — server functions das ações
  - `request-ride.tsx` — fluxo de seleção e pedido; `useRequestRide` (estado da seleção)
  - `offers.tsx`, `offer-card.tsx`, `countdown.ts`
  - `rides-list.tsx`, `ride-row.tsx`, `actions.ts` (matriz de ações válidas)
  - `map-overlay.tsx` — fontes/camadas de embarque e destino
  - `store.ts` — estado local da feature (seleção, pedidos pendentes, modo padrão, corrida destacada)
  - `*.test.ts`

## Especificação

### 1. Server functions (`server.ts`)

Todas com `createServerFn({ method: 'POST' })`, validação de entrada (zod ou validador manual) e retorno `ApiResult` (nunca lançar por erro HTTP). Usam `rideApi` e `getToken` da W01.

| Função | Entrada | Chamada à Ride API | Quem |
|---|---|---|---|
| `requestRide` | `{ passenger_id, pickup, dest, idempotencyKey }` | `POST /v1/rides` com header `Idempotency-Key: <idempotencyKey>` e corpo `{passenger_id, pickup, dest}` | `ops` |
| `acceptOffer` | `{ offerId, driverId }` | `POST /v1/offers/{encodeURIComponent(offerId)}/accept` | `driver` = `driverId` |
| `rejectOffer` | `{ offerId, driverId }` | `POST /v1/offers/{encodeURIComponent(offerId)}/reject` | `driver` = `driverId` |
| `markArrived` | `{ rideId }` | `POST /v1/rides/{id}/arrived` | `ops` |
| `startRide` | `{ rideId }` | `POST /v1/rides/{id}/start` | `ops` |
| `completeRide` | `{ rideId }` | `POST /v1/rides/{id}/complete` | `ops` |
| `cancelRide` | `{ rideId, reason }` | `POST /v1/rides/{id}/cancel` com `{reason}` | `ops` |
| `setRideMode` | `{ rideId, mode }` | `PUT /v1/rides/{id}/mode` com `{mode}` → `204` (a Ride API envia o Update `set-mode`, UpdateID `{ride_id}:mode:{n}`) | `ops` |

- O token do motorista é obtido **no servidor** com `getToken({ role: 'driver', id: driverId })` (cacheado). O `driverId` vem da oferta exibida (`OfferView.driver_id` / `DriverOffered.driver_id`); a Ride API confere `token.driver_id == offer.driver_id` e responde `403 not_your_offer` se não bater.
- `offer_id` tem o formato `<ride_id>:<seq>` (`seq` sequencial por corrida, independente da rodada; CHANGES.md C01); **sempre** `encodeURIComponent` no path (`:` → `%3A`).

### 2. Pedir corrida

1. Botão "Pedir corrida" (aba Corridas) ou clique direto num passageiro (via `useEntityClick` da W01, `kind === 'passenger'`) entra no modo de seleção.
2. Passageiro escolhido:
   - se já tem corrida ativa (qualquer corrida em `rides` do store com esse `passenger_id`), toast "Passageiro já tem corrida ativa" e não seleciona;
   - `pickup` = posição atual do passageiro no store (`positions['passenger:<id>']`).
   - Banner no topo do mapa: "Passageiro 7 selecionado — clique no destino (Esc cancela)".
3. Clique no mapa (`useMapClick`) define `dest`. Validar no cliente: dentro da bbox do Rio (`config.md`) e `haversine(pickup, dest) >= 300 m`; senão toast e continua esperando o destino.
4. Painel de confirmação com passageiro, distância em linha reta e botão **Confirmar**. Ao abrir a confirmação, gerar `idempotencyKey = crypto.randomUUID()` e guardar no estado da seleção. **A mesma chave** é usada em qualquer retry desse pedido (clique repetido, botão "tentar de novo" após erro de rede); uma chave nova só nasce numa nova seleção.
5. `requestRide` →
   - `201` ou `200` `{ride_id}` → toast "Corrida criada", adicionar `pending[ride_id] = { since: now }`, sair do modo de seleção e destacar a corrida. Se `RideCreated` não chegar pelo WebSocket em 5 s, chamar `getRide` (W01) e inserir a corrida no store.
   - `200` com o mesmo `ride_id` de um pedido anterior é o comportamento idempotente esperado (mostrar "Pedido já existia").
   - `422 outside_area`, `400 invalid_body`, `400 missing_idempotency_key` → toast com `errorMessage(code)`; manter seleção.
   - `network` → toast com botão "tentar de novo" (mesma chave).
6. Se o "modo padrão para novas corridas" for `manual`, chamar `setRideMode({rideId, mode:'manual'})` logo após o `201` (a criação não aceita `mode`; o modo inicial é `auto`). O modo exibido muda quando chega `RideModeChanged`. Corridas curtas podem ter o embarque detectado antes disso em teoria; documentar na UI ("aplicado logo após a criação").

### 3. Ofertas (aba Ofertas)

- Fonte: `offers` do store (snapshot + `DriverOffered`; somem em `OfferExpired`, `OfferRejected`, `DriverAssigned`, `RideCancelled`, `NoDriverFound`).
- Cartão por oferta, ordenado por `expires_at` ascendente:
  - "Motorista 42" (clicar centraliza o mapa no carro), "Corrida 0b7c…" (8 primeiros caracteres), "Rodada 2 · oferta 3" (`round` e `seq`; o `seq` vem de `DriverOffered.seq` ou do sufixo do `offer_id`), "a 850 m do embarque" (`distance_m` de `DriverOffered`; ofertas vindas do snapshot não têm distância → calcular `haversine(posição do carro, pickup)` se houver posição, senão "—");
  - contagem `restante = Date.parse(expires_at) - serverNow()` (W01 `serverNow()` usa `server_time_ms` do `hello`), atualizada a cada 100 ms com uma casa decimal ("7,3 s"), barra de progresso relativa a `OFFER_TIMEOUT_S / TIME_WARP` (inferir a duração pelo maior `restante` visto no cartão, já que o painel não conhece `TIME_WARP`);
  - **Aceitar** e **Recusar** habilitados enquanto `restante > 0` e nenhuma ação desse cartão estiver em voo; em `restante <= 0` o cartão mostra "expirando…" até o `OfferExpired` chegar.
- Aceitar → `acceptOffer({offerId, driverId})`:
  - `200 {status:"ASSIGNED", ride_id}` → toast de sucesso; o cartão some com o `DriverAssigned`.
  - `409 offer_not_current` → "A oferta não é mais a atual (expirou, está expirando, foi respondida ou a corrida foi cancelada)" (o validator recusa em `CONFIRMING`, `EXPIRING` e com cancelamento pedido; C03).
  - `409 offer_lost` → "O motorista foi perdido: o fence mudou e outra posse venceu" (resultado `LOST` de `temporal.md`; a oferta também recebe `OfferExpired`, C04).
  - `403 not_your_offer`, `404 not_found` → mensagem do código.
- Recusar → `rejectOffer` → `200 {status:"REJECTED"}`; mesmos erros (sem `offer_lost`).
- Contador no título da aba ("Ofertas (3)") e som/flash discreto opcional quando chega oferta nova.

### 4. Corridas (aba Corridas)

Lista: ativas (mais nova primeiro) e, abaixo, "Terminadas" (até 30, de `finished`). Linha:

- id curto (copiável), passageiro, motorista (ou "—"), status com cor, `version`, modo (toggle), tempo desde `created_at`, valor (`fare_cents` formatado em R$) nas terminadas.
- Link **Temporal** → `http://localhost:8233/namespaces/default/workflows/ride-{id}` (nova aba).
- Clique na linha destaca a corrida: `map-overlay.tsx` desenha embarque (círculo verde com "E") e destino (círculo vermelho com "D") e uma linha reta tracejada entre eles; centraliza o mapa.

Ações — **só a próxima ação válida fica habilitada** (`actions.ts`, função pura `validActions(ride, ctx)`):

| Status | Ações habilitadas | Condição extra |
|---|---|---|
| `REQUESTED`, `MATCHING` | Cancelar | — |
| `ASSIGNED` | Cheguei, Cancelar | Cheguei só no modo `manual` **e** carro a ≤ 100 m do embarque (`ArrivalTolM` de `temporal.md`), calculado com a posição do carro no store |
| `ARRIVED` | Iniciar, Cancelar | Iniciar em ambos os modos (o embarque sempre é confirmado por você) |
| `IN_PROGRESS` | Finalizar | só no modo `manual` **e** carro a ≤ 100 m do destino |
| terminais | nenhuma | — |

- Botões desabilitados mostram o motivo em `title` ("No modo auto o Processor confirma a chegada", "Carro a 340 m do embarque").
- Cancelar pede motivo num prompt simples (default `"cancelado pelo operador"`).
- Respostas: `200` → toast curto ("Chegada registrada", "Corrida iniciada", "Corrida finalizada: R$ 23,40", "Cancelada"); `409 invalid_state` / `too_far` / `no_position` → `errorMessage(code)`. O status na lista só muda quando o evento chega (fonte única de verdade); enquanto isso o botão fica em "enviando…".
- Toggle de modo → `setRideMode` → `204`. **Não** atualizar o `mode` localmente: o store da W01 aplica `RideModeChanged` (com `version`), como qualquer outro campo. Enquanto o evento não chega, o toggle mostra "aplicando…". Erros `400`/`404`/`409 invalid_state` (corrida terminal) → toast.
- Seletor "Modo padrão para novas corridas: auto | manual" no topo da aba, persistido em `localStorage`.

### 5. Toasts

Usar `errorMessage(code)` da W01 e acrescentar contexto ("Aceitar oferta 0b7c…:2 — A oferta não é mais a atual"). Erros `5xx` (inclusive `503 dependency_unavailable`), `401 unauthorized`/`403 forbidden` e `network` mostram o `message` do servidor e não somem sozinhos.

## Métricas e logs

Sem métricas no painel. O servidor loga cada ação (`action`, `ride_id`/`offer_id`, `status`, `error`, `ms`) sem tokens.

## Critérios de aceite

- [ ] Pedir corrida: clique no passageiro → clique no destino → Confirmar → corrida aparece em `REQUESTED` e depois `MATCHING` sem recarregar.
- [ ] Teste: a `idempotencyKey` é gerada uma vez por seleção e reutilizada no retry; uma nova seleção gera outra (função pura/hook testado).
- [ ] Destino fora da bbox ou a < 300 m é recusado no cliente; passageiro com corrida ativa não é selecionável.
- [ ] Oferta aparece com contagem regressiva corrigida por `server_time_ms` (teste de `countdown.ts` com offset positivo e negativo).
- [ ] Aceitar em tempo → `ASSIGNED`, carro muda de cor (azul) e vai ao embarque; deixar expirar → cartão some e aparece a oferta do próximo candidato.
- [ ] Aceitar usa o token do motorista da oferta (verificável: aceitar com `driverId` diferente via teste da server function com `rideApi` mockado chama `getToken({role:'driver', id})` com o id da oferta).
- [ ] `offer_id` é codificado no path (teste).
- [ ] Teste de `validActions` cobrindo todos os status, modos e distâncias da tabela.
- [ ] Modo `manual`: Cheguei/Finalizar só habilitam perto do alvo; a corrida completa e mostra a tarifa.
- [ ] Toggle de modo chama `PUT /mode` (Update `set-mode`) e o modo exibido só muda com `RideModeChanged` (teste: sem o evento o store mantém o modo anterior; com o evento muda).
- [ ] Toasts para `offer_not_current`, `offer_lost`, `not_your_offer`, `invalid_state`, `too_far`, `no_position`, `outside_area`, `dependency_unavailable` (teste do mapeamento).
- [ ] Link do Temporal abre `http://localhost:8233/namespaces/default/workflows/ride-{id}`.
- [ ] `pnpm typecheck && pnpm lint && pnpm test && pnpm build` passam.

## Como testar

```bash
cd web/panel && pnpm test -- features/rides
# cluster em M3/M4 + painel (ver W01)
RIDEAPI_URL=http://localhost:18082 GATEWAY_WS_URL=ws://localhost:18083/ws pnpm dev
```

Roteiro manual:

1. Pedir corrida em Copacabana; aceitar a oferta; ver carro azul indo ao embarque; após a chegada (auto), clicar Iniciar; ver carro roxo e passageiro seguindo; corrida termina sozinha com tarifa.
2. Pedir corrida e deixar expirar a primeira oferta; aceitar a segunda.
3. Pedir corrida, mudar para `manual` (ver `RideModeChanged` chegar e o toggle mudar), conduzir com Cheguei/Iniciar/Finalizar.
4. Clicar Confirmar duas vezes rápido: uma só corrida (mesma chave).

## Armadilhas

- **Gerar a chave no clique de Confirmar a cada vez**: dois cliques viram duas corridas. A chave nasce com a seleção.
- **Relógio do navegador**: `expires_at` vem do worker; usar `Date.now()` puro erra a contagem pelo desvio do relógio local. Use `serverNow()`.
- **`:` no `offer_id`**: sem `encodeURIComponent`, alguns roteadores tratam como separador/porta e devolvem 404.
- **Atualizar status pela resposta HTTP**: o status oficial vem do evento (com `version`). Atualizar otimista e depois receber o evento antigo cria "piscadas"; isso vale também para o `mode`, que agora tem evento (`RideModeChanged`, C11).
- **Token do motorista no cliente**: nunca devolver o token na resposta da server function.
- **Cheguei no modo auto**: a API aceita (`ops`), mas competir com o Processor gera `invalid_state` confuso; por isso o botão só habilita no manual.
- **`TIME_WARP`**: com `TIME_WARP=10` a oferta dura 1 s; a UI precisa continuar utilizável (aceite rápido, sem animações que atrasem o clique).

## Notas do implementador

