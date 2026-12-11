# Contract: Postgres

Database `rm`, user `rm`. Migrations in `db/migrations` (golang-migrate), applied by the `cmd/migrate` binary as a Helm Job (hook `pre-install,pre-upgrade`). Temporal uses its own databases (`temporal`, `temporal_visibility`) on the same server.

## Schema (`001_init.up.sql`)

```sql
CREATE TABLE drivers (
  id          integer PRIMARY KEY,
  name        text        NOT NULL,
  status      text        NOT NULL DEFAULT 'AVAILABLE'
              CHECK (status IN ('AVAILABLE','OFFERED','ON_TRIP','OFFLINE')),
  fence       bigint      NOT NULL DEFAULT 0,
  offer_ride  uuid        NULL,          -- ride that holds the driver (offer or trip)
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
  seq         integer     NOT NULL,             -- 1, 2, 3… per ride
  round       integer     NOT NULL,             -- search round (only defines the radius)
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
  traceparent   text        NULL,          -- W3C context of the activity, becomes a Kafka header
  created_at    timestamptz NOT NULL DEFAULT now(),   -- becomes the envelope's occurred_at
  published_at  timestamptz NULL
);
CREATE INDEX outbox_pending ON outbox (created_at, event_id) WHERE published_at IS NULL;
```

## Seed (`db/seed/seed.sql`, idempotent)

- `drivers`: ids 1..2000, `name = 'Driver ' || id`, `status = 'AVAILABLE'`.
- `passengers`: ids 1..1000, `name = 'Passenger ' || id`.
- `INSERT … ON CONFLICT DO NOTHING`. The simulator uses ids up to `SIM_DRIVERS` / `SIM_PASSENGERS`, which must be ≤ 2000 / 1000.

## Write rules

1. Every activity that changes a ride does, **in the same transaction**: the change, `UPDATE rides SET version = version + 1 … RETURNING version` and `INSERT INTO outbox` with that `version` (helper `internal/platform/outbox`).
2. Every activity is idempotent: before writing, it checks whether the effect already exists (e.g.: an offer with the same `id`, a ride already in the target status) and, if it exists, returns the previous result **without** inserting another event.
3. No one other than the activities writes to `drivers`, `rides`, `offers`, `payments` and `outbox` (the ride mode also goes through the `SetMode` activity).
4. `rides.status` stays `REQUESTED` until the first offer; `ReserveDriver` changes it to `MATCHING`.

## Critical queries

### Reserve driver (activity `ReserveDriver`)

```sql
-- 1. decision + fencing token
UPDATE drivers
   SET status = 'OFFERED', fence = fence + 1, offer_ride = $ride_id, updated_at = now()
 WHERE id = $driver_id AND status = 'AVAILABLE'
RETURNING fence;
-- 0 rows: if SELECT fence FROM drivers WHERE id=$driver_id AND status='OFFERED' AND offer_ride=$ride_id
--           returns a row → it is a retry of the same reservation, use that fence; otherwise ErrDriverTaken.

-- 2. offer
INSERT INTO offers (id, ride_id, driver_id, seq, round, fence, expires_at)
VALUES ($offer_id, $ride_id, $driver_id, $seq, $round, $fence, $expires_at)
ON CONFLICT (id) DO NOTHING;

-- 3. ride + DriverOffered event (only if the offer was inserted now)
UPDATE rides SET status = 'MATCHING', version = version + 1, updated_at = now()
 WHERE id = $ride_id RETURNING version;
```

### Fence-conditioned writes

```sql
-- confirm (ConfirmRide)
UPDATE drivers SET status = 'ON_TRIP', updated_at = now()
 WHERE id = $driver_id AND fence = $fence AND offer_ride = $ride_id AND status = 'OFFERED';
-- 0 rows → ErrFenceLost (non-retryable): the workflow treats it as a lost offer.

-- release (ExpireOffer, RejectOffer, ReleaseDriver)
UPDATE drivers SET status = 'AVAILABLE', offer_ride = NULL, updated_at = now()
 WHERE id = $driver_id AND fence = $fence AND offer_ride = $ride_id;
-- 0 rows → already released or another ownership: success without effect (idempotent).
```

### Outbox (Relay)

```sql
SELECT event_id, ride_id, type, version, payload, traceparent, created_at
  FROM outbox WHERE published_at IS NULL
 ORDER BY created_at, event_id
 LIMIT $batch;
-- publish all with ack, then:
UPDATE outbox SET published_at = now() WHERE event_id = ANY($ids);
```

Leadership: the Relay keeps a dedicated connection and calls `SELECT pg_try_advisory_lock(727274)` every 2 s until it succeeds; if it loses the connection, it loses leadership and stops publishing immediately.

### Snapshot (Ride API)

```sql
SELECT … FROM rides WHERE status NOT IN ('COMPLETED','CANCELLED','NO_SHOW','NO_DRIVER');
SELECT … FROM offers WHERE status = 'PENDING' AND expires_at > now();
SELECT id, status FROM drivers WHERE status <> 'AVAILABLE';
```
