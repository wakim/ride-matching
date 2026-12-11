package kafkax

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"ridematching/internal/contracts/events"
)

func init() {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{},
	))
}

func TestHeaders(t *testing.T) {
	r := &kgo.Record{}
	_, ok := Header(r, "event_id")
	assert.False(t, ok)
	SetHeader(r, "event_id", "a")
	SetHeader(r, "type", "DriverOffered")
	SetHeader(r, "event_id", "b")
	assert.Len(t, r.Headers, 2)
	v, ok := Header(r, "event_id")
	assert.True(t, ok)
	assert.Equal(t, "b", v)

	carrier := RecordCarrier{R: r}
	assert.Equal(t, "b", carrier.Get("event_id"))
	assert.Empty(t, carrier.Get("missing"))
	assert.ElementsMatch(t, []string{"event_id", "type"}, carrier.Keys())
	carrier.Set("x", "y")
	assert.Equal(t, "y", carrier.Get("x"))
}

func TestTraceRoundTrip(t *testing.T) {
	traceID, err := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	require.NoError(t, err)
	spanID, err := trace.SpanIDFromHex("00f067aa0ba902b7")
	require.NoError(t, err)
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled, Remote: true,
	})
	require.True(t, sc.IsValid())
	ctx := trace.ContextWithSpanContext(context.Background(), sc)

	r := &kgo.Record{}
	InjectTrace(ctx, r)
	v, ok := Header(r, "traceparent")
	require.True(t, ok)
	assert.Contains(t, v, "4bf92f3577b34da6a3ce929d0e0e4736")

	got := trace.SpanContextFromContext(ExtractTrace(context.Background(), r))
	assert.True(t, got.IsValid())
	assert.Equal(t, sc.TraceID(), got.TraceID())
	assert.Equal(t, sc.SpanID(), got.SpanID())
	assert.True(t, got.IsSampled())

	fromColumn := trace.SpanContextFromContext(ContextFromTraceparent(context.Background(), v))
	assert.Equal(t, sc.TraceID(), fromColumn.TraceID())
	assert.Equal(t, sc.SpanID(), fromColumn.SpanID())
	assert.Equal(t, context.Background(), ContextFromTraceparent(context.Background(), ""))

	assert.Equal(t, ctx, ExtractTrace(ctx, &kgo.Record{}))
}

func TestLocationRecord(t *testing.T) {
	it := events.LocationItem{EntityID: "driver:42", Kind: events.KindDriver, Seq: 1,
		Lat: -22.97, Lng: -43.18, SpeedKmh: 40, Heading: 90, SimTsMs: 1, SentAtMs: 2}
	r, err := LocationRecord(context.Background(), it)
	require.NoError(t, err)
	assert.Equal(t, events.TopicLocations, r.Topic)
	assert.Equal(t, "driver:42", string(r.Key))
	var decoded events.LocationItem
	require.NoError(t, json.Unmarshal(r.Value, &decoded))
	assert.Equal(t, it, decoded)
}

func TestRideEventRecordAndDLQ(t *testing.T) {
	env := events.Envelope{
		EventID: "e-1", Type: events.TypeDriverOffered, RideID: "r-1", Version: 3,
		OccurredAt: time.Date(2026, 12, 10, 21, 0, 0, 123000000, time.UTC),
		Payload:    json.RawMessage(`{"offer_id":"r-1:3"}`),
	}
	r, err := RideEventRecord(context.Background(), env)
	require.NoError(t, err)
	assert.Equal(t, events.TopicRideEvents, r.Topic)
	assert.Equal(t, "r-1", string(r.Key))
	for key, want := range map[string]string{
		events.HeaderEventID: "e-1", events.HeaderType: "DriverOffered",
	} {
		got, ok := Header(r, key)
		require.True(t, ok, key)
		assert.Equal(t, want, got)
	}

	SetHeader(r, "custom", "kept")
	dlq := DLQRecord(r, errors.New("bad json"))
	assert.Equal(t, events.TopicRideEventsDLQ, dlq.Topic)
	assert.Equal(t, r.Key, dlq.Key)
	assert.Equal(t, r.Value, dlq.Value)
	got, ok := Header(dlq, events.HeaderError)
	require.True(t, ok)
	assert.Equal(t, "bad json", got)
	got, ok = Header(dlq, "custom")
	require.True(t, ok)
	assert.Equal(t, "kept", got)
	assert.Equal(t, []byte("bad json"), dlq.Headers[len(dlq.Headers)-1].Value)
}

func TestDeduper(t *testing.T) {
	d := NewDeduper(10)
	e := func(id, ride string, version int) events.Envelope {
		return events.Envelope{EventID: id, RideID: ride, Version: version}
	}
	assert.False(t, d.Seen(e("e1", "r1", 1)))
	assert.True(t, d.Seen(e("e1", "r1", 2)), "same event id ignored")
	assert.True(t, d.Seen(e("e2", "r1", 1)), "lower version ignored")
	assert.False(t, d.Seen(e("e3", "r1", 2)), "higher version accepted")
	assert.True(t, d.Seen(e("e4", "r1", 2)), "equal version ignored")
	assert.False(t, d.Seen(e("e5", "r2", 1)), "another ride accepted")

	// Bounded LRU: with size 2 the oldest event id and ride version are evicted.
	small := NewDeduper(2)
	assert.False(t, small.Seen(e("a", "ra", 1)))
	assert.False(t, small.Seen(e("b", "rb", 1)))
	assert.True(t, small.Seen(e("a", "ra", 2)), "a still present")
	assert.False(t, small.Seen(e("c", "rc", 1)), "c evicts a (the oldest id)")
	assert.True(t, small.Seen(e("b", "rb", 2)), "b still in LRU, ignored")
	assert.False(t, small.Seen(e("a", "ra", 1)), "a was evicted")
}
