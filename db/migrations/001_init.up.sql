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
