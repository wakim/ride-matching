-- KEYS[1] = trip:{ride_id}
-- ARGV = seq, lat, lng, sim_ts_ms, speed_kmh, phase, radius_m,
--        max_speed_kmh, readings, max_plausible_kmh
-- Returns {code, dist_m (string), dur_s (string)} (docs/contracts/valkey.md, C15/C16).
local R = 6371000
local function rad(d) return d * math.pi / 180 end
local function haversine(lat1, lng1, lat2, lng2)
  local dlat, dlng = rad(lat2 - lat1), rad(lng2 - lng1)
  local a = math.sin(dlat / 2) ^ 2
    + math.cos(rad(lat1)) * math.cos(rad(lat2)) * math.sin(dlng / 2) ^ 2
  -- round-off can push a slightly above 1 for antipodal points
  a = math.max(0, math.min(1, a))
  return 2 * R * math.atan2(math.sqrt(a), math.sqrt(1 - a))
end

local key = KEYS[1]
local seq = tonumber(ARGV[1])
local lat, lng = tonumber(ARGV[2]), tonumber(ARGV[3])
local sim_ts, speed = tonumber(ARGV[4]), tonumber(ARGV[5])
local phase = ARGV[6]
local radius, max_speed = tonumber(ARGV[7]), tonumber(ARGV[8])
local readings, max_plausible = tonumber(ARGV[9]), tonumber(ARGV[10])

local h = redis.call('HMGET', key, 'phase', 'last_seq', 'last_lat', 'last_lng',
  'last_sim_ts_ms', 'dist_m', 'hits', 'target_lat', 'target_lng',
  'trip_start_sim_ts_ms', 'arrived_acked', 'complete_acked')

-- 1. missing hash (HGET on a missing field returns false)
if not h[1] then return {-2, '0', '0'} end

local dist = tonumber(h[6]) or 0

-- 2. duplicate / out of order. BEFORE the phase check (C15).
if seq <= (tonumber(h[2]) or 0) then return {-1, tostring(dist), '0'} end

-- 3. phase: earlier than the hash's -> -1; advanced (pickup -> trip) -> -2
if phase ~= h[1] then
  if phase == 'pickup' and h[1] == 'trip' then return {-1, tostring(dist), '0'} end
  return {-2, tostring(dist), '0'}
end

-- 4. distance only in the trip phase, with the simulated-clock speed filter.
--    d is in meters, dt in milliseconds: d/dt (m/ms) * 3600 = km/h.
if h[3] and h[4] and h[5] and phase == 'trip' then
  local d = haversine(tonumber(h[3]), tonumber(h[4]), lat, lng)
  local dt = sim_ts - tonumber(h[5])
  if dt > 0 and (d / dt * 3600) <= max_plausible then
    dist = dist + d
  end
end

-- 5. geofence: consecutive readings inside the radius and below max speed.
local hits = tonumber(h[7]) or 0
local target_lat, target_lng = tonumber(h[8]), tonumber(h[9])
if target_lat and target_lng
    and haversine(lat, lng, target_lat, target_lng) <= radius
    and speed < max_speed then
  hits = hits + 1
else
  hits = 0
end

-- 6. last position. dist_m/hits are strings so RESP keeps the decimals.
redis.call('HSET', key,
  'last_seq', ARGV[1], 'last_lat', ARGV[2], 'last_lng', ARGV[3],
  'last_sim_ts_ms', ARGV[4], 'dist_m', tostring(dist), 'hits', tostring(hits))

-- 7. confirmation. While hits >= readings and *_acked is not 1, every
--    subsequent position returns 1/2 again: the natural Update retry.
local code, dur = 0, 0
if hits >= readings then
  if phase == 'pickup' and h[11] ~= '1' then
    code = 1
  elseif phase == 'trip' and h[12] ~= '1' then
    code = 2
    dur = (sim_ts - (tonumber(h[10]) or sim_ts)) / 1000
  end
end

-- 8. TTL renewed on every write.
redis.call('EXPIRE', key, 21600)
return {code, tostring(dist), tostring(dur)}
