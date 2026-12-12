-- Idempotent seed (database.md): drivers 1..2000 and passengers 1..1000.
INSERT INTO drivers (id, name, status)
SELECT g, 'Driver ' || g, 'AVAILABLE' FROM generate_series(1, 2000) g
ON CONFLICT DO NOTHING;
INSERT INTO passengers (id, name)
SELECT g, 'Passenger ' || g FROM generate_series(1, 1000) g
ON CONFLICT DO NOTHING;
