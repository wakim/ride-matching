# Valkey (rm-infra)

Valkey 9.2 for the ride-matching project, deployed with plain manifests (not the
Bitnami chart) so the Service is named `valkey`, as required by
`docs/contracts/config.md` and `docs/contracts/valkey.md`.

- Single instance, no password, **no persistence** (`save ""`, `appendonly no`):
  nothing in Valkey is a source of truth; losing everything only makes the
  system slower for a few seconds.
- `maxmemory-policy noeviction`: an explicit error is better than silently
  evicting `lock:*` or `drivers:all`. With 500 cars the actual usage stays at a
  few MB.
- `strategy: Recreate`: never two Valkeys at the same time (which would allow
  duplicate locks across instances).
- The `redis_exporter` sidecar exposes Prometheus metrics on port `metrics`
  (9121) of the `valkey` Service; `PodMonitor` is owned by I07.

## Restart (chaos)

The reference command for the chaos test (the `make chaos-valkey` target is
owned by Q01, `CHANGES.md` C26):

```bash
kubectl -n rm-infra rollout restart deploy/valkey
kubectl -n rm-infra rollout status deploy/valkey
```

After the restart `DBSIZE` is 0: the GEO index is rebuilt in about 2 s from the
next positions and trips are recreated at the next position. Locks are gone,
but the fence in Postgres remains the source of truth.
