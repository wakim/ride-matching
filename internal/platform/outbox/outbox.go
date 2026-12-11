package outbox

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"ridematching/internal/contracts/events"
)

// ErrRideNotFound is returned by BumpVersion when no ride has that id.
var ErrRideNotFound = errors.New("outbox: ride not found")

// traceparentValue returns the W3C context of the active span, or nil when
// there is no valid span (the column is then NULL).
func traceparentValue(ctx context.Context) any {
	carrier := propagation.HeaderCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	if tp := carrier.Get(events.HeaderTraceparent); tp != "" {
		return tp
	}
	return nil
}

// Insert writes the envelope to the outbox inside tx. created_at comes from
// Postgres DEFAULT now(); env.OccurredAt is ignored. A repeated event_id is a
// no-op and returns the original created_at.
func Insert(ctx context.Context, tx pgx.Tx, env events.Envelope) (time.Time, error) {
	var createdAt time.Time
	err := tx.QueryRow(ctx, `
		INSERT INTO outbox (event_id, ride_id, type, version, payload, traceparent)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (event_id) DO NOTHING
		RETURNING created_at`,
		env.EventID, env.RideID, string(env.Type), env.Version, []byte(env.Payload),
		traceparentValue(ctx),
	).Scan(&createdAt)
	if err == nil {
		return createdAt.UTC().Truncate(time.Millisecond), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, fmt.Errorf("outbox: insert: %w", err)
	}
	// Insert was skipped because the event already exists.
	if err := tx.QueryRow(ctx, `SELECT created_at FROM outbox WHERE event_id = $1`, env.EventID).Scan(&createdAt); err != nil {
		return time.Time{}, fmt.Errorf("outbox: existing event: %w", err)
	}
	return createdAt.UTC().Truncate(time.Millisecond), nil
}

// BumpVersion increments the ride's version and updated_at in the same
// transaction as the caller's state change.
func BumpVersion(ctx context.Context, tx pgx.Tx, rideID string) (int, error) {
	var version int
	err := tx.QueryRow(ctx, `
		UPDATE rides SET version = version + 1, updated_at = now()
		 WHERE id = $1 RETURNING version`, rideID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrRideNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("outbox: bump version: %w", err)
	}
	return version, nil
}

// Emit bumps the ride version, builds an envelope with a fresh event id and
// inserts the outbox row. The returned envelope has OccurredAt = the
// created_at stored by Postgres.
func Emit(ctx context.Context, tx pgx.Tx, rideID string, now time.Time, p events.Payload) (events.Envelope, error) {
	version, err := BumpVersion(ctx, tx, rideID)
	if err != nil {
		return events.Envelope{}, err
	}
	env, err := events.NewEnvelope(uuid.NewString(), rideID, version, now, p)
	if err != nil {
		return events.Envelope{}, err
	}
	createdAt, err := Insert(ctx, tx, env)
	if err != nil {
		return events.Envelope{}, err
	}
	env.OccurredAt = createdAt
	return env, nil
}
