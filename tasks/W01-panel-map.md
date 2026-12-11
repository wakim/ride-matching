---
id: W01
title: "Panel: scaffold, server-side API, live map"
track: web
status: review
assignee: W01-worker
depends_on: [F01]
contracts: [http-api.md, events.md, config.md]
---

## Context

The panel is the project's only interface (ADR-08): you play the role of passenger and driver, follow cars moving around Rio and see each ride event arrive live. It is a **TanStack Start** app (React + TypeScript + Vite) with **MapLibre GL** and OpenStreetMap raster tiles.

Two architecture rules shape the panel:

1. **The browser never sees `DEV_JWT_SECRET` or stored driver tokens.** Every call to the Ride API, the simulator and the worker admin goes through TanStack Start **server functions**, which obtain dev tokens on the server (`http-api.md#authentication-dev`).
2. **Real time comes directly from the Gateway over WebSocket**, and consistency comes from the (re)connection order: open WebSocket → send `viewport` → fetch snapshot → apply snapshot → apply stored events with `version` greater (`http-api.md#realtime-gateway-gateway`).

This task delivers the foundation: scaffold, server-side layer, WebSocket client, store with reconciliation, map with cars and passengers, and the panel Dockerfile. The rides/offers tabs (W02) and simulator/tests tabs (W03) come later, on top of the extension points defined here.

Milestone: M2 (GPS on the map).

## Objective
`http://localhost:3000` shows the Rio map with all cars and passengers in the viewport moving live, cars colored by status (snapshot + `ride-events`), connection indicator, and a sidebar with empty tabs ready for W02/W03.

## Scope

**In scope**

- TanStack Start scaffold in `web/panel` (pnpm, strict TypeScript, Vite, Vitest, ESLint).
- Environment variables and public configuration.
- Server-side layer: Ride API client with token cache (`ops` and per driver), generic client for simulator and worker, read server functions (`getPublicConfig`, `getSnapshot`, `getRide`).
- TypeScript types mirroring the contracts (`RideView`, `OfferView`, `Snapshot`, `Envelope`, payloads, `LocationItem` for positions, `SimConfig`).
- Gateway WebSocket client with the contract's reconnection order, heartbeat and backoff.
- Store (Zustand) and pure reconciliation (snapshot + events with `version` + dedupe by `event_id`).
- MapLibre map: OSM raster style, Rio center and bounds, car and passenger layers, `viewport` messages on move.
- Layout: map + sidebar with tabs (Rides, Offers, Simulator, Tests) and status bar.
- Extension points for W02/W03 (map context, click events, server-side helpers, toasts).
- `web/panel/Dockerfile` and `web/panel/.dockerignore`; `/healthz` route (owners: W01, CHANGES.md C26; the root `.dockerignore` belongs to F01).
- Vitest tests for reconciliation and the WebSocket client.

**Out of scope**

- Requesting a ride, offers, ride actions, mode (W02).
- Simulator controls and test scenarios (W03).
- Helm values, Service, port-forward and build in Tilt (I06 uses the Dockerfile from here with context `web/panel`, image `ridematching/panel:dev`).

## Files

Owner of `web/panel/**`, **except** the contents of `web/panel/src/features/rides/**` (W02) and `web/panel/src/features/sim/**` (W03). W01 creates only the stubs `src/features/rides/index.tsx` and `src/features/sim/index.tsx` (exported empty components), which W02/W03 replace.

Expected structure:

```
web/panel/
  package.json            scripts: dev, build, start, test, typecheck, lint
  pnpm-lock.yaml
  tsconfig.json           strict, paths "~/*" -> "src/*"
  vite.config.ts          TanStack Start + React plugin; Vitest config
  eslint.config.js
  Dockerfile
  .dockerignore
  src/
    router.tsx
    routes/
      __root.tsx          layout, loader with getPublicConfig, <Toaster/>
      index.tsx           map + sidebar
      healthz.ts          server route: 200 "ok"
    server/               ONLY runs on the server
      env.ts              reading and validation of env vars
      tokens.ts           dev token cache (ops and driver)
      rideapi.ts          rideApi<T>(path, opts) -> ApiResult<T>
      internal.ts         internalFetch('simulator' | 'worker', path, init)
      functions.ts        getPublicConfig, getSnapshot, getRide
    lib/
      contracts.ts        TS types for the contracts
      result.ts           ApiResult, error messages by code
      reconcile.ts        pure state functions
      reconcile.test.ts
      store.ts            Zustand (uses reconcile.ts)
      ws-client.ts        GatewayClient
      ws-client.test.ts
      clock.ts            serverNow() with hello offset
      geo.ts              Rio bbox, haversine (for W02)
      colors.ts           colors by status
    map/
      MapView.tsx         MapLibre (client only)
      map-context.tsx     MapProvider, useMapInstance, useMapClick, useEntityClick
      layers.ts           entity sources/layers
      style.ts            OSM raster style
    components/
      Sidebar.tsx         tabs
      StatusBar.tsx       connection, pod, counters
    features/
      rides/index.tsx     stub: export function RidesTab(), OffersTab()
      sim/index.tsx       stub: export function SimTab(), TestsTab()
```

## Specification

### 1. Stack and versions

- Node 22 LTS, pnpm (via `corepack`), TypeScript ≥ 5.6 with `strict: true`.
- `@tanstack/react-start` and `@tanstack/react-router` at the latest stable **v1** version; follow the project structure from the official documentation for the installed version (Vite plugin `tanstackStart()`, `createServerFn`, routes in `src/routes`). Record the exact version in "Implementer notes".
- `react` 19, `maplibre-gl` 4.x or 5.x, `zustand` 5, `sonner` (toasts), `vitest`.
- Production output for Node: use the Node target indicated by the version's documentation (e.g. Nitro with the `node-server` preset, which generates `.output/server/index.mjs`). The start command lives in `package.json` (`pnpm start`) and is the same one used in the Dockerfile.

### 2. Environment variables (`src/server/env.ts`)

From `config.md`:

| Variable | Default (in the cluster) | Use |
|---|---|---|
| `RIDEAPI_URL` | `http://rideapi.rm.svc:8080` | Ride API (server-side) |
| `GATEWAY_WS_URL` | `ws://localhost:18083/ws` | **public**: the browser connects here (gateway port-forward) |
| `SIMULATOR_URL` | `http://simulator.rm.svc:8080` | Simulator control API (W03) |
| `WORKER_ADMIN_URL` | `http://worker.rm.svc:9090` | `/debug/pause` (W03) |
| `PORT` | `3000` | HTTP port |

Read with `process.env` **only** in `src/server/**`. The browser receives only `{ gatewayWsUrl }` via `getPublicConfig()` in the root route loader. In local dev: `RIDEAPI_URL=http://localhost:18082 SIMULATOR_URL=http://localhost:18084 WORKER_ADMIN_URL=http://localhost:18085 pnpm dev`.

### 3. Server-side layer

**Tokens (`tokens.ts`)**

- `getToken(who: { role: 'ops' } | { role: 'driver'; id: number })`.
- Obtains via `POST {RIDEAPI_URL}/v1/dev/token` with body `{"role":"ops"}` or `{"role":"driver","id":42}` → `{"token"}`.
- In-process memory cache by key (`ops`, `driver:42`) until `exp - 10 min` (read `exp` by decoding the JWT payload, without verifying the signature). Concurrent requests for the same key share the same promise.
- `invalidate(who)` for retry on 401.

**Ride API (`rideapi.ts`)**

```ts
type ApiResult<T> =
  | { ok: true; status: number; data: T }
  | { ok: false; status: number; error: string; message: string };

rideApi<T>(path: string, opts: {
  method?: 'GET' | 'POST' | 'PUT';
  body?: unknown;
  headers?: Record<string, string>;      // e.g.: Idempotency-Key (W02)
  as: { role: 'ops' } | { role: 'driver'; id: number };
}): Promise<ApiResult<T>>
```

- Builds `Authorization: Bearer <token>`, `Content-Type: application/json`, 8 s timeout (`AbortSignal.timeout`).
- API error: the body is `{"error","message"}` → returns `ok:false` with those fields. Network/timeout error → `ok:false, status: 0, error: 'network'`. 204 response → `data: undefined`.
- 401 → invalidates the token and retries once.
- **Never throws** for HTTP errors: server functions return a serializable `ApiResult` so the client can decide the toast.

**Internal (`internal.ts`)**: `internalFetch(target: 'simulator' | 'worker', path, init)` with the same `ApiResult` shape, without a token (internal network).

**Server functions (`functions.ts`)** — all with `createServerFn`:

| Function | Method | Call | Return |
|---|---|---|---|
| `getPublicConfig()` | GET | — | `{ gatewayWsUrl }` |
| `getSnapshot()` | GET | `GET /v1/rides?status=active` as `ops` | `ApiResult<Snapshot>` |
| `getRide({ id })` | GET | `GET /v1/rides/{id}` as `ops` | `ApiResult<RideView>` |

W02 and W03 create their server functions inside their own folders using `rideApi`/`internalFetch`/`getToken`.

### 4. Types (`lib/contracts.ts`)

Mirror exactly `http-api.md` and `events.md` (snake_case as in the JSON):

- `LatLng`, `RideStatus` (`REQUESTED` … `NO_DRIVER`), `DriverStatus` (`AVAILABLE`, `OFFERED`, `ON_TRIP`, `OFFLINE`), `RideMode`.
- `RideView`, `OfferView`, `Snapshot { as_of_ms, rides, offers, drivers }`.
- `RideView` with `driver_id?`, `dist_m?`, `fare_cents?` optional (omitted when absent, never `null`; CHANGES.md C12); `OfferView { id, ride_id, driver_id, round, expires_at }` (`id = <ride_id>:<seq>`, C01).
- `Envelope<T> { event_id, type, ride_id, version, occurred_at, payload }` and a discriminated union by `type` with the 13 payloads from `events.md` (including `RideModeChanged { mode }`, C11; `DriverOffered` with `seq`, `round`, `distance_m`; `RideCancelled.driver_id?` optional).
- WS messages: `Hello { t:'hello', pod, server_time_ms }`, `Positions { t:'positions', ts_ms, items: PositionItem[], removed: string[], full }`, `RideEventMsg { t:'ride_event', event }`, `Pong`.
- `PositionItem { id, lat, lng, heading, speed_kmh, ride_id?, phase? }`. `id` is the full `entity_id` (`driver:42`, `passenger:7`) and `removed` lists `entity_id` without a position for more than 30 s (`http-api.md`, CHANGES.md C21). Centralize parsing in `parseEntityId()` (`{ kind, num }`).
- `SimConfig` (for W03).

### 5. State and reconciliation (`lib/reconcile.ts` + `lib/store.ts`)

**Pure** functions (no React, no WebSocket), tested in isolation:

```ts
interface RideState extends RideView { last_event_type?: string }
interface PanelState {
  rides: Record<string, RideState>;          // active
  finished: RideState[];                     // last 30 finished (newest first)
  offers: Record<string, OfferView & { seq?: number; distance_m?: number }>;  // PENDING
  driverStatus: Record<number, DriverStatus>; // only non-AVAILABLE (as in snapshot)
  positions: Record<string, PositionItem>;    // by entity_id
  seenEventIds: string[];                     // simple LRU, max. 5000
}
applySnapshot(s: PanelState, snap: Snapshot, buffered: Envelope[]): PanelState
applyEvent(s: PanelState, env: Envelope): PanelState
applyPositions(s: PanelState, msg: Positions): PanelState
```

`applyEvent`:

1. `event_id` already seen → no change.
2. Known ride (active or in `finished`) and `env.version <= ride.version` → no change.
3. Apply by type and record `version = env.version`, `updated_at = occurred_at`:

| Type | Effect on state |
|---|---|
| `RideCreated` | creates ride `REQUESTED` with `passenger_id`, `pickup`, `dest`, `mode: 'auto'`, `created_at = occurred_at` |
| `DriverOffered` | ride `MATCHING` (stays `REQUESTED` until the first offer, C10); `offers[offer_id] = {id, ride_id, driver_id, seq, round, expires_at, distance_m}`; `driverStatus[d] = 'OFFERED'` |
| `OfferExpired` / `OfferRejected` | removes the offer; removes `driverStatus[d]` **if** it is still `OFFERED` |
| `DriverAssigned` | ride `ASSIGNED`, `driver_id`; removes the offer; `driverStatus[d] = 'ON_TRIP'` |
| `DriverArrived` | `ARRIVED` |
| `TripStarted` | `IN_PROGRESS` |
| `TripCompleted` | `COMPLETED`, `dist_m`, `fare_cents`; removes `driverStatus[d]`; moves to `finished` |
| `RideCancelled` | `CANCELLED`; removes the ride's offers; removes `driverStatus[d]` if `driver_id` is present (field may be absent); moves to `finished` |
| `PassengerNoShow` | `NO_SHOW`; removes `driverStatus[d]`; moves to `finished` |
| `NoDriverFound` | `NO_DRIVER`; removes the ride's offers; moves to `finished` |
| `PaymentCaptured` | marks `paid_cents` on the ride (active or in `finished`) |
| `RideModeChanged` | `mode = payload.mode` (only source of the mode after the snapshot; C11) |

An **unknown** ride event that is not `RideCreated` (e.g., panel opened mid-ride and an event prior to the snapshot is not in the buffer): create the ride with the available fields and status derived from the type; if `pickup`/`dest` are missing, call `getRide` in the background (outside the pure function, in the store) to complete it.

`applySnapshot`: replaces `rides`, `offers`, and `driverStatus` with the snapshot (snapshot versions), keeps `positions` and `finished`, then applies `buffered` in arrival order with `applyEvent` (which already discards `version <=`).

`applyPositions`: `full: true` → replaces all positions with those from the batch (entities outside the viewport disappear); `full: false` → merges. In both cases, deletes the entities listed in `removed` (C21).

The Zustand store holds `PanelState` + `connection: { status: 'connecting' | 'syncing' | 'live' | 'offline', pod?, clockOffsetMs, lastEventAt? }` and exposes actions that only call the pure functions.

`lib/clock.ts`: `serverNow() = Date.now() + clockOffsetMs`, with `clockOffsetMs = hello.server_time_ms - Date.now()` (W02 uses it for the offer countdown).

### 6. WebSocket client (`lib/ws-client.ts`)

```ts
new GatewayClient({
  url,                            // gatewayWsUrl
  getViewport: () => BBox,        // [minLng, minLat, maxLng, maxLat]
  fetchSnapshot: () => Promise<ApiResult<Snapshot>>,   // server function
  onHello, onPositions, onSnapshot(snap, buffered), onEvent, onStatus,
  WebSocketImpl?, now?, setTimeout?                   // injection for tests
})
```

Sequence for each (re)connection, exactly in the order of `http-api.md`:

1. `status = 'connecting'`; open the WebSocket.
2. On `open`: send `{"t":"viewport","bbox":[...]}` with the current viewport (the Rio bbox if the map hasn't mounted yet). `status = 'syncing'`.
3. From here on, **store** every received `ride_event` in a buffer (max. 5000; overflowed → close and restart synchronization).
4. Call `fetchSnapshot()`. Failed → retry with backoff (1, 2, 4 s), keeping the buffer.
5. `onSnapshot(snapshot, buffer)` (the store calls `applySnapshot`), clear the buffer, `status = 'live'`; from then on each `ride_event` goes directly to `onEvent`.
6. `positions` are always applied, including during `syncing`.
7. `hello` updates `pod` and `clockOffsetMs`.

Resilience:

- `ping` every 15 s; if nothing arrives from the server (any message) for 35 s, close and reconnect.
- Reconnection with exponential backoff 500 ms → 10 s, jitter ±20 %, reset after 30 s in `live`.
- Every reconnection redoes steps 1–5 (new snapshot). `status = 'offline'` between attempts.
- explicit `close()` on unmount (without reconnecting).

Viewport: on the map's `moveend`, with a 300 ms debounce, send `viewport` with `map.getBounds()` limited to the Rio bbox (`minLng -43.80, minLat -23.08, maxLng -43.09, maxLat -22.74`). The next `positions` comes with `full: true`.

### 7. Map (`map/*`)

- MapLibre loaded **client-side only** (dynamic import in `useEffect` or client-only component); no `window` in SSR.
- Style (`style.ts`):

  ```ts
  { version: 8,
    sources: { osm: { type: 'raster', tiles: ['https://tile.openstreetmap.org/{z}/{x}/{y}.png'],
                      tileSize: 256, maxzoom: 19, attribution: '© OpenStreetMap contributors' } },
    layers: [{ id: 'osm', type: 'raster', source: 'osm' }] }
  ```

- `center: [-43.1729, -22.9068]` (MapLibre uses `[lng, lat]`), `zoom: 12`, `maxBounds: [[-43.85, -23.13], [-43.04, -22.69]]`, `NavigationControl`, visible attribution.
- A GeoJSON source `entities` with one feature per position (`properties: { id, kind, num, color, heading, ride_id, phase }`); layers `drivers` (circle, radius 5–7 depending on zoom, white border) and `passengers` (circle, radius 4); label with the car number from zoom 15 onward (`symbol`, optional).
- `setData` at most once per `requestAnimationFrame` and only when `positions`, `driverStatus`, or `rides` changed (selective store subscription). Do not use `maplibregl.Marker` DOM per entity (700+ markers).
- Colors (`colors.ts`):

| Entity / state | Rule | Color |
|---|---|---|
| available car | no entry in `driverStatus` | `#16a34a` |
| car with offer | `OFFERED` | `#f59e0b` |
| car heading to pickup | `ON_TRIP` and (`phase == 'pickup'` or ride `ASSIGNED`/`ARRIVED`) | `#2563eb` |
| car on trip | `ON_TRIP` and (`phase == 'trip'` or ride `IN_PROGRESS`) | `#7c3aed` |
| offline car | `OFFLINE` | `#6b7280` |
| stationary passenger | no active ride | `#0ea5e9` |
| passenger with request | active ride with that `passenger_id` in `REQUESTED`…`ARRIVED` | `#ef4444` |
| passenger on trip | `phase == 'trip'` | `#7c3aed`, radius 3 |

  Fixed legend in the map corner.
- `map-context.tsx` (extension for W02/W03):
  - `MapProvider` / `useMapInstance(): maplibregl.Map | null` (for features to add their own sources and layers, e.g., pickup/destination markers).
  - `useEntityClick(handler: (e: { id: string; kind: 'driver' | 'passenger'; num: number; lngLat: LatLng }) => void)` — click on the `drivers`/`passengers` layers.
  - `useMapClick(handler: (lngLat: LatLng) => void)` — click outside entities.
  - `pointer` cursor over entities; simple popup on hover with id, status, and speed.

### 8. Layout

- Map filling the screen; fixed sidebar on the right (≈ 420 px) with tabs **Rides**, **Offers**, **Simulator**, **Tests** (components imported from `features/rides` and `features/sim`; in stubs, a "coming soon" text).
- Status bar: connection state (`live` green, `syncing` yellow, `offline` red), gateway `pod`, number of cars/passengers in the viewport, active rides, age of the last event.
- `<Toaster />` (sonner) in the root layout; `lib/result.ts` exports `errorMessage(code)` with Portuguese messages for the codes in `http-api.md` (`unauthorized`, `forbidden`, `invalid_query`, `dependency_unavailable`, `invalid_body`, `missing_idempotency_key`, `outside_area`, `not_found`, `not_your_offer`, `offer_not_current`, `offer_lost`, `invalid_state`, `too_far`, `no_position`, `network`; generic ones from CHANGES.md C19), for W02/W03 to reuse.

### 9. Dockerfile (`web/panel/Dockerfile`)

Multi-stage, context `web/panel`:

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

(Adjust the output directory and the command if the TanStack Start version generates another entrypoint; keep an equivalent `pnpm start`.) `.dockerignore`: `node_modules`, `.output`, `dist`, `.vinxi`, `coverage`. Route `GET /healthz` → `200 ok` for the I06 probes.

## Metrics and logs

The panel does not expose `/metrics`. Server logs (stdout, simple JSON `{"level","msg","path","status","ms"}`) for each server-side call to the Ride API/simulator/worker, **without** tokens. In the browser, `console.debug` of `GatewayClient` transitions (behind `localStorage.debug = 'panel'`).

## Acceptance criteria

- [x] `pnpm install && pnpm typecheck && pnpm lint && pnpm test && pnpm build` pass in `web/panel`.
- [x] `docker build -t ridematching/panel:dev web/panel` generates an image that comes up with `docker run -p 3000:3000` and responds on `/healthz`.
- [x] No `process.env` outside `src/server/**`; `DEV_JWT_SECRET` does not appear in the code; tokens never reach the browser (verifiable in DevTools: no server function response contains `token`).
- [x] Tests for `reconcile.ts`: snapshot + buffer (event with `version` ≤ snapshot discarded, higher applied); dedupe by `event_id`; each of the 13 types produces the table state (including `RideModeChanged` → `mode`); a ride that finishes goes to `finished`; an event for an unknown ride creates the ride; `OfferExpired` does not "release" a car that is already `ON_TRIP` for another ride; `applyPositions` with `full` true/false and with `removed` deleting entities; `RideView` without `driver_id`/`dist_m`/`fare_cents` accepted.
- [x] Tests for `ws-client.ts` with a fake WebSocket: order `open → viewport enviado → fetchSnapshot chamado → onSnapshot com os eventos recebidos no meio`; events that arrive before the snapshot do not go to `onEvent`; reconnection redoes the sequence; a 35 s timeout without messages closes and reconnects.
- [x] Map centered on `-22.9068, -43.1729`, zoom 12, OSM tiles with attribution; cars and passengers appear and move with the M2 cluster running.
- [x] Moving the map sends `viewport` (verifiable in DevTools → WS) and entities outside the area disappear on the next `full` send.
- [x] Colors change live when a car receives an offer / is assigned (verifiable after W02, or by injecting events in the test).
- [x] Taking down the gateway (`kubectl -n rm delete pod -l app.kubernetes.io/name=gateway` or equivalent) shows `offline` and the panel returns to `live` on its own with consistent state.
- [x] `useMapInstance`, `useEntityClick`, `useMapClick`, `rideApi`, `getToken`, `internalFetch`, `errorMessage` exported and documented with short JSDoc.

## How to test

```bash
cd web/panel
pnpm install
pnpm test            # vitest run
pnpm typecheck && pnpm lint

# against the cluster (Tilt port-forwards: rideapi 18082, gateway 18083, simulator 18084, worker 18085)
RIDEAPI_URL=http://localhost:18082 GATEWAY_WS_URL=ws://localhost:18083/ws \
SIMULATOR_URL=http://localhost:18084 WORKER_ADMIN_URL=http://localhost:18085 pnpm dev
# open http://localhost:3000

docker build -t ridematching/panel:dev .
docker run --rm -p 3000:3000 -e RIDEAPI_URL=http://host.docker.internal:18082 ridematching/panel:dev
```

## Pitfalls

- **`[lng, lat]` vs `{lat, lng}`**: MapLibre and GeoJSON use `[lng, lat]`; the contracts use `{lat, lng}` objects. Convert in a single place (`lib/geo.ts`).
- **Snapshot before WebSocket**: fetching the snapshot and then connecting loses events from the interval. The order is always WS → viewport → snapshot.
- **Applying an event during `syncing`**: without a buffer, the snapshot overwrites a newer event. Store it and reapply.
- **MapLibre in SSR**: importing `maplibre-gl` at the top of a module used by the server breaks the build/SSR. Load it only on the client and import the CSS (`maplibre-gl/dist/maplibre-gl.css`).
- **Re-render on position**: storing positions in React state that re-renders the tree on every message freezes the UI. Update the GeoJSON source outside the render cycle (store subscription + `requestAnimationFrame`).
- **`GATEWAY_WS_URL` is public**: it is the URL that the **browser** uses (port-forward `localhost:18083`), not the internal `gateway.rm.svc`.
- **Expired tokens**: the dev JWT is valid for 12 h; without renewal, the panel opened at night fails in the morning with 401. The cache renews beforehand and the 401 invalidates.
- **Server function that throws**: HTTP errors become a generic exception on the client and the code is lost (`offer_lost`…). Return `ApiResult`.
- **Use of OSM tiles**: it is for light development; do not do aggressive prefetching or increase `maxzoom`.

## Implementer notes

### Versions and structure (installed 2026-12-11)

- `@tanstack/react-start` 1.170.1 (latest stable v1), `@tanstack/react-router` 1.171.0, `react`/`react-dom` 19.3.1, `vite` 8.4.2, `@vitejs/plugin-react` 6.3.1, `nitro` 3.0.261211-rc (only published preset that gives the Node target), `maplibre-gl` 5.24.1, `zustand` 5.1.0, `sonner` 2.0.8, `vitest` 5.1.2, `typescript` 5.9.3 (strict), `eslint` 9.39.5.
- Followed the current official build-from-scratch structure for this version: `tanstackStart()` from `@tanstack/react-start/plugin/vite`, then `nitro()` and `viteReact()` in that order; `createServerFn` with `.validator(...).handler(...)`; file routes in `src/routes`; server routes use `createFileRoute(...)({ server: { handlers: { GET } } })`; Node output is `.output/server/index.mjs` and `pnpm start` runs it. `resolve.tsconfigPaths: true` enables `~/*`.

### Decisions and deviations

- Added two client-side helper modules not in the expected tree: `src/lib/public-config.tsx` (React context for the loader's `{gatewayWsUrl}`) and `src/lib/gateway-provider.tsx` (owns the GatewayClient lifecycle and exposes it to the map). Both are extension points for W02/W03.
- Committed `src/routeTree.gen.ts` (generated by Start) so `pnpm typecheck` works on a clean checkout without running `pnpm dev` first.
- pnpm 12's supply-chain policy auto-created `web/panel/pnpm-workspace.yaml` with three `minimumReleaseAgeExclude` entries (h3, nitro, srvx — all published on 2026-12-11). The Dockerfile therefore copies that file in addition to `package.json`/`pnpm-lock.yaml`; without it, `pnpm install --frozen-lockfile` in the container fails `ERR_PNPM_MINIMUM_RELEASE_AGE_VIOLATION`. This is the only deviation from the Dockerfile snippet in the task.
- `pnpm approve` reports two non-blocking "packages awaiting approval" notices for `@tanstack/react-router`/`@tanstack/react-start` (skills metadata); installs and builds pass.
- `GatewayClient` has two extra injectable options (`clearTimeout`, `random`) beyond the task's list, used by the fake-timer tests to make jitter deterministic; production defaults are the globals.
- Rides created from unknown partial events are marked `incomplete`; the store calls `getRide` in the background to fill missing fields. `driverStatus` for `RideCancelled`/`PassengerNoShow`/`TripCompleted` is removed as the task's table specifies; `OfferExpired`/`OfferRejected` only remove a status that is still `OFFERED`.
- The map's GeoJSON source is updated through a selective Zustand subscription plus `requestAnimationFrame` (no per-entity DOM markers). MapLibre itself is dynamically imported inside `useEffect`; only its CSS is imported statically.

### Verification performed

- `pnpm install`, `pnpm typecheck`, `pnpm lint`, `pnpm test` (22 tests, 2 files) and `pnpm build` all pass in `web/panel`.
- `podman build -t ridematching/panel:dev .` from `web/panel` succeeds; `podman run --rm -p 3101:3000 ridematching/panel:dev` answers `GET /healthz` with `200 ok`. The same was checked against the production Node server and against `pnpm dev` (SSR page renders the panel and `/healthz` answers `ok`).
- `process.env` occurs only in `src/server/env.ts`; `DEV_JWT_SECRET` does not appear anywhere; no client-side module references `token`.

### Open items for the reviewer / cluster smoke test

- Acceptance items that need the M2 cluster (cars moving on the map, `viewport` frame in DevTools → WS, live colour changes after W02, recovery after deleting a gateway pod) cannot be exercised in this worktree: no cluster, Ride API or gateway is running here. The corresponding code paths are implemented and covered as far as possible by the reconcile/WS unit tests; please verify them when the cluster is up.
- Review the Dockerfile's extra `pnpm-workspace.yaml` COPY and the committed `routeTree.gen.ts` (generated file, eslint/tsc-nocheck).
