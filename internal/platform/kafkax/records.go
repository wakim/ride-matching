package kafkax

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"ridematching/internal/contracts/events"
)

// LocationRecord builds a locations record keyed by entity_id (kafka.md).
func LocationRecord(ctx context.Context, it events.LocationItem) (*kgo.Record, error) {
	body, err := json.Marshal(it)
	if err != nil {
		return nil, fmt.Errorf("kafkax: marshal location: %w", err)
	}
	r := &kgo.Record{Topic: events.TopicLocations, Key: []byte(it.EntityID), Value: body}
	InjectTrace(ctx, r)
	return r, nil
}

// RideEventRecord builds a ride-events record with the event_id, type and
// traceparent headers (kafka.md).
func RideEventRecord(ctx context.Context, env events.Envelope) (*kgo.Record, error) {
	body, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("kafkax: marshal ride event: %w", err)
	}
	r := &kgo.Record{Topic: events.TopicRideEvents, Key: []byte(env.RideID), Value: body}
	SetHeader(r, events.HeaderEventID, env.EventID)
	SetHeader(r, events.HeaderType, string(env.Type))
	InjectTrace(ctx, r)
	return r, nil
}

// ContextFromTraceparent extracts a context from the traceparent stored in
// outbox.traceparent (C13). An empty value returns parent unchanged.
func ContextFromTraceparent(parent context.Context, traceparent string) context.Context {
	if traceparent == "" {
		return parent
	}
	carrier := propagation.MapCarrier{events.HeaderTraceparent: traceparent}
	return otel.GetTextMapPropagator().Extract(parent, carrier)
}

// DLQRecord copies a bad record to ride-events.dlq with an "error" header.
func DLQRecord(src *kgo.Record, cause error) *kgo.Record {
	r := &kgo.Record{
		Topic: events.TopicRideEventsDLQ,
		Key:   append([]byte(nil), src.Key...),
		Value: append([]byte(nil), src.Value...),
	}
	r.Headers = append(r.Headers, src.Headers...)
	message := ""
	if cause != nil {
		message = cause.Error()
	}
	SetHeader(r, events.HeaderError, message)
	return r
}
