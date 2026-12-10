---
id: W01
title: "Painel: scaffold, API server-side, mapa ao vivo"
track: web
status: todo
assignee: ""
depends_on: [F01]
contracts: [http-api.md, events.md, config.md]
---

## Contexto

O painel é a única interface do projeto (ADR-08): você faz o papel do passageiro e do motorista, acompanha carros andando pelo Rio e vê cada evento de corrida chegar ao vivo. É um app **TanStack Start** (React + TypeScript + Vite) com **MapLibre GL** e tiles raster do OpenStreetMap.

Duas regras de arquitetura moldam o painel:

1. **O navegador nunca vê `DEV_JWT_SECRET` nem tokens de motorista guardados.** Toda chamada à Ride API, ao simulador e ao admin do worker passa por **server functions** do TanStack Start, que obtêm tokens de dev no servidor (`http-api.md#autenticação-dev`).
2. **Tempo real vem direto do Gateway por WebSocket**, e a consistência vem da ordem de (re)conexão: abrir WebSocket → enviar `viewport` → buscar snapshot → aplicar snapshot → aplicar eventos guardados com `version` maior (`http-api.md#realtime-gateway-gateway`).

Esta tarefa entrega a base: scaffold, camada server-side, cliente WebSocket, store com reconciliação, mapa com carros e passageiros e o Dockerfile do painel. As abas de corridas/ofertas (W02) e de simulador/testes (W03) entram depois, sobre os pontos de extensão definidos aqui.

Marco: M2 (GPS no mapa).

## Objetivo

`http://localhost:3000` mostra o mapa do Rio com todos os carros e passageiros do viewport se movendo ao vivo, carros coloridos pelo status (snapshot + `ride-events`), indicador de conexão, e uma barra lateral com abas vazias prontas para W02/W03.

## Escopo

**Dentro**

- Scaffold TanStack Start em `web/panel` (pnpm, TypeScript estrito, Vite, Vitest, ESLint).
- Variáveis de ambiente e configuração pública.
- Camada server-side: cliente da Ride API com cache de tokens (`ops` e por motorista), cliente genérico para simulador e worker, server functions de leitura (`getPublicConfig`, `getSnapshot`, `getRide`).
- Tipos TypeScript espelhando os contratos (`RideView`, `OfferView`, `Snapshot`, `Envelope`, payloads, `LocationItem` das posições, `SimConfig`).
- Cliente WebSocket do Gateway com a ordem de reconexão do contrato, heartbeat e backoff.
- Store (Zustand) e reconciliação pura (snapshot + eventos com `version` + dedupe por `event_id`).
- Mapa MapLibre: estilo OSM raster, centro e limites do Rio, camadas de carros e passageiros, mensagens `viewport` ao mover.
- Layout: mapa + barra lateral com abas (Corridas, Ofertas, Simulador, Testes) e barra de status.
- Pontos de extensão para W02/W03 (contexto do mapa, eventos de clique, helpers server-side, toasts).
- `web/panel/Dockerfile` e `web/panel/.dockerignore`; rota `/healthz` (donos: W01, CHANGES.md C26; o `.dockerignore` da raiz é da F01).
- Testes Vitest da reconciliação e do cliente WebSocket.

**Fora**

- Pedir corrida, ofertas, ações de corrida, modo (W02).
- Controles do simulador e cenários de teste (W03).
- Helm values, Service, port-forward e build no Tilt (I06 usa o Dockerfile daqui com contexto `web/panel`, imagem `ridematching/panel:dev`).

## Arquivos

Dono de `web/panel/**`, **exceto** o conteúdo de `web/panel/src/features/rides/**` (W02) e `web/panel/src/features/sim/**` (W03). A W01 cria apenas os stubs `src/features/rides/index.tsx` e `src/features/sim/index.tsx` (componentes vazios exportados), que W02/W03 substituem.

Estrutura esperada:

```
web/panel/
  package.json            scripts: dev, build, start, test, typecheck, lint
  pnpm-lock.yaml
  tsconfig.json           strict, paths "~/*" -> "src/*"
  vite.config.ts          plugin TanStack Start + React; config do Vitest
  eslint.config.js
  Dockerfile
  .dockerignore
  src/
    router.tsx
    routes/
      __root.tsx          layout, loader com getPublicConfig, <Toaster/>
      index.tsx           mapa + barra lateral
      healthz.ts          rota de servidor: 200 "ok"
    server/               SÓ roda no servidor
      env.ts              leitura e validação das env vars
      tokens.ts           cache de tokens de dev (ops e driver)
      rideapi.ts          rideApi<T>(path, opts) -> ApiResult<T>
      internal.ts         internalFetch('simulator' | 'worker', path, init)
      functions.ts        getPublicConfig, getSnapshot, getRide
    lib/
      contracts.ts        tipos TS dos contratos
      result.ts           ApiResult, mensagens de erro por código
      reconcile.ts        funções puras de estado
      reconcile.test.ts
      store.ts            Zustand (usa reconcile.ts)
      ws-client.ts        GatewayClient
      ws-client.test.ts
      clock.ts            serverNow() com offset do hello
      geo.ts              bbox do Rio, haversine (para W02)
      colors.ts           cores por status
    map/
      MapView.tsx         MapLibre (só no cliente)
      map-context.tsx     MapProvider, useMapInstance, useMapClick, useEntityClick
      layers.ts           fontes/camadas de entidades
      style.ts            estilo OSM raster
    components/
      Sidebar.tsx         abas
      StatusBar.tsx       conexão, pod, contadores
    features/
      rides/index.tsx     stub: export function RidesTab(), OffersTab()
      sim/index.tsx       stub: export function SimTab(), TestsTab()
```

## Especificação

### 1. Stack e versões

- Node 22 LTS, pnpm (via `corepack`), TypeScript ≥ 5.6 com `strict: true`.
- `@tanstack/react-start` e `@tanstack/react-router` na última versão estável **v1**; seguir a estrutura de projeto da documentação oficial da versão instalada (plugin Vite `tanstackStart()`, `createServerFn`, rotas em `src/routes`). Registrar a versão exata em "Notas do implementador".
- `react` 19, `maplibre-gl` 4.x ou 5.x, `zustand` 5, `sonner` (toasts), `vitest`.
- Saída de produção para Node: usar o alvo Node indicado pela documentação da versão (ex.: Nitro com preset `node-server`, que gera `.output/server/index.mjs`). O comando de start fica em `package.json` (`pnpm start`) e é o mesmo usado no Dockerfile.

### 2. Variáveis de ambiente (`src/server/env.ts`)

De `config.md`:

| Variável | Default (no cluster) | Uso |
|---|---|---|
| `RIDEAPI_URL` | `http://rideapi.rm.svc:8080` | Ride API (server-side) |
| `GATEWAY_WS_URL` | `ws://localhost:18083/ws` | **público**: o navegador conecta aqui (port-forward do gateway) |
| `SIMULATOR_URL` | `http://simulator.rm.svc:8080` | API de controle do simulador (W03) |
| `WORKER_ADMIN_URL` | `http://worker.rm.svc:9090` | `/debug/pause` (W03) |
| `PORT` | `3000` | porta HTTP |

Ler com `process.env` **só** em `src/server/**`. O navegador recebe apenas `{ gatewayWsUrl }` por `getPublicConfig()` no loader da rota raiz. Em dev local: `RIDEAPI_URL=http://localhost:18082 SIMULATOR_URL=http://localhost:18084 WORKER_ADMIN_URL=http://localhost:18085 pnpm dev`.

### 3. Camada server-side

**Tokens (`tokens.ts`)**

- `getToken(who: { role: 'ops' } | { role: 'driver'; id: number })`.
- Obtém via `POST {RIDEAPI_URL}/v1/dev/token` com corpo `{"role":"ops"}` ou `{"role":"driver","id":42}` → `{"token"}`.
- Cache em memória do processo por chave (`ops`, `driver:42`) até `exp - 10 min` (ler `exp` decodificando o payload do JWT, sem verificar a assinatura). Pedidos concorrentes para a mesma chave compartilham a mesma promise.
- `invalidate(who)` para o retry em 401.

**Ride API (`rideapi.ts`)**

```ts
type ApiResult<T> =
  | { ok: true; status: number; data: T }
  | { ok: false; status: number; error: string; message: string };

rideApi<T>(path: string, opts: {
  method?: 'GET' | 'POST' | 'PUT';
  body?: unknown;
  headers?: Record<string, string>;      // ex.: Idempotency-Key (W02)
  as: { role: 'ops' } | { role: 'driver'; id: number };
}): Promise<ApiResult<T>>
```

- Monta `Authorization: Bearer <token>`, `Content-Type: application/json`, timeout de 8 s (`AbortSignal.timeout`).
- Erro da API: o corpo é `{"error","message"}` → devolve `ok:false` com esses campos. Erro de rede/timeout → `ok:false, status: 0, error: 'network'`. Resposta 204 → `data: undefined`.
- 401 → invalida o token e repete uma vez.
- **Nunca lança** para erros HTTP: server functions devolvem `ApiResult` serializável para o cliente decidir o toast.

**Interno (`internal.ts`)**: `internalFetch(target: 'simulator' | 'worker', path, init)` com a mesma forma de `ApiResult`, sem token (rede interna).

**Server functions (`functions.ts`)** — todas com `createServerFn`:

| Função | Método | Chamada | Retorno |
|---|---|---|---|
| `getPublicConfig()` | GET | — | `{ gatewayWsUrl }` |
| `getSnapshot()` | GET | `GET /v1/rides?status=active` como `ops` | `ApiResult<Snapshot>` |
| `getRide({ id })` | GET | `GET /v1/rides/{id}` como `ops` | `ApiResult<RideView>` |

W02 e W03 criam as suas server functions dentro das próprias pastas usando `rideApi`/`internalFetch`/`getToken`.

### 4. Tipos (`lib/contracts.ts`)

Espelhar exatamente `http-api.md` e `events.md` (snake_case como no JSON):

- `LatLng`, `RideStatus` (`REQUESTED` … `NO_DRIVER`), `DriverStatus` (`AVAILABLE`, `OFFERED`, `ON_TRIP`, `OFFLINE`), `RideMode`.
- `RideView`, `OfferView`, `Snapshot { as_of_ms, rides, offers, drivers }`.
- `RideView` com `driver_id?`, `dist_m?`, `fare_cents?` opcionais (omitidos quando ausentes, nunca `null`; CHANGES.md C12); `OfferView { id, ride_id, driver_id, round, expires_at }` (`id = <ride_id>:<seq>`, C01).
- `Envelope<T> { event_id, type, ride_id, version, occurred_at, payload }` e uma união discriminada por `type` com os 13 payloads de `events.md` (inclusive `RideModeChanged { mode }`, C11; `DriverOffered` com `seq`, `round`, `distance_m`; `RideCancelled.driver_id?` opcional).
- Mensagens WS: `Hello { t:'hello', pod, server_time_ms }`, `Positions { t:'positions', ts_ms, items: PositionItem[], removed: string[], full }`, `RideEventMsg { t:'ride_event', event }`, `Pong`.
- `PositionItem { id, lat, lng, heading, speed_kmh, ride_id?, phase? }`. `id` é o `entity_id` completo (`driver:42`, `passenger:7`) e `removed` lista `entity_id` sem posição há mais de 30 s (`http-api.md`, CHANGES.md C21). Centralizar o parse em `parseEntityId()` (`{ kind, num }`).
- `SimConfig` (para W03).

### 5. Estado e reconciliação (`lib/reconcile.ts` + `lib/store.ts`)

Funções **puras** (sem React, sem WebSocket), testadas isoladamente:

```ts
interface RideState extends RideView { last_event_type?: string }
interface PanelState {
  rides: Record<string, RideState>;          // ativas
  finished: RideState[];                     // últimas 30 terminadas (mais nova primeiro)
  offers: Record<string, OfferView & { seq?: number; distance_m?: number }>;  // PENDING
  driverStatus: Record<number, DriverStatus>; // só não-AVAILABLE (como no snapshot)
  positions: Record<string, PositionItem>;    // por entity_id
  seenEventIds: string[];                     // LRU simples, máx. 5000
}
applySnapshot(s: PanelState, snap: Snapshot, buffered: Envelope[]): PanelState
applyEvent(s: PanelState, env: Envelope): PanelState
applyPositions(s: PanelState, msg: Positions): PanelState
```

`applyEvent`:

1. `event_id` já visto → sem mudança.
2. Corrida conhecida (ativa ou em `finished`) e `env.version <= ride.version` → sem mudança.
3. Aplicar por tipo e gravar `version = env.version`, `updated_at = occurred_at`:

| Tipo | Efeito no estado |
|---|---|
| `RideCreated` | cria corrida `REQUESTED` com `passenger_id`, `pickup`, `dest`, `mode: 'auto'`, `created_at = occurred_at` |
| `DriverOffered` | corrida `MATCHING` (fica `REQUESTED` até a primeira oferta, C10); `offers[offer_id] = {id, ride_id, driver_id, seq, round, expires_at, distance_m}`; `driverStatus[d] = 'OFFERED'` |
| `OfferExpired` / `OfferRejected` | remove a oferta; remove `driverStatus[d]` **se** ainda for `OFFERED` |
| `DriverAssigned` | corrida `ASSIGNED`, `driver_id`; remove a oferta; `driverStatus[d] = 'ON_TRIP'` |
| `DriverArrived` | `ARRIVED` |
| `TripStarted` | `IN_PROGRESS` |
| `TripCompleted` | `COMPLETED`, `dist_m`, `fare_cents`; remove `driverStatus[d]`; move para `finished` |
| `RideCancelled` | `CANCELLED`; remove ofertas da corrida; remove `driverStatus[d]` se houver `driver_id` (campo pode estar ausente); move para `finished` |
| `PassengerNoShow` | `NO_SHOW`; remove `driverStatus[d]`; move para `finished` |
| `NoDriverFound` | `NO_DRIVER`; remove ofertas da corrida; move para `finished` |
| `PaymentCaptured` | marca `paid_cents` na corrida (ativa ou em `finished`) |
| `RideModeChanged` | `mode = payload.mode` (única fonte do modo depois do snapshot; C11) |

Evento de corrida **desconhecida** que não seja `RideCreated` (ex.: painel aberto no meio da corrida e evento anterior ao snapshot não está no buffer): criar a corrida com os campos disponíveis e status derivado do tipo; se faltarem `pickup`/`dest`, chamar `getRide` em background (fora da função pura, no store) para completar.

`applySnapshot`: substitui `rides`, `offers` e `driverStatus` pelo snapshot (versões do snapshot), mantém `positions` e `finished`, depois aplica `buffered` em ordem de chegada com `applyEvent` (que já descarta `version <=`).

`applyPositions`: `full: true` → substitui todas as posições pelas do lote (entidades fora do viewport somem); `full: false` → mescla. Em ambos os casos, apaga as entidades listadas em `removed` (C21).

O store Zustand guarda `PanelState` + `connection: { status: 'connecting' | 'syncing' | 'live' | 'offline', pod?, clockOffsetMs, lastEventAt? }` e expõe ações que só chamam as funções puras.

`lib/clock.ts`: `serverNow() = Date.now() + clockOffsetMs`, com `clockOffsetMs = hello.server_time_ms - Date.now()` (W02 usa para a contagem regressiva das ofertas).

### 6. Cliente WebSocket (`lib/ws-client.ts`)

```ts
new GatewayClient({
  url,                            // gatewayWsUrl
  getViewport: () => BBox,        // [minLng, minLat, maxLng, maxLat]
  fetchSnapshot: () => Promise<ApiResult<Snapshot>>,   // server function
  onHello, onPositions, onSnapshot(snap, buffered), onEvent, onStatus,
  WebSocketImpl?, now?, setTimeout?                   // injeção para testes
})
```

Sequência de cada (re)conexão, exatamente na ordem de `http-api.md`:

1. `status = 'connecting'`; abrir o WebSocket.
2. Em `open`: enviar `{"t":"viewport","bbox":[...]}` com o viewport atual (bbox do Rio se o mapa ainda não montou). `status = 'syncing'`.
3. A partir daqui, **guardar** todo `ride_event` recebido num buffer (máx. 5000; estourou → fechar e recomeçar a sincronização).
4. Chamar `fetchSnapshot()`. Falhou → retry com backoff (1, 2, 4 s), mantendo o buffer.
5. `onSnapshot(snapshot, buffer)` (o store chama `applySnapshot`), esvaziar o buffer, `status = 'live'`; daí em diante cada `ride_event` vai direto para `onEvent`.
6. `positions` são aplicadas sempre, inclusive durante `syncing`.
7. `hello` atualiza `pod` e `clockOffsetMs`.

Resiliência:

- `ping` a cada 15 s; se nada chegar do servidor (qualquer mensagem) por 35 s, fechar e reconectar.
- Reconexão com backoff exponencial 500 ms → 10 s, jitter ±20 %, zerado depois de 30 s em `live`.
- Toda reconexão refaz os passos 1–5 (snapshot novo). `status = 'offline'` entre tentativas.
- `close()` explícito no unmount (sem reconectar).

Viewport: no `moveend` do mapa, com debounce de 300 ms, enviar `viewport` com `map.getBounds()` limitado à bbox do Rio (`minLng -43.80, minLat -23.08, maxLng -43.09, maxLat -22.74`). O próximo `positions` vem com `full: true`.

### 7. Mapa (`map/*`)

- MapLibre carregado **só no cliente** (import dinâmico em `useEffect` ou componente client-only); nada de `window` no SSR.
- Estilo (`style.ts`):

  ```ts
  { version: 8,
    sources: { osm: { type: 'raster', tiles: ['https://tile.openstreetmap.org/{z}/{x}/{y}.png'],
                      tileSize: 256, maxzoom: 19, attribution: '© OpenStreetMap contributors' } },
    layers: [{ id: 'osm', type: 'raster', source: 'osm' }] }
  ```

- `center: [-43.1729, -22.9068]` (MapLibre usa `[lng, lat]`), `zoom: 12`, `maxBounds: [[-43.85, -23.13], [-43.04, -22.69]]`, `NavigationControl`, atribuição visível.
- Uma fonte GeoJSON `entities` com uma feature por posição (`properties: { id, kind, num, color, heading, ride_id, phase }`); camadas `drivers` (circle, raio 5–7 conforme zoom, borda branca) e `passengers` (circle, raio 4); rótulo com o número do carro a partir do zoom 15 (`symbol`, opcional).
- `setData` no máximo a cada `requestAnimationFrame` e só quando `positions`, `driverStatus` ou `rides` mudaram (assinatura seletiva do store). Não usar `maplibregl.Marker` DOM por entidade (700+ marcadores).
- Cores (`colors.ts`):

| Entidade / estado | Regra | Cor |
|---|---|---|
| carro disponível | sem entrada em `driverStatus` | `#16a34a` |
| carro com oferta | `OFFERED` | `#f59e0b` |
| carro indo ao embarque | `ON_TRIP` e (`phase == 'pickup'` ou corrida `ASSIGNED`/`ARRIVED`) | `#2563eb` |
| carro em viagem | `ON_TRIP` e (`phase == 'trip'` ou corrida `IN_PROGRESS`) | `#7c3aed` |
| carro offline | `OFFLINE` | `#6b7280` |
| passageiro parado | sem corrida ativa | `#0ea5e9` |
| passageiro com pedido | corrida ativa com esse `passenger_id` em `REQUESTED`…`ARRIVED` | `#ef4444` |
| passageiro em viagem | `phase == 'trip'` | `#7c3aed`, raio 3 |

  Legenda fixa no canto do mapa.
- `map-context.tsx` (extensão para W02/W03):
  - `MapProvider` / `useMapInstance(): maplibregl.Map | null` (para features adicionarem as próprias fontes e camadas, ex.: marcadores de embarque/destino).
  - `useEntityClick(handler: (e: { id: string; kind: 'driver' | 'passenger'; num: number; lngLat: LatLng }) => void)` — clique nas camadas `drivers`/`passengers`.
  - `useMapClick(handler: (lngLat: LatLng) => void)` — clique fora de entidades.
  - Cursor `pointer` sobre entidades; popup simples no hover com id, status e velocidade.

### 8. Layout

- Mapa ocupando a tela; barra lateral fixa à direita (≈ 420 px) com abas **Corridas**, **Ofertas**, **Simulador**, **Testes** (componentes importados de `features/rides` e `features/sim`; nos stubs, um texto "em breve").
- Barra de status: estado da conexão (`live` verde, `syncing` amarelo, `offline` vermelho), `pod` do gateway, número de carros/passageiros no viewport, corridas ativas, idade do último evento.
- `<Toaster />` (sonner) no layout raiz; `lib/result.ts` exporta `errorMessage(code)` com mensagens em português para os códigos de `http-api.md` (`unauthorized`, `forbidden`, `invalid_query`, `dependency_unavailable`, `invalid_body`, `missing_idempotency_key`, `outside_area`, `not_found`, `not_your_offer`, `offer_not_current`, `offer_lost`, `invalid_state`, `too_far`, `no_position`, `network`; genéricos de CHANGES.md C19), para W02/W03 reutilizarem.

### 9. Dockerfile (`web/panel/Dockerfile`)

Multi-stage, contexto `web/panel`:

```dockerfile
FROM node:22-alpine AS build
WORKDIR /app
RUN corepack enable
COPY package.json pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY . .
RUN pnpm build

FROM node:22-alpine
WORKDIR /app
ENV NODE_ENV=production PORT=3000 HOST=0.0.0.0
COPY --from=build /app/.output ./.output
USER node
EXPOSE 3000
CMD ["node", ".output/server/index.mjs"]
```

(Ajustar o diretório de saída e o comando se a versão do TanStack Start gerar outro entrypoint; manter `pnpm start` equivalente.) `.dockerignore`: `node_modules`, `.output`, `dist`, `.vinxi`, `coverage`. Rota `GET /healthz` → `200 ok` para as probes da I06.

## Métricas e logs

O painel não expõe `/metrics`. Logs do servidor (stdout, JSON simples `{"level","msg","path","status","ms"}`) para cada chamada server-side à Ride API/simulador/worker, **sem** tokens. No navegador, `console.debug` das transições do `GatewayClient` (atrás de `localStorage.debug = 'panel'`).

## Critérios de aceite

- [ ] `pnpm install && pnpm typecheck && pnpm lint && pnpm test && pnpm build` passam em `web/panel`.
- [ ] `docker build -t ridematching/panel:dev web/panel` gera imagem que sobe com `docker run -p 3000:3000` e responde `/healthz`.
- [ ] Nenhum `process.env` fora de `src/server/**`; `DEV_JWT_SECRET` não aparece no código; tokens nunca chegam ao navegador (verificável no DevTools: nenhuma resposta de server function contém `token`).
- [ ] Testes de `reconcile.ts`: snapshot + buffer (evento com `version` ≤ snapshot descartado, maior aplicado); dedupe por `event_id`; cada um dos 13 tipos produz o estado da tabela (inclusive `RideModeChanged` → `mode`); corrida que termina vai para `finished`; evento de corrida desconhecida cria a corrida; `OfferExpired` não "libera" um carro que já está `ON_TRIP` por outra corrida; `applyPositions` com `full` true/false e com `removed` apagando entidades; `RideView` sem `driver_id`/`dist_m`/`fare_cents` aceito.
- [ ] Testes de `ws-client.ts` com WebSocket fake: ordem `open → viewport enviado → fetchSnapshot chamado → onSnapshot com os eventos recebidos no meio`; eventos que chegam antes do snapshot não vão para `onEvent`; reconexão refaz a sequência; timeout de 35 s sem mensagens fecha e reconecta.
- [ ] Mapa centrado em `-22.9068, -43.1729`, zoom 12, tiles OSM com atribuição; carros e passageiros aparecem e se movem com o cluster de M2 no ar.
- [ ] Mover o mapa envia `viewport` (verificável no DevTools → WS) e as entidades fora da área somem no próximo envio `full`.
- [ ] Cores mudam ao vivo quando um carro recebe oferta / é atribuído (verificável depois da W02, ou injetando eventos no teste).
- [ ] Derrubar o gateway (`kubectl -n rm delete pod -l app.kubernetes.io/name=gateway` ou equivalente) mostra `offline` e o painel volta a `live` sozinho com estado consistente.
- [ ] `useMapInstance`, `useEntityClick`, `useMapClick`, `rideApi`, `getToken`, `internalFetch`, `errorMessage` exportados e documentados com JSDoc curto.

## Como testar

```bash
cd web/panel
pnpm install
pnpm test            # vitest run
pnpm typecheck && pnpm lint

# contra o cluster (port-forwards do Tilt: rideapi 18082, gateway 18083, simulator 18084, worker 18085)
RIDEAPI_URL=http://localhost:18082 GATEWAY_WS_URL=ws://localhost:18083/ws \
SIMULATOR_URL=http://localhost:18084 WORKER_ADMIN_URL=http://localhost:18085 pnpm dev
# abrir http://localhost:3000

docker build -t ridematching/panel:dev .
docker run --rm -p 3000:3000 -e RIDEAPI_URL=http://host.docker.internal:18082 ridematching/panel:dev
```

## Armadilhas

- **`[lng, lat]` vs `{lat, lng}`**: MapLibre e GeoJSON usam `[lng, lat]`; os contratos usam objetos `{lat, lng}`. Converter num só lugar (`lib/geo.ts`).
- **Snapshot antes do WebSocket**: buscar o snapshot e depois conectar perde eventos do intervalo. A ordem é sempre WS → viewport → snapshot.
- **Aplicar evento durante `syncing`**: sem buffer, o snapshot sobrescreve um evento mais novo. Guarde e reaplique.
- **MapLibre no SSR**: importar `maplibre-gl` no topo de um módulo usado pelo servidor quebra o build/SSR. Carregue só no cliente e importe o CSS (`maplibre-gl/dist/maplibre-gl.css`).
- **Re-render por posição**: guardar posições num estado React que re-renderiza a árvore a cada mensagem trava a UI. Atualize a fonte GeoJSON fora do ciclo de render (assinatura do store + `requestAnimationFrame`).
- **`GATEWAY_WS_URL` é público**: é a URL que o **navegador** usa (port-forward `localhost:18083`), não a interna `gateway.rm.svc`.
- **Tokens expirados**: o JWT de dev vale 12 h; sem renovação, o painel aberto à noite falha de manhã com 401. O cache renova antes e o 401 invalida.
- **Server function que lança**: erros HTTP viram exceção genérica no cliente e se perde o código (`offer_lost`…). Devolva `ApiResult`.
- **Uso dos tiles OSM**: é para desenvolvimento leve; não faça prefetch agressivo nem aumente `maxzoom`.

## Notas do implementador

