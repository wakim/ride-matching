# Contrato: Valkey

Valkey 8, instância única (`valkey.rm-infra.svc:6379`), sem persistência obrigatória. Cliente Go: `valkey-go`. Scripts Lua ficam em `internal/platform/valkeyx/scripts/*.lua`, carregados com `SCRIPT LOAD` no start e chamados por `EVALSHA` (com fallback para `EVAL`).

**Nada no Valkey é fonte da verdade.** Perder tudo deve deixar o sistema mais lento ou impreciso por segundos, nunca incorreto.

## Chaves

| Chave | Tipo | Escrita por | Lida por | TTL | Conteúdo |
|---|---|---|---|---|---|
| `drivers:all` | GEO | processor | worker (`FindCandidates`), rideapi (manual), simulator (restart) | — | membro = `driver_id` como texto |
| `passengers:all` | GEO | processor | simulator (restart) | — | membro = `passenger_id` |
| `drivers:last_seen` | ZSET | processor | worker | — | membro = `driver_id`, score = `sent_at_ms` |
| `lock:driver:{driver_id}` | string | worker | worker | `LOCK_TTL_MS` | valor = `ride_id` |
| `trip:{ride_id}` | hash | processor | processor, rideapi | 6 h (renovado a cada escrita) | ver abaixo |
| `ride:{ride_id}:mode` | string | worker (activity `SetMode`) | processor | 24 h | `auto` ou `manual`; ausente = `auto` |
| `sim:config` | string (JSON) | simulator (API de controle) | simulator (todos os pods, poll 1 s) | — | ver `http-api.md#simulador` |
| `debug:pause_until_ms` | string (int) | worker (`/debug/pause`) | worker (`ReserveDriver`) | 60 s | instante Unix em ms até o qual reservas ficam congeladas |

### Hash `trip:{ride_id}`

| Campo | Significado |
|---|---|
| `driver_id` | motorista da corrida |
| `phase` | `pickup` ou `trip` |
| `target_lat`, `target_lng` | embarque (pickup) ou destino (trip) |
| `last_seq` | último `seq` aplicado |
| `last_lat`, `last_lng`, `last_sim_ts_ms` | última posição aplicada |
| `dist_m` | distância acumulada na fase `trip` |
| `trip_start_sim_ts_ms` | `sim_ts_ms` da primeira posição da fase `trip` |
| `hits` | leituras seguidas dentro da geofence |
| `arrived_acked`, `complete_acked` | `1` quando o Update correspondente foi aceito ou recusado por já ter passado |

## Scripts Lua

### `release_lock.lua`

```lua
-- KEYS[1] = lock:driver:{id}, ARGV[1] = ride_id
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('DEL', KEYS[1])
end
return 0
```

### Aquisição do lock (sem script)

`SET lock:driver:{id} {ride_id} NX PX {LOCK_TTL_MS}`. Se retornar nil, `GET`: se o valor for o mesmo `ride_id`, é retry da mesma activity → tratar como adquirido e renovar com `PEXPIRE`. Senão, o motorista está em disputa → pular para o próximo candidato e incrementar `rm_worker_lock_denied_total`.

### `apply_trip_position.lua`

Entrada: `KEYS[1] = trip:{ride_id}`; `ARGV = seq, lat, lng, sim_ts_ms, speed_kmh, phase, radius_m, max_speed_kmh, readings, max_plausible_kmh`.

Saída: array `{code, dist_m, dur_s}`.

| `code` | Significado | Ação do processor |
|---|---|---|
| `-2` | hash ausente, ou a posição avançou de fase (`pickup` → `trip`) | carregar a corrida do Postgres, `HSET` com `phase`, alvo (embarque ou destino), `last_seq = seq - 1`, `dist_m = 0`, `trip_start_sim_ts_ms = sim_ts_ms` (se `trip`), `hits = 0`, **apagar** `last_lat`, `last_lng`, `last_sim_ts_ms`; manter `*_acked`; chamar o script de novo |
| `-1` | `seq <= last_seq`, ou fase anterior à do hash (`pickup` com hash em `trip`) | ignorar (duplicata, fora de ordem ou atrasada) |
| `0` | posição aplicada, nada a fazer | — |
| `1` | geofence do embarque confirmada e `arrived_acked != 1` | se modo `auto`: Update `arrived` |
| `2` | geofence do destino confirmada e `complete_acked != 1` | se modo `auto`: Update `complete {At, dist_m, dur_s}` |

Resposta do Update (códigos 1 e 2), com `WaitForStage: Completed`:

| Resposta | Ação |
|---|---|
| sucesso, ou recusa `invalid_state` | `HSET *_acked 1` |
| workflow inexistente (`NotFound`) | `HSET *_acked 1` e log `warn` |
| recusa `too_far` | não marca; a próxima posição tenta de novo |
| modo `manual` | não envia nem marca |
| outro erro | retry com backoff (até 5 s) antes de commitar o offset |

Só posições com `kind = driver` passam pelo script.

Algoritmo:

1. Se o hash não existe → `-2`.
2. Se `seq <= last_seq` → `-1`.
3. Se `phase` da posição é `pickup` e o hash está em `trip` → `-1`; se é `trip` e o hash está em `pickup` → `-2`.
4. Se há posição anterior e `phase == 'trip'`: `d = haversine(last, atual)`, `dt = sim_ts_ms - last_sim_ts_ms`; se `dt > 0` e `d / dt * 3600` (km/h) ≤ `max_plausible_kmh`, então `dist_m += d`.
5. Atualiza `last_*` e `last_seq`.
6. `dt_alvo = haversine(atual, alvo)`; se `dt_alvo <= radius_m` e `speed_kmh < max_speed_kmh`, `hits += 1`, senão `hits = 0`.
7. Se `hits >= readings`: `pickup` e `arrived_acked != 1` → `1`; `trip` e `complete_acked != 1` → `2` com `dur_s = (sim_ts_ms - trip_start_sim_ts_ms) / 1000`.
8. `EXPIRE` 6 h. Retorna `{code, dist_m, dur_s}` (números como string, pela conversão Lua → RESP).

Haversine em Lua 5.1 com `math.sin`, `math.cos`, `math.sqrt`, `math.atan2`, raio da Terra 6 371 000 m. Mesma fórmula de `internal/geo` (testes devem comparar os dois).
