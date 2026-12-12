package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/kafkax"
)

// toRecord assembles one Kafka record from an outbox row. occurred_at is the
// row's created_at in UTC truncated to milliseconds, and traceparent is
// copied verbatim from the column (the Relay creates no new trace context).
func toRecord(_ context.Context, row OutboxRow) (*kgo.Record, error) {
	env := events.Envelope{
		EventID:    row.EventID,
		Type:       row.Type,
		RideID:     row.RideID,
		Version:    row.Version,
		OccurredAt: row.CreatedAt.UTC().Truncate(time.Millisecond),
		Payload:    row.Payload,
	}
	value, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("relay: marshal envelope %s: %w", row.EventID, err)
	}
	rec := &kgo.Record{
		Topic: events.TopicRideEvents,
		Key:   []byte(row.RideID),
		Value: value,
		Headers: []kgo.RecordHeader{
			{Key: events.HeaderEventID, Value: []byte(row.EventID)},
			{Key: events.HeaderType, Value: []byte(string(row.Type))},
		},
	}
	if row.Traceparent != nil && *row.Traceparent != "" {
		kafkax.SetHeader(rec, events.HeaderTraceparent, *row.Traceparent)
	}
	return rec, nil
}
