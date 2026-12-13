# Contract: Valkey

Valkey 9.2, single instance (`valkey.rm-infra.svc:6379`), with no mandatory persistence. Go client: `valkey-go`. Lua scripts live in `internal/platform/valkeyx/scripts/*.lua`, loaded with `SCRIPT LOAD` at startup and called via `EVALSHA` (with fallback to `EVAL`).

**Nothing in Valkey is a source of truth.** Losing everything should make the system slower or imprecise for seconds, never incorrect.

## Keys

| Key | Type | Written by | Read by | TTL | Contents |
|---|---|---|---|---|---|
| `drivers:all` | GEO | processor | worker (`FindCandidates`), rideapi (manual), simulator (restart) | — | member = `driver_id` as text |
| `passengers:all` | GEO | processor | simulator (restart) | — | member = `passenger_id` |
| `drivers:last_seen` | ZSET | processor | worker | — | member = `driver_id`, score = `sent_at_ms` |
| `lock:driver:{driver_id}` | string | worker | worker | `LOCK_TTL_MS` | value = `ride_id` |
| `trip:{ride_id}` | hash | processor | processor, rideapi | 6 h (renewed on every write) | see below |
| `ride:{ride_id}:mode` | string | worker (activity `SetMode`) | processor | 24 h | `auto` or `manual`; absent = `auto` |
| `sim:config` | string (JSON) | simulator (control API) | simulator (all pods, poll 1 s), rideapi (per ride creation) | — | see `http-api.md#simulator-simulator-control` |
| `debug:pause_until_ms` | string (int) | worker (`/debug/pause`) | worker (`ReserveDriver`) | 60 s | Unix timestamp in ms until which reservations remain frozen |

### Hash `trip:{ride_id}`

| Field | Meaning |
|---|---|
| `driver_id` | driver of the ride |
| `phase` | `pickup` or `trip` |
| `target_lat`, `target_lng` | pickup point (pickup) or destination (trip) |
| `last_seq` | last applied `seq` |
| `last_lat`, `last_lng`, `last_sim_ts_ms` | last applied position |
| `dist_m` | accumulated distance in the `trip` phase |
| `trip_start_sim_ts_ms` | `sim_ts_ms` of the first position in the `trip` phase |
| `hits` | consecutive readings inside the geofence |
| `arrived_acked`, `complete_acked` | `1` when the corresponding Update was accepted or rejected because it had already passed |

## Lua Scripts

### `release_lock.lua`

```lua
-- KEYS[1] = lock:driver:{id}, ARGV[1] = ride_id
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('DEL', KEYS[1])
end
return 0
```

### Lock acquisition (without script)

`SET lock:driver:{id} {ride_id} NX PX {LOCK_TTL_MS}`. If it returns nil, `GET`: if the value is the same `ride_id`, it is a retry of the same activity → treat as acquired and renew with `PEXPIRE`. Otherwise, the driver is in contention → skip to the next candidate and increment `rm_worker_lock_denied_total`.

### `apply_trip_position.lua`

Input: `KEYS[1] = trip:{ride_id}`; `ARGV = seq, lat, lng, sim_ts_ms, speed_kmh, phase, radius_m, max_speed_kmh, readings, max_plausible_kmh`.

Output: array `{code, dist_m, dur_s}`.

| `code` | Meaning | Processor action |
|---|---|---|
| `-2` | hash absent, or the position advanced phase (`pickup` → `trip`) | load the ride from Postgres, `HSET` with `phase`, target (pickup point or destination), `last_seq = seq - 1`, `dist_m = 0`, `trip_start_sim_ts_ms = sim_ts_ms` (if `trip`), `hits = 0`, **delete** `last_lat`, `last_lng`, `last_sim_ts_ms`; keep `*_acked`; call the script again |
| `-1` | `seq <= last_seq`, or a phase earlier than the hash's (`pickup` with the hash in `trip`) | ignore (duplicate, out of order, or late) |
| `0` | position applied, nothing to do | — |
| `1` | pickup geofence confirmed and `arrived_acked != 1` | if mode `auto`: Update `arrived` |
| `2` | destination geofence confirmed and `complete_acked != 1` | if mode `auto`: Update `complete {At, dist_m, dur_s}` |

Update response (codes 1 and 2), with `WaitForStage: Completed`:

| Response | Action |
|---|---|
| success, or `invalid_state` rejection | `HSET *_acked 1` |
| nonexistent workflow (`NotFound`) | `HSET *_acked 1` and `warn` log |
| `too_far` rejection | does not mark; the next position tries again |
| `manual` mode | does not send or mark |
| other error | retry with backoff (up to 5 s) before committing the offset |

Only positions with `kind = driver` go through the script.

Algorithm:

1. If the hash does not exist → `-2`.
2. If `seq <= last_seq` → `-1`.
3. If the position's `phase` is `pickup` and the hash is in `trip` → `-1`; if it is `trip` and the hash is in `pickup` → `-2`.
4. If there is a previous position and `phase == 'trip'`: `d = haversine(last, atual)`, `dt = sim_ts_ms - last_sim_ts_ms`; if `dt > 0` and `d / dt * 3600` (km/h) ≤ `max_plausible_kmh`, then `dist_m += d`.
5. Update `last_*` and `last_seq`.
6. `dt_alvo = haversine(atual, alvo)`; if `dt_alvo <= radius_m` and `speed_kmh < max_speed_kmh`, `hits += 1`, otherwise `hits = 0`.
7. If `hits >= readings`: `pickup` and `arrived_acked != 1` → `1`; `trip` and `complete_acked != 1` → `2` with `dur_s = (sim_ts_ms - trip_start_sim_ts_ms) / 1000`.
8. `EXPIRE` 6 h. Returns `{code, dist_m, dur_s}` (numbers as strings, due to Lua → RESP conversion).

Haversine in Lua 5.1 with `math.sin`, `math.cos`, `math.sqrt`, `math.atan2`, Earth radius 6 371 000 m. Same formula as `internal/geo` (tests must compare the two).
