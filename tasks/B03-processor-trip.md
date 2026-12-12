---
id: B03
title: "Location Processor: ride, Lua, geofence, Updates"
track: backend
status: review
assignee: subagent-B03
depends_on: [B02]
contracts: [valkey.md, temporal.md, database.md, events.md, kafka.md, config.md]
---

## Context

The Processor (B02) already consumes `locations`, writes the GEO and delivers to a `TripHandler` the **driver** items with `ride_id` (passengers feed only the GEO, `CHANGES.md` C14), per partition and in offset order. This task implements that handler: for each position of a driver on a ride, it runs the Lua script `apply_trip_position` over the hash `trip:{ride_id}` (discards old `seq`, adds distance in the `trip` phase using the simulated clock, counts readings inside the geofence) and, when the geofence confirms, sends to `RideWorkflow` the Update `arrived` (pickup) or `complete` (destination), if the ride mode is `auto`.

Why like this (ADR-05): there is no ordering between `locations` and `ride-events`. The position carries `ride_id` and `phase` stamped; the Processor fetches the target from Postgres the first time and stores it in `trip:{ride_id}`. Valkey is not the source of truth: if the hash disappears, it is recreated on the next position (lost partial distance is acceptable and becomes a metric).

This is what closes milestone M4: the ride ends by itself via GPS.

## Objective

Implement `internal/location/trip*` (a real `TripHandler`) and `internal/platform/valkeyx/scripts/apply_trip_position.lua` exactly as in `valkey.md`, with initialization from Postgres, idempotent Updates to Temporal with the UpdateIDs from `temporal.md`, `*_acked` marking and integration tests.

## Scope

**In scope**

- Lua script `apply_trip_position.lua`.
- Ride handler: script execution, initialization (`code -2`), mode reading, Update sending, retries, `*_acked` marking.
- Thin interface over the Temporal client (for tests with a fake) and real implementation.
- Reading `GEOFENCE_RADIUS_M`, `GEOFENCE_MAX_SPEED_KMH`, `GEOFENCE_READINGS`, `MAX_PLAUSIBLE_SPEED_KMH`.
- Wiring in `cmd/processor/main.go` (one marked line, see Files).
- Tests: Lua × `internal/geo`, duplicates, out of order, `TIME_WARP`, geofence, Updates.

**Out of scope**

- Kafka consumption, GEO, commit (B02).
- Workflow and validators (B04); activities `MarkArrived`/`CompleteRide` (B06).
- Writing `ride:{id}:mode` (activity `SetMode`, `temporal.md`, C11); B03 only reads.
- Deploy.

## Files

May create/change:

- `internal/location/trip*` (e.g. `trip.go`, `trip_config.go`, `trip_lua.go`, `trip_store.go`, `trip_updater.go`, `trip_metrics.go`, `trip_test.go`, `trip_integration_test.go`)
- `internal/platform/valkeyx/scripts/apply_trip_position.lua`
- **Expected exception (`CHANGES.md` C26):** in `cmd/processor/main.go` (from B02), change **only the marked line** `// B03:TRIP_HANDLER`, replacing `location.NewNoopTripHandler(tripDeps)` with `location.NewTripHandlerFromDeps(tripDeps)`. The constructor (in `trip*.go`) creates the Postgres pool (`internal/platform/pgx`) and the Temporal client (`internal/platform/temporalx`) from `tripDeps.Common`, registers the checks on `/readyz` via `tripDeps.Admin.AddCheck` and returns a handler that implements `io.Closer` (B02's `Processor.Run` calls `Close()` at the end). No other line of `main.go` changes.
- If the `valkeyx` script loader (F02) does not pick up the new file automatically (e.g. `//go:embed scripts/*.lua`), a minimal backward-compatible addition in `valkeyx` mentioned in the PR.

## Specification

### Configuration (`trip_config.go`)

```go
type TripConfig struct {
    RadiusM         float64 // GEOFENCE_RADIUS_M, default 50
    MaxSpeedKmh     float64 // GEOFENCE_MAX_SPEED_KMH, default 5
    Readings        int     // GEOFENCE_READINGS, default 2
    MaxPlausibleKmh float64 // MAX_PLAUSIBLE_SPEED_KMH, default 150
}
func LoadTripConfig() (TripConfig, error)   // via internal/platform/config
```

Constants: `tripTTL = 6h`, `updateTimeout = 10s` (per call), retry backoff 200 ms ×2 max 5 s (`valkey.md`, C16), no maximum budget: the item only leaves retry with a classified response or canceled `ctx`.

### Script `apply_trip_position.lua` (exactly `valkey.md`)

Input: `KEYS[1] = trip:{ride_id}`; `ARGV = seq, lat, lng, sim_ts_ms, speed_kmh, phase, radius_m, max_speed_kmh, readings, max_plausible_kmh`. Output: `{code, dist_m, dur_s}`.

Reference skeleton (Lua 5.1; adjust style, not semantics):

```lua
local R = 6371000
local function rad(d) return d * math.pi / 180 end
local function haversine(lat1, lng1, lat2, lng2)
  local dlat, dlng = rad(lat2 - lat1), rad(lng2 - lng1)
  local a = math.sin(dlat / 2) ^ 2 + math.cos(rad(lat1)) * math.cos(rad(lat2)) * math.sin(dlng / 2) ^ 2
  return 2 * R * math.atan2(math.sqrt(a), math.sqrt(1 - a))
end

local key = KEYS[1]
local seq, lat, lng = tonumber(ARGV[1]), tonumber(ARGV[2]), tonumber(ARGV[3])
local sim_ts, speed, phase = tonumber(ARGV[4]), tonumber(ARGV[5]), ARGV[6]
local radius, max_speed = tonumber(ARGV[7]), tonumber(ARGV[8])
local readings, max_plausible = tonumber(ARGV[9]), tonumber(ARGV[10])

local h = redis.call('HMGET', key, 'phase', 'last_seq', 'last_lat', 'last_lng', 'last_sim_ts_ms',
  'dist_m', 'hits', 'target_lat', 'target_lng', 'trip_start_sim_ts_ms', 'arrived_acked', 'complete_acked')
-- 1. missing hash
if not h[1] then return {-2, '0', '0'} end
local dist = tonumber(h[6]) or 0
-- 2. duplicate / out of order (before phase: C15)
if seq <= (tonumber(h[2]) or 0) then return {-1, tostring(dist), '0'} end
-- 3. phase: earlier than the hash's -> -1; advanced (pickup -> trip) -> -2
if phase ~= h[1] then
  if phase == 'pickup' and h[1] == 'trip' then return {-1, tostring(dist), '0'} end
  return {-2, tostring(dist), '0'}
end
-- 4. distance only in trip phase, with speed filter using the simulated clock
if h[3] and h[5] and phase == 'trip' then
  local d = haversine(tonumber(h[3]), tonumber(h[4]), lat, lng)
  local dt = sim_ts - tonumber(h[5])
  if dt > 0 and (d / dt * 3600) <= max_plausible then dist = dist + d end
end
-- 5. last position
-- 6. geofence
local hits = tonumber(h[7]) or 0
if haversine(lat, lng, tonumber(h[8]), tonumber(h[9])) <= radius and speed < max_speed then
  hits = hits + 1 else hits = 0 end
redis.call('HSET', key, 'last_seq', ARGV[1], 'last_lat', ARGV[2], 'last_lng', ARGV[3],
  'last_sim_ts_ms', ARGV[4], 'dist_m', tostring(dist), 'hits', hits)
-- 7. confirmation
local code, dur = 0, 0
if hits >= readings then
  if phase == 'pickup' and h[11] ~= '1' then code = 1
  elseif phase == 'trip' and h[12] ~= '1' then
    code = 2; dur = (sim_ts - (tonumber(h[10]) or sim_ts)) / 1000 end
end
-- 8. TTL
redis.call('EXPIRE', key, 21600)
return {code, tostring(dist), tostring(dur)}
```

Notes on the script:

- Order of checks (`valkey.md`, C15): missing hash → old `seq` → phase. A delayed `pickup` position with the hash already in `trip` returns `-1` (it does not reinitialize or zero `dist_m`).
- `d` in meters and `dt` in ms: `d/dt` (m/ms) × 3600 = km/h. Keep this formula.
- `code` returns as a RESP integer; `dist_m` and `dur_s` as **string** (Lua → RESP truncates numbers to integer). The Go parser must accept `code` as an integer **or** string (`strconv`), and `dist_m`/`dur_s` as string → `float64`.
- While `hits >= readings` and `*_acked` is not `1`, **every** subsequent position returns `1`/`2` again. This is the natural Update retry mechanism.
- Loaded via `valkeyx` (`SCRIPT LOAD` at start, `EVALSHA` with fallback to `EVAL` on `NOSCRIPT`). With valkey-go, `valkey.NewLuaScript(src).Exec(ctx, client, keys, args)` already does EVALSHA+fallback; use the F02 helper if it exists.

### Handler (`trip.go`)

```go
type TripHandler struct {
    vk      valkey.Client
    script  *valkey.Lua          // or the valkeyx helper type
    rides   RideStore            // Postgres
    updater RideUpdater          // Temporal
    cfg     TripConfig
    m       *tripMetrics
    log     *slog.Logger
}

func NewTripHandler(vk valkey.Client, rides RideStore, updater RideUpdater, cfg TripConfig, m *tripMetrics, log *slog.Logger) (*TripHandler, error)

// implements location.TripHandler (B02)
func (h *TripHandler) HandleTrip(ctx context.Context, partition int32, items []events.LocationItem) error
```

`HandleTrip` processes the items **sequentially, in the received order** (no per-item goroutines). B02 already filters `kind = driver` (C14); the `kind` check below is only defensive. It must be safe for concurrent calls from different partitions (no shared mutable state beyond metrics and clients).

```text
HandleTrip(ctx, partition, items):
  for it in items:
     if it.Kind != "driver": rm_processor_trip_items_total{result="passenger_ignored"}++; continue
     if err = h.applyOne(ctx, it); err != nil: return err      # only transient Valkey/Postgres errors
  return nil

applyOne(ctx, it):
  key = "trip:" + it.RideID
  res, err = runScript(ctx, key, it)              # Valkey error -> return err (B02 reprocesses the batch)
  if res.code == -2:
      done, err = h.initTrip(ctx, key, it)         # see below
      if err: return err
      if !done: return nil                         # item ignored (invalid ride / stale redelivery)
      res, err = runScript(ctx, key, it)
      if res.code == -2: log.Error("init did not take"); metric init{result="failed"}; return nil
  metric rm_processor_trip_results_total{code}
  switch res.code:
    -1, 0: return nil
    1:  return h.confirm(ctx, it, "arrived", res)
    2:  return h.confirm(ctx, it, "complete", res)
```

`runScript` passes ARGV as strings: `seq` with `strconv.FormatInt`, floats with `strconv.FormatFloat(v, 'f', -1, 64)`, `phase`, and the 4 `TripConfig` parameters.

### Initialization (`code -2`)

No extra `seq` guard here: the script already checks `seq` before the phase and returns `-1` for late positions from a previous phase (C15).

```text
initTrip(ctx, key, it) (done bool, err error):
  cur = HGET key phase                                            # only for the stateLost metric

  ride, err = rides.Load(ctx, it.RideID)
      SELECT driver_id, status, pickup_lat, pickup_lng, dest_lat, dest_lng FROM rides WHERE id = $1
  pgx.ErrNoRows      -> metric init{result="ride_not_found"}; return false, nil
  connection error   -> return false, err                          # transient
  ride.DriverID == nil or != id of entity_id -> metric init{result="driver_mismatch"}; return false, nil
  ride.Status terminal (COMPLETED, CANCELLED, NO_SHOW, NO_DRIVER) -> metric init{result="ride_terminal"}; return false, nil

  target = (pickup_lat, pickup_lng) if it.Phase == "pickup" else (dest_lat, dest_lng)
  stateLost = (cur.phase missing) && it.Phase == "trip"           # hash vanished mid-ride (Valkey restarted/expired)
  DoMulti (exactly the action of code -2 in valkey.md):
    HSET key driver_id <id> phase <it.Phase> target_lat <..> target_lng <..
             last_seq <it.Seq-1> dist_m 0 hits 0
             [trip_start_sim_ts_ms <it.SimTsMs>  if it.Phase == "trip"]
    HDEL key last_lat last_lng last_sim_ts_ms                     # initialization clears last_* (C15): the 1st position of the phase adds no distance
    EXPIRE key 21600
  do NOT delete arrived_acked / complete_acked.
  metric init{result="ok", phase}; if stateLost: rm_processor_trip_state_lost_total++
  return true, nil
```

There is only one consumer per partition and all positions of a driver land in the same partition, so there is no race between the script and the `HSET` for the same `trip:{ride_id}` (passengers never get here, C14).

### Confirmation and Updates (`confirm`)

Follows the "Update Response" table from `valkey.md` (C16):

| Response | Action |
|---|---|
| success, or `invalid_state` rejection | `HSET *_acked 1` |
| nonexistent workflow (`NotFound`) | `HSET *_acked 1` and `warn` log |
| `too_far` rejection | does not mark; the next position tries again |
| `manual` mode | neither sends nor marks |
| other error | retry with backoff (up to 5 s) before committing the offset |

```text
confirm(ctx, it, update, res):
  mode = GET ride:{ride_id}:mode      # missing -> "auto"; connection error -> return err
  if mode == "manual": metric updates{update, result="manual_skip"}; return nil   # neither sends nor marks
  at = LatLng{it.Lat, it.Lng}
  attempt = 0
  loop:
     cctx = WithTimeout(ctx, updateTimeout)
     err = update == "arrived" ? updater.Arrived(cctx, rideID, at)
                               : updater.Complete(cctx, rideID, at, res.distM, res.durS)
     switch classify(err):
       ok:                 HSET trip:{id} <update>_acked 1 ; metric result="accepted"; return nil
       rejected invalid_state: HSET <update>_acked 1 ; metric result="rejected_invalid_state"; return nil
       not_found (nonexistent workflow): HSET <update>_acked 1 ; log.Warn ; metric result="not_found"; return nil
       rejected too_far:   metric result="rejected_too_far"; log.Warn; return nil          # does not mark; the next read tries again
       transient:
          if ctx.Err() != nil: return ctx.Err()          # shutdown: B02 does not commit
          metric rm_processor_update_retries_total{update}++ ; sleep(backoff(attempt++))  # 200 ms ×2, max. 5 s
          continue                                       # the partition offset is only committed afterwards
```

`HSET ... _acked` on Valkey error → `return err` (the batch is reprocessed; the script will return `-1`, but the `code` comes back on the next position because `hits` remains ≥ `readings` and the acked was not written).

### Temporal Client (`trip_updater.go`)

```go
// RideUpdater is the boundary for tests (fake) and production (Temporal).
type RideUpdater interface {
    Arrived(ctx context.Context, rideID string, at events.LatLng) error
    Complete(ctx context.Context, rideID string, at events.LatLng, distM, durS float64) error
}

var (
    ErrInvalidState = errors.New("invalid_state")
    ErrTooFar       = errors.New("too_far")
    ErrRideNotFound = errors.New("workflow_not_found")
)

type temporalUpdater struct{ c client.Client }
```

Real implementation (names from `internal/contracts/ride`, e.g.: `ride.WorkflowID(id)`, `ride.UpdateArrived`, `ride.ArrivedInput`; use the ones F02 defined):

| Update | `WorkflowID` | `UpdateName` | `UpdateID` | `Args` |
|---|---|---|---|---|
| arrived | `ride-{ride_id}` | `arrived` | `{ride_id}:arrived` | `ArrivedInput{At}` |
| complete | `ride-{ride_id}` | `complete` | `{ride_id}:complete` | `CompleteInput{At, DistM, DurS}` |

```go
h, err := u.c.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
    WorkflowID:   "ride-" + rideID,
    UpdateName:   "arrived",
    UpdateID:     rideID + ":arrived",
    Args:         []any{ride.ArrivedInput{At: at}},
    WaitForStage: client.WorkflowUpdateStageCompleted,
})
if err == nil { err = h.Get(ctx, nil) }
return mapErr(err)
```

- `WaitForStage: client.WorkflowUpdateStageCompleted` (`valkey.md`, `temporal.md`, C16): `*_acked` is only written after the handler finishes (`arrived` → `MarkArrived`; `complete` → `ReleaseDriver` + `CompleteRide`; `ChargePayment` runs later, in the workflow body, C08, so it does not hold up the partition). Handle the validator rejection both in the return of `UpdateWorkflow` and in that of `h.Get(ctx, &result)`.
- `mapErr`: validator rejection arrives as an error whose text is **exactly** the code (`temporal.md`): use `errors.As(err, &*temporal.ApplicationError)` and compare `Message()`/`Error()` with `invalid_state` and `too_far`; `*serviceerror.NotFound` (nonexistent workflow) → `ErrRideNotFound`; already-closed workflow also → `ErrRideNotFound` (the effect is the same: mark and move on); anything else (Unavailable, DeadlineExceeded, ResourceExhausted, `context.DeadlineExceeded`) → transient (original error).
- Repeating with the same `UpdateID` is safe: Temporal deduplicates Updates by ID while they are in history.

### Wiring in `cmd/processor/main.go`

Only changed line (C26):

```go
tripHandler, err := location.NewTripHandlerFromDeps(tripDeps) // B03:TRIP_HANDLER
```

`NewTripHandlerFromDeps` (in `trip.go`) does everything that would previously live in `main`:

```go
tripCfg, err := LoadTripConfig()
pg := pgx.NewPool(ctx, d.Common.PGDSN)                     // helper F02
tc := temporalx.Dial(ctx, d.Common, d.Log)                 // helper F02 (namespace TEMPORAL_NAMESPACE)
d.Admin.AddCheck(httpx.Check{Name: "postgres", ...}); d.Admin.AddCheck(httpx.Check{Name: "temporal", ...})
h, err := NewTripHandler(d.Valkey, NewPGRideStore(pg), NewTemporalUpdater(tc), tripCfg, newTripMetrics(d.Registerer), d.Log)
// h.Close() closes tc and pg; called by Processor.Run (B02) after the final commit
```

## Metrics and logs

Label `service="processor"`.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `rm_processor_trip_items_total` | counter | `result` = `applied` \| `passenger_ignored` | items received by the handler |
| `rm_processor_trip_results_total` | counter | `code` = `-2` \| `-1` \| `0` \| `1` \| `2` | script results |
| `rm_processor_trip_init_total` | counter | `result` = `ok` \| `ride_not_found` \| `driver_mismatch` \| `ride_terminal` \| `failed`, `phase` | hash initializations |
| `rm_processor_trip_state_lost_total` | counter | — | hash missing with `phase=trip` (partial distance lost; `architecture.md`) |
| `rm_processor_updates_total` | counter | `update` = `arrived` \| `complete`, `result` = `accepted` \| `rejected_invalid_state` \| `rejected_too_far` \| `not_found` \| `manual_skip` | Updates sent |
| `rm_processor_update_retries_total` | counter | `update` | transient retries |
| `rm_processor_update_duration_seconds` | histogram | `update` | latency of each call |
| `rm_processor_trip_script_duration_seconds` | histogram | — | EVALSHA latency |

Logs: `info` on each accepted Update with `ride_id`, `driver_id`, `update`, `dist_m`, `dur_s`; `warn` on `too_far`, `not_found`, `driver_mismatch`, `state_lost`; `warn` on each transient retry (rate-limited). Use the `trace_id` from the record's `traceparent` header if B02 propagates the context; otherwise, create a `processor.trip.update` span per Update.

## Acceptance criteria

- [x] Script at `internal/platform/valkeyx/scripts/apply_trip_position.lua`, loaded at startup, called via EVALSHA with fallback. The existing `valkeyx` embed loader already picks up `scripts/*.lua`; no loader change was needed.
- [ ] Integration test (`valkey/valkey:8.0`): for 200 random point pairs in Rio's bbox, the distance summed by Lua (two positions, `trip` phase) differs from `geo.Haversine` (`internal/geo`) by less than 0.01 m. **Out of scope: automated tests are not written in this project (AGENTS.md).** The Lua formula mirrors `geo.Haversine` exactly, including the same Earth radius and clamping of `a` to [0,1].
- [ ] Duplicate: reapplying the same `seq` returns `-1` and changes neither `dist_m`, `hits`, nor `last_*`. **Out of scope (test).** Implemented by the `seq <= last_seq` early return before any write.
- [ ] Out of order: `seq` 5 after 6 returns `-1`. **Out of scope (test).** Same early return.
- [ ] Check order (C15): missing hash → `-2`; with hash in `trip` and `last_seq=10`, a `phase=pickup, seq=8` position returns `-1` (due to `seq`) and a `phase=pickup, seq=11` one also returns `-1` (previous phase), without reinitializing, `dist_m` preserved; with hash in `pickup`, `phase=trip, seq=11` returns `-2`. **Out of scope (test).** Script order is hash → `seq` → phase, with `pickup` on hash `trip` returning `-1`.
- [ ] Initialization (`-2`) deletes `last_lat`, `last_lng`, `last_sim_ts_ms` (C15): the first position after init adds no distance. **Out of scope (test).** `initTrip` issues `HDEL last_lat last_lng last_sim_ts_ms`.
- [ ] `pickup` phase accumulates no distance; `trip` phase accumulates. **Out of scope (test).** Distance accumulation is guarded by `phase == 'trip'` in the Lua script.
- [ ] `TIME_WARP`: positions 222 m apart with `sim_ts_ms` separated by 20,000 ms (simulated 40 km/h, as in `TIME_WARP=10`) are summed; the same jump with `sim_ts_ms` separated by 2,000 ms (≈ 400 km/h) is discarded (> 150); `dt <= 0` is discarded. **Out of scope (test).** Implemented with `dt > 0 and (d/dt*3600) <= max_plausible_kmh`.
- [ ] Geofence: `GEOFENCE_READINGS=2` → first reading inside the radius with speed < 5 gives `0`, the second gives `1` (pickup) or `2` (trip); a reading outside the radius **or** with speed ≥ 5 between them zeroes `hits`; after `arrived_acked=1`, new readings give `0`. **Out of scope (test).** Contract logic implemented verbatim.
- [ ] `code 2` returns `dur_s = (sim_ts_ms - trip_start_sim_ts_ms)/1000` and the accumulated `dist_m`. **Out of scope (test).** Both are returned as strings by the script and parsed with `strconv.ParseFloat`.
- [ ] Init (Postgres `postgres:16` with the schema from `database.md` applied in the test): missing hash → loads the ride, target = pickup in `pickup` and destination in `trip`, `last_seq = seq-1`, `trip_start_sim_ts_ms` only in `trip`; nonexistent ride, from another driver, or terminal → item ignored, no hash created; `pickup → trip` transition preserves `arrived_acked`. **Out of scope (test).** `PGRideStore.Load` and `initTrip` implement the logic; `*_acked` is never deleted.
- [ ] With a fake `RideUpdater`, each row of the `valkey.md` table (C16): `auto` mode → `Arrived` called with the current position; success or `ErrInvalidState` → `arrived_acked=1`; `ErrRideNotFound` → `arrived_acked=1` and `warn` log; `ErrTooFar` → does not mark; `ride:{id}:mode = manual` → no call and nothing marked; transient error 2× followed by success → 3 calls, backoff ≤ 5 s, and acked marked; persistent transient error → keeps trying without marking and without returning until `ctx` is canceled, when it returns an error (B02 does not commit). **Out of scope (test).** `confirm` implements every row, with an inline retry loop (200 ms ×2, cap 5 s) respecting `ctx`.
- [ ] Passengers with a `ride_id` that reach the handler (defensive; B02 already filters, C14) are ignored (no write to `trip:*`). **Out of scope (test).** `HandleTrip` checks `it.Kind != events.KindDriver` and increments `passenger_ignored`.
- [x] `main.go` differs from B02's only on the line `// B03:TRIP_HANDLER` (C26). Verified with `git diff` (one insertion, one deletion).
- [ ] Test with real Temporal (`temporalio/temporal`, `server start-dev` via testcontainers) and a stub workflow registered in the test with `arrived`/`complete` Updates and validators that reject with `invalid_state`/`too_far`: `temporalUpdater` sends with `UpdateID` `{ride_id}:arrived` and `WaitForStage: Completed` (only returns after the stub handler finishes), calling twice results in a single applied Update, and rejections are mapped to `ErrInvalidState`/`ErrTooFar`; nonexistent workflow → `ErrRideNotFound`. **Out of scope (test).** Implemented with the contract's `ride.WorkflowID`/`UpdateID*`/`UpdateName` helpers and `client.WorkflowUpdateStageCompleted`; errors are classified in `mapErr`.
- [ ] End-to-end test in the package (Redpanda + Valkey + Postgres + fake updater): produce a sequence of `pickup` positions arriving at the pickup point and then `trip` to the destination → exactly one `Arrived` and one `Complete`, with `DistM` ≈ sum of the segments and `DurS` correct. **Out of scope (test).**
- [x] Metrics from the table exposed. `go build ./...` and `go vet ./...` pass. Lint: `golangci-lint run ./internal/location/... ./cmd/processor/...` reports no findings in B03 files; the only findings are pre-existing gofmt/CRLF issues in untouched B02 files (`decode.go`, `geo.go`, `handler.go`). Full-repo lint additionally flags `db/embed.go`, `internal/platform/logx/logx.go` and `internal/platform/pgx/doc.go` (also untouched). `go test` / `go test -tags integration`: out of scope (no tests written, per AGENTS.md).

## How to test

```bash
go test ./internal/location/...
go test -tags integration ./internal/location/... -run Trip
make lint

# manual: bring up the processor (B02) with Postgres/Temporal; create a ride (B08/B04) and produce positions
valkey-cli HGETALL trip:<ride_id>
valkey-cli SET ride:<ride_id>:mode manual
curl -s localhost:9090/metrics | grep -E 'rm_processor_(trip|update)'
```

## Pitfalls

- **Passenger in the same hash.** The passenger in `trip` also carries `ride_id`; applying their positions to `trip:{ride_id}` would mix `seq` from two entities and double the distance. B02 only delivers `kind = driver` (C14); keep the defensive filter.
- **Phase before `seq` in the script.** Checking the phase before `seq` would make an old redelivery (`pickup`) after the trip has started return `-2`, restart the hash, and zero `dist_m`. The contract order (hash → `seq` → phase, with `pickup` on hash `trip` = `-1`) avoids this (C15).
- **Numbers in Lua → RESP.** `return {code, dist}` with `dist` as a number becomes a truncated integer. Use `tostring`.
- **`HMGET` in Lua returns `false`** (not `nil`) for a missing field; `tonumber(false)` is `nil`, hence the `or 0`.
- **`WaitForStage`.** The contract requires `Completed` (C16). The partition waits for the handler's activities (`MarkArrived`, or `ReleaseDriver` + `CompleteRide`), but not `ChargePayment`, which runs after the response (C08).
- **Returning an error to B02 after the script has already applied the position**: reprocessing will yield `-1` and will not resend the Update. Update retries are inline (before returning), not via batch reprocessing. `hits >= readings` itself resends on the next position.
- **Marking acked on `too_far`.** Do not mark: the validator uses a 100 m tolerance and the geofence 50 m; `too_far` indicates a diverging target, not "already passed".
- **Real clock in duration.** Duration and speed use `sim_ts_ms`, never `sent_at_ms` or `time.Now()`.
- **Floats in ARGV.** `fmt.Sprint(float)` can produce scientific notation; use `strconv.FormatFloat(v, 'f', -1, 64)`.
- **Temporal down**: the transient retry holds the partition (the offset is not committed, C16); lag grows and KEDA sees it. Always respect `ctx` in the backoff so shutdown finishes within 20 s.

## Implementer notes

- **Naming deviation (forced by B02):** `internal/location/handler.go` (owned by B02, not in this task's Files) already declares the interface `TripHandler` in the same package. The concrete implementation is therefore named `TripProcessor`; the requested constructors keep their names (`NewTripHandler` returns `*TripProcessor`, `NewTripHandlerFromDeps` returns the `TripHandler` interface). Compile-time assertions verify it satisfies both `TripHandler` and `io.Closer`, so B02's `Processor.Run` closes it as before.
- **No loader change:** F02's `valkeyx/scripts.go` already uses `//go:embed scripts/*.lua`, `LoadScripts` (SCRIPT LOAD at startup) and `Scripts.Exec` (EVALSHA with EVAL fallback), and `keys.go` already defines `ScriptApplyTripPosition`. The new `.lua` file is picked up automatically.
- **Tests:** none written — AGENTS.md states automated tests are out of scope, and the implementing instruction for this task confirms it. All acceptance items that describe a test are marked out of scope above; the corresponding behaviour is implemented but not verified by an automated test here.
- **Manual checks not run:** producing positions against a live Valkey/Postgres/Temporal stack and the `curl .../metrics` inspection require the shared kind cluster/containers, which this sub-agent was told not to start. They remain pending for the reviewer.
- **Verification performed:** `gofmt` clean on all new files; `go build ./...` and `go vet ./...` pass; scoped `golangci-lint` has no findings in the new files. The full-repo lint failures are pre-existing CRLF-vs-LF gofmt findings in files this task did not touch; they were left untouched deliberately.
- **Contracts:** no contract change was needed; all names, keys, fields, UpdateIDs, env vars and metrics come from `docs/contracts/`.
- **Open items:** end-to-end confirmation of the ride cycle (pickup → arrived → trip → complete) once the cluster is available.