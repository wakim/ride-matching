//go:build integration

package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	upstreampgx "github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	postgrescontainer "github.com/testcontainers/testcontainers-go/modules/postgres"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"ridematching/internal/contracts/events"
	rmpgx "ridematching/internal/platform/pgx"
)

const schema = `
CREATE TABLE rides (
  id uuid PRIMARY KEY,
  version integer NOT NULL DEFAULT 0,
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE outbox (
  event_id uuid PRIMARY KEY,
  ride_id uuid NOT NULL,
  type text NOT NULL,
  version integer NOT NULL,
  payload jsonb NOT NULL,
  traceparent text NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  published_at timestamptz NULL
);`

func TestOutboxIntegration(t *testing.T) {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	container, err := postgrescontainer.Run(ctx, "postgres:16",
		postgrescontainer.WithDatabase("rm"),
		postgrescontainer.WithUsername("rm"),
		postgrescontainer.WithPassword("rm"),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })

	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	pool, err := rmpgx.NewPool(ctx, dsn, rmpgx.WithMaxConns(5))
	require.NoError(t, err)
	defer pool.Close()
	require.NoError(t, rmpgx.Ping(ctx, pool))

	_, err = pool.Exec(ctx, schema)
	require.NoError(t, err)

	// WithTx rolls back on error.
	rolledBack := uuid.NewString()
	err = rmpgx.WithTx(ctx, pool, func(tx upstreampgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO rides (id) VALUES ($1)`, rolledBack)
		require.NoError(t, err)
		return errors.New("rollback please")
	})
	require.Error(t, err)
	var count int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM rides WHERE id = $1`, rolledBack).Scan(&count)
	require.NoError(t, err)
	assert.Zero(t, count)

	// WithTx commits on success and Emit bumps version + writes the row.
	rideID := uuid.NewString()
	err = rmpgx.WithTx(ctx, pool, func(tx upstreampgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO rides (id) VALUES ($1)`, rideID)
		require.NoError(t, err)
		return nil
	})
	require.NoError(t, err)

	traceID, err := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	require.NoError(t, err)
	spanID, err := trace.SpanIDFromHex("00f067aa0ba902b7")
	require.NoError(t, err)
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled})
	spanned := trace.ContextWithSpanContext(ctx, sc)

	payload := events.RideCreated{PassengerID: 7,
		Pickup: events.LatLng{Lat: -22.9711, Lng: -43.1822},
		Dest:   events.LatLng{Lat: -22.9035, Lng: -43.1780}}
	var emitted events.Envelope
	err = rmpgx.WithTx(ctx, pool, func(tx upstreampgx.Tx) error {
		var emitErr error
		emitted, emitErr = Emit(spanned, tx, rideID, time.Now(), payload)
		return emitErr
	})
	require.NoError(t, err)
	assert.Equal(t, 1, emitted.Version)
	assert.Equal(t, events.TypeRideCreated, emitted.Type)
	assert.False(t, emitted.OccurredAt.IsZero())

	var version int
	var storedPayload []byte
	var traceparent *string
	err = pool.QueryRow(ctx, `SELECT version, payload, traceparent FROM outbox WHERE event_id = $1`, emitted.EventID).
		Scan(&version, &storedPayload, &traceparent)
	require.NoError(t, err)
	assert.Equal(t, 1, version)
	assert.JSONEq(t, string(emitted.Payload), string(storedPayload))
	require.NotNil(t, traceparent)
	assert.Contains(t, *traceparent, traceID.String())

	// BumpVersion is reflected in rides.
	err = pool.QueryRow(ctx, `SELECT version FROM rides WHERE id = $1`, rideID).Scan(&version)
	require.NoError(t, err)
	assert.Equal(t, 1, version)

	// No span -> NULL traceparent. Repeated Insert -> no duplicate row.
	second := events.Envelope{
		EventID: uuid.NewString(), RideID: rideID, Type: events.TypeTripStarted,
		Version: 2, Payload: json.RawMessage(`{"driver_id":42}`),
	}
	err = rmpgx.WithTx(ctx, pool, func(tx upstreampgx.Tx) error {
		created, err := Insert(ctx, tx, second)
		require.NoError(t, err)
		assert.False(t, created.IsZero())
		again, err := Insert(ctx, tx, second)
		require.NoError(t, err)
		assert.Equal(t, created, again)
		return nil
	})
	require.NoError(t, err)
	err = pool.QueryRow(ctx, `SELECT traceparent FROM outbox WHERE event_id = $1`, second.EventID).Scan(&traceparent)
	require.NoError(t, err)
	assert.Nil(t, traceparent)
	err = pool.QueryRow(ctx, `SELECT count(*) FROM outbox`).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 2, count)

	// BumpVersion on a missing ride returns ErrRideNotFound.
	err = rmpgx.WithTx(ctx, pool, func(tx upstreampgx.Tx) error {
		_, err := BumpVersion(ctx, tx, uuid.NewString())
		return err
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrRideNotFound))
}
