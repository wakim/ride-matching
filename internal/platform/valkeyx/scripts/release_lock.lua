-- KEYS[1] = lock:driver:{id}, ARGV[1] = ride_id
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('DEL', KEYS[1])
end
return 0