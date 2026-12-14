package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"ridematching/internal/contracts/events"
)

// toRecord assembles one Kafka record from an outbox row. occurred_at is the
// row's created_at in UTC truncated to milliseconds. The traceparent header is
// injected by startPublishSpans from the relay.publish span.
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
	return rec, nil
}
