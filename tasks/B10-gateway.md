---
id: B10
title: Realtime Gateway (WebSocket)
track: backend
status: review
assignee: "subagent-B10"
depends_on: [F02]
contracts: [http-api.md, events.md, kafka.md, config.md]
---

## Context

The dashboard (W01/W02) shows moving cars and the live ride cycle over a WebSocket at `GET /ws`. The Gateway is that server: each pod consumes **all** of the `locations` topic and **all** of `ride-events` with its own consumer group (`gateway-<POD_NAME>`, ADR-07), keeps in memory the last position of each entity and, every `GATEWAY_PUSH_MS`, sends each client only the entities in its viewport that changed. Ride events go to all clients, without filtering, deduplicated by `event_id`.

The Gateway runs as a **StatefulSet** with 2 fixed replicas (`gateway-0`, `gateway-1`), so that the group `gateway-<POD_NAME>` is the same after a restart and orphan groups do not accumulate (`config.md`, `kafka.md`, `CHANGES.md` C20); an operator. Losing positions is acceptable (the next one arrives in 2 s); losing ride events is not desirable, but the dashboard recovers from the snapshot on reconnect (`http-api.md`, reconnection order).

## Objective

`gateway` binary with `GET /ws` implementing the protocol from `http-api.md` (`hello`, `viewport`, `positions`, `ride_event`, `ping`/`pong`), per-pod Kafka consumption starting at `latest`, viewport filtering, periodic incremental sending with `removed` for stale entities (C21), origin checking via `GATEWAY_ALLOWED_ORIGINS` (C20), deduplicated event broadcast and slow-client handling.

## Scope

**In scope**

- `cmd/gateway/main.go`.
- `internal/gateway`: consumer, position state, event dedup, client hub, protocol, slow client, metrics.
- DLQ for `ride-events` for messages that do not decode (`kafka.md`).
- Unit and integration tests (Redpanda + real WebSocket client).

**Out of scope**

- Dashboard (W01).
- Authentication (no auth in dev).
- Pub/sub between pods (ADR-07: each pod reads everything).
- Deployment: StatefulSet, `POD_NAME` via Downward API and env in the chart (I06).

## Files

You may create/modify:

- `cmd/gateway/main.go`
- `internal/gateway/**`
- Minimal additions to `go.mod`/`go.sum`.

Suggested layout:

```
internal/gateway/
  protocol.go       // message types (client->server and server->client)
  positions.go      // Store: last position per entity, "dirty" set, expiration
  viewport.go       // BBox, Contains, parse/validation
  dedup.go          // thin wrapper around kafkax.Deduper (F02): LRU of event_id + last version per ride_id
  consumer.go       // franz-go client: locations + ride-events, DLQ
  hub.go            // client registry, ride_event broadcast, positions ticker
  client.go         // connection: read loop, write loop, queues, slow client
  server.go         // /ws handler (Accept, origin)
  metrics.go
  *_test.go
  gateway_integration_test.go   // //go:build integration
```

## Specification

### Configuration

Common: `SERVICE_NAME` (`gateway`), `HTTP_ADDR` (`:8080`), `ADMIN_ADDR`, `LOG_LEVEL`, `KAFKA_BROKERS`, `DEV_MODE`, `OTEL_EXPORTER_OTLP_ENDPOINT`, `POD_NAME` (common to all pods, Downward API; `config.Common.PodName`, with fallback to `os.Hostname()` from F01).
Specific (`config.md`):

| Variable | Default | Usage |
|---|---|---|
| `GATEWAY_PUSH_MS` | `1000` | position send interval |
| `GATEWAY_ALLOWED_ORIGINS` | `*` with `DEV_MODE=true`, otherwise empty | origins accepted on the WebSocket, comma-separated (C20) |
| `GATEWAY_STALE_S` | `30` | entity without a position for longer than this becomes `removed` (C21) |

Internal constants:

| Constant | Value | Usage |
|---|---|---|
| group | `"gateway-" + POD_NAME` | consumer group per pod |
| `dedupSize` | `10000` | LRU of `event_id` (`kafka.md`; `kafkax.NewDeduper(10000)`) |
| `rideVersionSize` | `10000` | LRU of last `version` per `ride_id` |
| `rideQueueCap` | `256` | `ride_event` queue per client |
| `writeTimeout` | `5s` | writing one message to the socket |
| `readLimit` | `8 KiB` | maximum client message size |
| `keepalive` | `30s` | WebSocket protocol ping (`conn.Ping`) |

### Kafka Consumption (`consumer.go`)

```go
kgo.SeedBrokers(...),
kgo.ConsumerGroup("gateway-" + podName),
kgo.ConsumeTopics("locations", "ride-events"),
kgo.ConsumeResetOffset(kgo.NewOffset().AtEnd()),   // latest
// autocommit (franz-go default): losing positions is acceptable (kafka.md)
```

Loop:

```text
for:
  fetches = cl.PollFetches(ctx)
  if closed: return
  fetches.EachRecord(rec):
    switch rec.Topic:
      "locations":
         it, err = json.Unmarshal(LocationItem)
         if err: rm_gateway_bad_messages_total{topic="locations"}++; continue   # only logs, no DLQ
         store.Upsert(it, now)
      "ride-events":
         env, err = json.Unmarshal(Envelope)   # also keep the raw envelope bytes
         if err: dlq(rec, err); continue
         if dedup.Seen(env.EventID) : rm_gateway_ride_events_total{result="duplicate"}++; continue
         if env.Version <= versions.Last(env.RideID): rm_gateway_ride_events_total{result="stale"}++; continue
         dedup.Add(env.EventID); versions.Set(env.RideID, env.Version)
         hub.BroadcastRideEvent(rawEnvelope)
         rm_gateway_ride_events_total{result="forwarded"}++
```

- Dedup by `event_id` + `version ≤ last seen` is required for every `ride-events` consumer (`kafka.md`); use the `kafkax.Deduper` from F02 (separating `duplicate` from `stale` in the metric, if `Deduper` exposes the reason; otherwise count both as `duplicate`). Use the `event_id` header if the body does not decode the field, but prefer the one from the envelope.
- DLQ: produce to `ride-events.dlq` with the same key and value, original headers + `error` (error message). Produce asynchronously with logging on failure (do not block consumption). Each pod sends its own copy; this is acceptable.
- A single consumption goroutine; `Store` and `dedup` are accessed by it and by the ticker, so they are protected by a mutex.

### Position State (`positions.go`)

```go
type Position struct {
    ID       string   // entity_id, e.g.: "driver:42"
    Lat, Lng float64
    Heading  float64
    SpeedKmh float64
    RideID   string   // omitted from JSON if empty
    Phase    string   // omitted from JSON if empty
    seq      int64
    seenAt   time.Time
    version  uint64   // global change counter (tick in which it changed)
}

type Store struct {
    mu       sync.RWMutex
    byID     map[string]*Position
    dirty    map[string]struct{}   // changed since the last tick
}
func (s *Store) Upsert(it events.LocationItem, now time.Time)    // ignores if it.Seq <= current seq (redelivery)
func (s *Store) TakeDirty() map[string]Position                 // copies and clears the dirty set
func (s *Store) InBBox(b BBox) []Position                        // for full send
func (s *Store) Expire(now time.Time) []Position                 // removes seenAt < now-GATEWAY_STALE_S and returns the removed ones (last position)
```

### Viewport (`viewport.go`)

`bbox: [minLng, minLat, maxLng, maxLat]` (contract order). Valid if it has 4 finite numbers, `minLng < maxLng`, `minLat < maxLat`, longitudes in [-180,180] and latitudes in [-90,90]. Invalid → ignore the message, `rm_gateway_client_messages_total{t="viewport",result="invalid"}++`, `debug` log. `Contains(lat,lng)` with inclusive edges. Do not handle the antimeridian.

### Protocol (`protocol.go`)

Client → server (`t` field):

| `t` | Fields | Effect |
|---|---|---|
| `viewport` | `bbox` | replaces the client's viewport and sets `needFull = true` |
| `ping` | — | enqueues `{"t":"pong"}` |
| other | — | ignored (`result="unknown"`) |

Server → client:

```json
{"t":"hello","pod":"gateway-0","server_time_ms":1765400000000}
{"t":"positions","ts_ms":1765400001000,"full":false,
 "items":[{"id":"driver:42","lat":-22.97,"lng":-43.18,"heading":174,"speed_kmh":38.5,"ride_id":"0b7c…","phase":"trip"}],
 "removed":["passenger:7"]}
{"t":"ride_event","event":{ ...Envelope exactly as it came from Kafka... }}
{"t":"pong"}
```

- `items[].id` and `removed[]` are the full `entity_id` (`driver:42` / `passenger:7`) (C21).
- `removed` lists entities without a position for more than `GATEWAY_STALE_S` (30 s); always present, `[]` when empty. Use the `api.PositionsMessage` type from F02.
- `ride_id`/`phase` with `omitempty`; no field is output as `null` (C12).
- `ride_event.event` is the raw envelope (`json.RawMessage`); serialize the message once and reuse the bytes for all clients.

### Client and Hub (`client.go`, `hub.go`)

```go
type Client struct {
    conn      *websocket.Conn
    mu        sync.Mutex
    viewport  *BBox          // nil until the first viewport: does not receive positions
    needFull  bool
    rideQ     chan []byte    // capacity rideQueueCap: ride_event, hello, pong
    posSlot   chan []byte    // capacity 1: at most ONE pending positions message
    closeOnce sync.Once
}
```

Connection (`server.go`):

```text
ServeWS(w, r):
  opts = websocket.AcceptOptions{}
  origins = GATEWAY_ALLOWED_ORIGINS (default "*" if DEV_MODE, otherwise "")   # C20
  if origins == "*": opts.InsecureSkipVerify = true # any origin
  elif origins != "": opts.OriginPatterns = split(origins, ",")   # accepted hosts, e.g.: localhost:3000
  # empty: default coder/websocket check (Origin == Host)
  conn, err = websocket.Accept(w, r, &opts); if err: return
  conn.SetReadLimit(readLimit)
  c = newClient(conn); hub.Register(c); gauge rm_gateway_connections++
  c.rideQ <- hello{pod, server_time_ms: now}
  go c.writeLoop(ctx); go c.keepalive(ctx)          # conn.Ping every 30 s; failed -> close
  c.readLoop(ctx)                                   # blocks until error/closure
  hub.Unregister(c); gauge--; conn.CloseNow()
```

Write loop: prioritizes ride events.

```text
writeLoop:
  for:
    select ctx.Done(): return
    msg = <-rideQ:            write(msg, writeTimeout)
    default:
       select msg = <-rideQ: write   |   msg = <-posSlot: write   |   ctx.Done()
    write error -> conn.CloseNow(), return
    write timeout -> slow_client_closes{reason="write_timeout"}++; close(StatusPolicyViolation), return
```

Positions ticker (in the hub, every `GATEWAY_PUSH_MS`):

```text
tick(now):
  gone = store.Expire(now)                                              # no position for > GATEWAY_STALE_S
  dirty = store.TakeDirty()
  for c in clients:
     if c.viewport == nil: continue
     if c.needFull: items = store.InBBox(*c.viewport); removed = []; full = true   # even if empty: sends full with items=[]
     else: items = [p in dirty if c.viewport.Contains(p)]
           removed = [p.ID for p in gone if c.viewport.Contains(p)]     # last known position in the viewport
           full = false
           if len(items) == 0 and len(removed) == 0: continue
     msg = marshal(positions{ts_ms: now, full, items, removed})
     select c.posSlot <- msg:  c.needFull = false (if it was full)
     default:                                         # client has not drained the previous one yet
         rm_gateway_dropped_total{kind="positions"}++
         c.needFull = true                            # next time sends everything from the viewport to recover
                                                      # (full replaces the dashboard state, so lost removed entries do not matter)
```

Ride event broadcast:

```text
BroadcastRideEvent(raw):
  msg = marshal({t:"ride_event", event: raw})  # once
  for c in clients:
     select c.rideQ <- msg: ok
     default:                                   # event queue full: client too slow
        rm_gateway_slow_client_closes_total++
        c.close(websocket.StatusTryAgainLater, "slow client")   # 1013; the dashboard reconnects and rebuilds the snapshot
```

Slow client rules:

1. Positions are disposable: there is never more than one `positions` pending per client; if the previous one did not go out, the new one is discarded and the next send is `full`.
2. Ride events are never silently discarded: if the `ride_event` queue (cap 256) fills up, the connection is closed with 1013. The dashboard reopens the socket and applies the snapshot (`http-api.md`).
3. `write` with a 5 s timeout; timed out → closes the connection.
4. `pong` and `hello` use `rideQ` (order preserved with the events).

### `main.go`

```text
cfg := config.Load()       # common (DEV_MODE, POD_NAME) + GATEWAY_PUSH_MS, GATEWAY_ALLOWED_ORIGINS, GATEWAY_STALE_S
log, otel
cl := kafkax client (consumer group "gateway-"+pod, + producer for DLQ)
hub := gateway.NewHub(store, pushEvery, metrics, log); go hub.Run(ctx)   # ticker
go consumer.Run(ctx)
mux.Handle("GET /ws", gateway.NewServer(hub, devMode, pod, ...))
admin readyz: Kafka client with assigned partitions / Ping ok
<-SIGTERM:
  readyz -> 503
  stop accepting (srv.Shutdown does not close hijacked WebSockets!)
  hub.CloseAll(websocket.StatusGoingAway, "shutdown")    # 1001
  stop consumer; cl.Close()   # final autocommit
  admin.Shutdown; otel shutdown   # total ≤ 20 s
```

## Metrics and logs

Label `service="gateway"`.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `rm_gateway_connections` | gauge | — | Open WebSockets |
| `rm_gateway_connections_total` | counter | — | accepted connections |
| `rm_gateway_messages_sent_total` | counter | `t` = `hello` \| `positions` \| `ride_event` \| `pong` | messages written |
| `rm_gateway_client_messages_total` | counter | `t`, `result` = `ok` \| `invalid` \| `unknown` | messages received |
| `rm_gateway_dropped_total` | counter | `kind` = `positions` | sends dropped due to slow client |
| `rm_gateway_slow_client_closes_total` | counter | `reason` = `ride_queue_full` \| `write_timeout` | connections closed due to slowness |
| `rm_gateway_ride_events_total` | counter | `result` = `forwarded` \| `duplicate` \| `stale` \| `dlq` | events from `ride-events` |
| `rm_gateway_location_records_total` | counter | — | positions consumed |
| `rm_gateway_bad_messages_total` | counter | `topic` | messages that do not decode |
| `rm_gateway_entities` | gauge | — | entities in the `Store` |
| `rm_gateway_push_duration_seconds` | histogram | — | duration of one push tick |
| `rm_gateway_push_items` | histogram | — | items per `positions` message |

Logs: `info` on connection/disconnection (`remote_addr`, reason, duration); `warn` on closure due to slowness and sending to DLQ; `debug` for invalid viewport. Nothing per position.

## Acceptance criteria

- [ ] `go build ./cmd/gateway` and lint pass; `go test ./internal/gateway/...` passes without Docker.
- [ ] Unit `Store`: `Upsert` with `seq` less than or equal does not change the position or mark dirty; `TakeDirty` clears the set; `Expire` removes and returns entities with no position for > `GATEWAY_STALE_S` (30 s).
- [ ] Ticker unit, `removed` (C21): an entity in the viewport that stops sending positions appears in `removed` (with the full `entity_id`) on the first tick after 30 s, exactly once; a stopped entity outside the viewport does not appear; `removed` is `[]` (never `null`) when empty and in `full` sends.
- [ ] `viewport` unit: parsing and validation (invalid ones ignored), `Contains` with boundaries.
- [ ] Dedup unit: same `event_id` 2× → 1 broadcast; `version` less than or equal to the last one for the ride → discarded; LRU limits to 10 000.
- [ ] Ticker unit (with manual clock/tick, without Kafka): a client without a viewport does not receive `positions`; after `viewport`, the next send has `full=true` and all entities inside the bbox (and only them); subsequent sends bring only those that changed inside the bbox; a tick with no changes sends nothing.
- [ ] Slow client unit (fake connection that blocks writing): accumulated `positions` → dropped with `rm_gateway_dropped_total{kind="positions"}` and the next send after unblocking is `full=true`; `ride_event` queue full → connection closed with status 1013 and `rm_gateway_slow_client_closes_total` incremented; events are never discarded without closing.
- [ ] Integration (`//go:build integration`, Redpanda; the test creates `locations`, `ride-events` and `ride-events.dlq`; server via `httptest` + `github.com/coder/websocket` client): on connecting, `hello` arrives with `pod` and `server_time_ms`; `ping` → `pong`.
- [ ] Integration: with the gateway already consuming (latest), produce positions inside and outside the viewport → the client receives only those inside, with `id` = `entity_id`, within ≤ 2 × `GATEWAY_PUSH_MS` (use `GATEWAY_PUSH_MS=200` in the test).
- [ ] Integration: a produced `ride-events` arrives as `ride_event` to **two** connected clients, with the envelope identical to the one produced; the same record produced twice (same `event_id`) arrives once.
- [ ] Integration: an invalid message in `ride-events` goes to `ride-events.dlq` with an `error` header; consumption continues.
- [ ] Integration (C20): with `DEV_MODE=false` and empty `GATEWAY_ALLOWED_ORIGINS`, a handshake with `Origin: http://evil.example` is refused (403); with `GATEWAY_ALLOWED_ORIGINS=localhost:3000`, `Origin: http://localhost:3000` is accepted and `http://evil.example` is refused; with `DEV_MODE=true` without the variable (default `*`), any origin is accepted.
- [ ] The consumer group used is `gateway-<POD_NAME>` (verify with `kadm.ListGroups` in the test) and starts at `latest` (messages prior to start do not reach the client); restarting with the same `POD_NAME` reuses the group (no new group appears).
- [ ] SIGTERM closes the WebSockets with 1001 and the process exits in ≤ 20 s.
- [x] Metrics from the table exposed at `/metrics`.

## How to test

```bash
go test ./internal/gateway/...
go test -tags integration ./internal/gateway/...
make lint

# manual:
KAFKA_BROKERS=localhost:9092 DEV_MODE=true DEV_JWT_SECRET=dev POD_NAME=gateway-0 OTEL_EXPORTER_OTLP_ENDPOINT= go run ./cmd/gateway
websocat ws://localhost:8080/ws
> {"t":"viewport","bbox":[-43.80,-23.08,-43.09,-22.74]}
> {"t":"ping"}
curl -s localhost:9090/metrics | grep rm_gateway_
```

## Pitfalls

- **bbox order.** `[minLng, minLat, maxLng, maxLat]` — longitude first, as in MapLibre. Swapping them makes the filter return empty.
- **One goroutine writing per connection.** `coder/websocket` does not allow safe concurrent writes on the same message; everything goes through `writeLoop`.
- **Blocking the Kafka consumer on a slow client.** Broadcast must never block: use `select` with `default`.
- **Serializing the same event per client.** Do `json.Marshal` once per event/client tick; with hundreds of entities this matters.
- **`srv.Shutdown` does not close hijacked connections.** Close the WebSockets explicitly through the hub.
- **`latest` + group per pod.** In tests, wait for the group to have partitions assigned before producing, otherwise messages are skipped (this is the correct behavior, but it makes the test flaky). Use an `OnPartitionsAssigned` callback or poll `kadm.DescribeGroups`.
- **Version map growing without bound.** Use an LRU for `ride_id → version` as well.
- **Random `POD_NAME`.** With a Deployment (pod name with hash), each restart would create a new group; hence StatefulSet (C20). In local testing, pin `POD_NAME`.
- **`removed` vs. expiration in the panel.** The panel deletes markers based on `removed`; do not rely on the client expiring on its own.
- **`needFull` with an empty viewport.** Send `full=true, items=[]` so the panel clears markers outside the area.
- **Reading protocol `ping` vs. JSON `ping`.** `conn.Ping` (keepalive) is a control frame; the contract's `{"t":"ping"}` is a data message and responds with `{"t":"pong"}`. They are different things; implement both.
- **`CloseRead`.** Do not use `conn.CloseRead` (the client sends `viewport`/`ping`); the dedicated read loop is what processes control frames and keeps `Ping` working.

## Implementer notes

### Decisions

- **Scope**: production code only. Automated tests are out of the repository policy (AGENTS.md), so the unit/integration criteria were not delivered as tests; the behavior they describe is implemented.
- `Store` receives `GATEWAY_STALE_S` in `NewStore` so `Expire(now)` decides without global state. `Upsert` ignores `seq <= current` (redelivery) and `Expire` also removes the entity from the dirty set.
- `dedup.go` wraps `kafkax.Deduper`. That type does not expose whether it rejected by repeated `event_id` or by `version <= last`, so both increment `rm_gateway_ride_events_total{result="duplicate"}`; the `stale` label exists in the contract but is never emitted (allowed by the task).
- `ride_event` is not re-encoded: `protocol.go` concatenates `{"t":"ride_event","event":` + the raw Kafka value + `}`, so every client receives the envelope byte-for-byte as it came from `ride-events`.
- `client.closeWith` starts the close handshake in a goroutine: `coder/websocket`'s `Close` performs the full handshake and must never block the broadcast. The `slow_client_closes` counter is incremented only by the call that starts the close (`sync.Once`), so a full queue does not count once per event.
- `posSlot` (cap 1) holds at most one pending positions message. Every viewport change bumps `viewportGen`; a full send only clears `needFull` when the generation did not change, so a viewport received while a full message is being built is not lost. A dropped send sets `needFull = true` to recover with a `full` message.
- Origin handling lives in `NewServer`: `*` -> `InsecureSkipVerify`, a list -> `OriginPatterns`, empty -> the `coder/websocket` default (Origin must match Host). `GATEWAY_ALLOWED_ORIGINS` defaults to `*` only with `DEV_MODE=true`.
- Unknown client message types are counted with `t="unknown"` instead of the arbitrary client string, to keep label cardinality bounded.
- `/readyz` returns 503 once the signal context is canceled, before the admin server stops.
- Shutdown: signal -> `http.Server.Shutdown` (does not touch hijacked connections) plus `hub.CloseAll(1001)`; the context is canceled explicitly after `httpx.Run` returns so the consumer stops even when the server failed on its own; then `wg.Wait`, `cl.Flush`, `cl.Close` (final autocommit) and OTel shutdown. The `CloseAll` wait is bounded (10 s).
- `go.mod`/`go.sum`: added `github.com/coder/websocket v1.8.16`.

### Deviations

- No tests were written (repository policy); see below.
- `rm_gateway_ride_events_total{result="stale"}` is never emitted (see Decisions).
- On a write timeout `coder/websocket` force-closes the connection when the write context expires, so `close(StatusPolicyViolation)` is best effort; the `write_timeout` metric is still counted.

### Not delivered (test-only criteria)

Criteria 2-11, 13 and 14 are unit/integration tests: not delivered (no-tests policy, and no Docker/Redpanda in this environment). Criterion 12 (origins) has no automated test either, but was verified manually (see Validation). Criterion 1's `go test` part has no test files; build and lint pass. Criterion 14 (SIGTERM closes with 1001) was not verified on Windows.

### Validation

- `go build ./...`, `go vet ./...`: clean. `golangci-lint run`: 0 issues (pre-existing CRLF checkouts were normalized with gofmt locally; no content change).
- Manual WebSocket check without Kafka: `hello` carries `pod` and `server_time_ms`; `ping` -> `pong`; an invalid viewport is counted `invalid` and nothing is sent without a viewport; after a valid viewport the next send is `full=true, items=[], removed=[]`; `/metrics` exposes the `rm_gateway_*` collectors with `service="gateway"`.
- Manual origin matrix: DEV_MODE=false/empty -> same-host accepted, `http://evil.example` refused; `GATEWAY_ALLOWED_ORIGINS=localhost:3000` -> `http://localhost:3000` accepted, evil refused; DEV_MODE=true with the default `*` -> any origin accepted.

### Open items

- Integration tests (Redpanda + WebSocket client), including the consumer group `gateway-<POD_NAME>` starting at `latest`, the DLQ and the end-to-end dedup, were not written or run (no Docker).


