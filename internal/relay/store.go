package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"ridematching/internal/contracts/events"
)

const (
	queryFetchPending = `SELECT event_id, ride_id, type, version, payload, traceparent, created_at
		  FROM outbox WHERE published_at IS NULL
		 ORDER BY created_at, event_id
		 LIMIT $1`
	queryMarkPublished = "UPDATE outbox SET published_at = now() WHERE event_id = ANY($1)"
	queryPendingStats  = `SELECT count(*), coalesce(extract(epoch FROM now() - min(created_at)), 0)
		  FROM outbox WHERE published_at IS NULL`
)

// OutboxRow is one pending outbox row. Traceparent is nil when the column
// is NULL; Payload is the raw jsonb, never re-decoded.
type OutboxRow struct {
	EventID     string
	RideID      string
	Type        events.EventType
	Version     int
	Payload     json.RawMessage
	Traceparent *string
	CreatedAt   time.Time
}

// Store is the outbox access used by Relay.
type Store interface {
	FetchPending(ctx context.Context, limit int) ([]OutboxRow, error)
	MarkPublished(ctx context.Context, ids []string) error
	PendingStats(ctx context.Context) (count int64, oldestSeconds float64, err error)
}

// PGStore reads and marks the outbox through the shared pgx pool. The
// advisory lock connection is deliberately not used here: a slow query
// must not delay the leader's heartbeat.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewStore builds a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

// FetchPending returns the oldest unpublished rows, in outbox order.
func (s *PGStore) FetchPending(ctx context.Context, limit int) ([]OutboxRow, error) {
	rows, err := s.pool.Query(ctx, queryFetchPending, limit)
	if err != nil {
		return nil, fmt.Errorf("relay: fetch pending: %w", err)
	}
	defer rows.Close()

	var out []OutboxRow
	for rows.Next() {
		var (
			row             OutboxRow
			eventID, rideID pgtype.UUID
			eventType       string
			payload         []byte
			traceparent     pgtype.Text
		)
		if err := rows.Scan(&eventID, &rideID, &eventType, &row.Version, &payload,
			&traceparent, &row.CreatedAt); err != nil {
			return nil, fmt.Errorf("relay: scan outbox row: %w", err)
		}
		row.EventID = eventID.String()
		row.RideID = rideID.String()
		row.Type = events.EventType(eventType)
		row.Payload = json.RawMessage(payload)
		if traceparent.Valid && traceparent.String != "" {
			tp := traceparent.String
			row.Traceparent = &tp
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("relay: iterate outbox rows: %w", err)
	}
	return out, nil
}

// MarkPublished stamps the acked batch. An empty batch is a no-op.
func (s *PGStore) MarkPublished(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	uids := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return fmt.Errorf("relay: invalid event id %q: %w", id, err)
		}
		uids = append(uids, pgtype.UUID{Bytes: [16]byte(parsed), Valid: true})
	}
	if _, err := s.pool.Exec(ctx, queryMarkPublished, uids); err != nil {
		return fmt.Errorf("relay: mark published: %w", err)
	}
	return nil
}

// PendingStats reports the backlog visible to every replica, leader or not.
func (s *PGStore) PendingStats(ctx context.Context) (int64, float64, error) {
	var (
		count  int64
		oldest float64
	)
	if err := s.pool.QueryRow(ctx, queryPendingStats).Scan(&count, &oldest); err != nil {
		return 0, 0, fmt.Errorf("relay: pending stats: %w", err)
	}
	return count, oldest, nil
}
