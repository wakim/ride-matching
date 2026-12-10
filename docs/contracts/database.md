# Contrato: Postgres

Banco `rm`, usuário `rm`. Migrations em `db/migrations` (golang-migrate), aplicadas pelo binário `cmd/migrate` como Job do Helm (hook `pre-install,pre-upgrade`). O Temporal usa bancos próprios (`temporal`, `temporal_visibility`) no mesmo servidor.

## Schema (`001_init.up.sql`)

```sql
CREATE TABLE drivers (
  id          integer PRIMARY KEY,
  name        text        NOT NULL,
  status      text        NOT NULL DEFAULT 'AVAILABLE'
              CHECK (status IN ('AVAILABLE','OFFERED','ON_TRIP','OFFLINE')),
  fence       bigint      NOT NULL DEFAULT 0,
  offer_ride  uuid        NULL,          -- corrida que segura o motorista (oferta ou viagem)
  updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE passengers (
  id    integer PRIMARY KEY,
  name  text NOT NULL
);

CREATE TABLE rides (
  id            uuid PRIMARY KEY,
  passenger_id  integer     NOT NULL REFERENCES passengers(id),
  status        text        NOT NULL
                CHECK (status IN ('REQUESTED','MATCHING','ASSIGNED','ARRIVED','IN_PROGRESS',
                                  'COMPLETED','CANCELLED','NO_SHOW','NO_DRIVER')),
  mode          text        NOT NULL DEFAULT 'auto' CHECK (mode IN ('auto','manual')),
  driver_id     integer     NULL REFERENCES drivers(id),
  fence         bigint      NULL,
  pickup_lat    double precision NOT NULL,
  pickup_lng    double precision NOT NULL,
  dest_lat      double precision NOT NULL,
  dest_lng      double precision NOT NULL,
  dist_m        double precision NULL,
  dur_s         double precision NULL,
  fare_cents    integer     NULL,
  version       integer     NOT NULL DEFAULT 0,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX rides_active ON rides (status) WHERE status NOT IN ('COMPLETED','CANCELLED','NO_SHOW','NO_DRIVER');

CREATE TABLE offers (
  id          text PRIMARY KEY,                 -- '<ride_id>:<seq>'
  ride_id     uuid        NOT NULL REFERENCES rides(id),
  driver_id   integer     NOT NULL REFERENCES drivers(id),
  seq         integer     NOT NULL,             -- 1, 2, 3… por corrida
  round       integer     NOT NULL,             -- rodada de busca (só define o raio)
  fence       bigint      NOT NULL,
  status      text        NOT NULL DEFAULT 'PENDING'
              CHECK (status IN ('PENDING','ACCEPTED','REJECTED','EXPIRED')),
  expires_at  timestamptz NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (ride_id, seq)
);

CREATE TABLE payments (
  ride_id       uuid PRIMARY KEY REFERENCES rides(id),
  amount_cents  integer     NOT NULL,
  status        text        NOT NULL CHECK (status IN ('CAPTURED')),
  created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE outbox (
  event_id      uuid PRIMARY KEY,
  ride_id       uuid        NOT NULL,
  type          text        NOT NULL,
  version       integer     NOT NULL,
  payload       jsonb       NOT NULL,
  traceparent   text        NULL,          -- contexto W3C da activity, vira header Kafka
  created_at    timestamptz NOT NULL DEFAULT now(),   -- vira occurred_at do envelope
  published_at  timestamptz NULL
);
CREATE INDEX outbox_pending ON outbox (created_at, event_id) WHERE published_at IS NULL;
```

## Seed (`db/seed/seed.sql`, idempotente)

- `drivers`: ids 1..2000, `name = 'Motorista ' || id`, `status = 'AVAILABLE'`.
- `passengers`: ids 1..1000, `name = 'Passageiro ' || id`.
- `INSERT … ON CONFLICT DO NOTHING`. O simulador usa ids até `SIM_DRIVERS` / `SIM_PASSENGERS`, que devem ser ≤ 2000 / 1000.

## Regras de escrita

1. Toda activity que muda uma corrida faz, **na mesma transação**: a mudança, `UPDATE rides SET version = version + 1 … RETURNING version` e `INSERT INTO outbox` com esse `version` (helper `internal/platform/outbox`).
2. Toda activity é idempotente: antes de escrever, confere se o efeito já existe (ex.: oferta com o mesmo `id`, corrida já no status de destino) e, se existir, devolve o resultado anterior **sem** inserir outro evento.
3. Ninguém além das activities escreve em `drivers`, `rides`, `offers`, `payments` e `outbox` (o modo da corrida também passa pela activity `SetMode`).
4. `rides.status` fica `REQUESTED` até a primeira oferta; `ReserveDriver` muda para `MATCHING`.

## Consultas críticas

### Reservar motorista (activity `ReserveDriver`)

```sql
-- 1. decisão + fencing token
UPDATE drivers
   SET status = 'OFFERED', fence = fence + 1, offer_ride = $ride_id, updated_at = now()
 WHERE id = $driver_id AND status = 'AVAILABLE'
RETURNING fence;
-- 0 linhas: se SELECT fence FROM drivers WHERE id=$driver_id AND status='OFFERED' AND offer_ride=$ride_id
--           devolver linha → é retry da mesma reserva, usar esse fence; senão ErrDriverTaken.

-- 2. oferta
INSERT INTO offers (id, ride_id, driver_id, seq, round, fence, expires_at)
VALUES ($offer_id, $ride_id, $driver_id, $seq, $round, $fence, $expires_at)
ON CONFLICT (id) DO NOTHING;

-- 3. corrida + evento DriverOffered (só se a oferta foi inserida agora)
UPDATE rides SET status = 'MATCHING', version = version + 1, updated_at = now()
 WHERE id = $ride_id RETURNING version;
```

### Escritas condicionadas pelo fence

```sql
-- confirmar (ConfirmRide)
UPDATE drivers SET status = 'ON_TRIP', updated_at = now()
 WHERE id = $driver_id AND fence = $fence AND offer_ride = $ride_id AND status = 'OFFERED';
-- 0 linhas → ErrFenceLost (não retentável): o workflow trata como oferta perdida.

-- soltar (ExpireOffer, RejectOffer, ReleaseDriver)
UPDATE drivers SET status = 'AVAILABLE', offer_ride = NULL, updated_at = now()
 WHERE id = $driver_id AND fence = $fence AND offer_ride = $ride_id;
-- 0 linhas → já solto ou outra posse: sucesso sem efeito (idempotente).
```

### Outbox (Relay)

```sql
SELECT event_id, ride_id, type, version, payload, traceparent, created_at
  FROM outbox WHERE published_at IS NULL
 ORDER BY created_at, event_id
 LIMIT $batch;
-- publicar todos com ack, então:
UPDATE outbox SET published_at = now() WHERE event_id = ANY($ids);
```

Liderança: o Relay mantém uma conexão dedicada e chama `SELECT pg_try_advisory_lock(727274)` a cada 2 s até conseguir; perdeu a conexão, perdeu a liderança e para de publicar imediatamente.

### Snapshot (Ride API)

```sql
SELECT … FROM rides WHERE status NOT IN ('COMPLETED','CANCELLED','NO_SHOW','NO_DRIVER');
SELECT … FROM offers WHERE status = 'PENDING' AND expires_at > now();
SELECT id, status FROM drivers WHERE status <> 'AVAILABLE';
```
