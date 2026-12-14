package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/kafkax"
)

// Consumer reads locations and ride-events and feeds the Store, the deduper
// and the Hub. There is a single consumption goroutine; Store and Dedup are
// safe for concurrent use with the ticker.
type Consumer struct {
	cl      *kgo.Client
	store   *Store
	dedup   *Dedup
	hub     *Hub
	metrics *Metrics
	schema  *kafkax.Registry
	log     *slog.Logger
	group   string
}

// NewConsumer creates the Kafka consumer loop. schema may be nil.
func NewConsumer(cl *kgo.Client, store *Store, dedup *Dedup, hub *Hub, metrics *Metrics, schema *kafkax.Registry, log *slog.Logger) *Consumer {
	return &Consumer{
		cl:      cl,
		store:   store,
		dedup:   dedup,
		hub:     hub,
		metrics: metrics,
		schema:  schema,
		log:     log,
		group:   consumerGroup(),
	}
}

// consumerGroup returns the per-pod consumer group from kafka.md:
// "gateway-" + POD_NAME. It mirrors config.Load's POD_NAME default (hostname)
// because cmd/gateway builds the Kafka client with events.GatewayGroup(cfg.PodName).
func consumerGroup() string {
	pod := os.Getenv("POD_NAME")
	if pod == "" {
		pod, _ = os.Hostname()
	}
	return events.GatewayGroup(pod)
}

// Run polls until ctx is canceled or the client is closed.
func (c *Consumer) Run(ctx context.Context) {
	for {
		fetches := c.cl.PollFetches(ctx)
		if fetches.IsClientClosed() || ctx.Err() != nil {
			return
		}
		fetches.EachError(func(topic string, partition int32, err error) {
			if errors.Is(err, context.Canceled) {
				return
			}
			c.log.Warn("kafka fetch error", "topic", topic, "partition", partition, "error", err)
		})
		fetches.EachRecord(func(rec *kgo.Record) { c.handle(ctx, rec) })
	}
}

func (c *Consumer) handle(ctx context.Context, rec *kgo.Record) {
	switch rec.Topic {
	case events.TopicLocations:
		c.handleLocation(rec)
	case events.TopicRideEvents:
		c.handleRideEvent(ctx, rec)
	}
}

func (c *Consumer) handleLocation(rec *kgo.Record) {
	var it events.LocationItem
	if err := json.Unmarshal(rec.Value, &it); err != nil {
		// locations has no DLQ (kafka.md): count and log only.
		c.metrics.BadMessages.WithLabelValues(rec.Topic).Inc()
		c.log.Warn("bad location record", "error", err)
		return
	}
	if err := c.schema.ValidateLocation(rec.Value); err != nil {
		c.metrics.BadMessages.WithLabelValues(rec.Topic).Inc()
		c.log.Warn("location record does not match the schema", "error", err)
		return
	}
	c.store.Upsert(it, time.Now())
	c.metrics.LocationRecords.Inc()
}

func (c *Consumer) handleRideEvent(ctx context.Context, rec *kgo.Record) {
	_, span := kafkax.StartConsume(ctx, rec, c.group)
	defer span.End()
	if len(rec.Key) > 0 {
		span.SetAttributes(attribute.String("ride_id", string(rec.Key)))
	}
	if id, ok := kafkax.Header(rec, events.HeaderEventID); ok {
		span.SetAttributes(attribute.String("event_id", id))
	}

	var env events.Envelope
	if err := json.Unmarshal(rec.Value, &env); err != nil {
		recordEventError(span, err)
		c.metrics.RideEvents.WithLabelValues("dlq").Inc()
		c.sendDLQ(rec, err)
		return
	}
	if env.RideID != "" {
		span.SetAttributes(attribute.String("ride_id", env.RideID))
	}
	if env.EventID != "" {
		span.SetAttributes(attribute.String("event_id", env.EventID))
	}
	if env.Type != "" {
		span.SetAttributes(attribute.String("event_type", string(env.Type)))
	}
	if err := c.schema.ValidateRideEvent(rec.Value); err != nil {
		recordEventError(span, err)
		c.metrics.RideEvents.WithLabelValues("dlq").Inc()
		c.sendDLQ(rec, err)
		return
	}
	if env.EventID == "" {
		if id, ok := kafkax.Header(rec, events.HeaderEventID); ok {
			env.EventID = id
		}
	}
	if env.EventID == "" {
		err := errors.New("gateway: ride event without event_id")
		recordEventError(span, err)
		c.metrics.RideEvents.WithLabelValues("dlq").Inc()
		c.sendDLQ(rec, err)
		return
	}
	if c.dedup.Seen(env) {
		// Both a repeated event_id and version <= last seen for the ride.
		c.metrics.RideEvents.WithLabelValues("duplicate").Inc()
		return
	}
	c.hub.BroadcastRideEvent(rec.Value)
	c.metrics.RideEvents.WithLabelValues("forwarded").Inc()
}

func recordEventError(span trace.Span, err error) {
	if err == nil {
		return
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

// sendDLQ produces the bad record asynchronously with the original key,
// value and headers plus an error header. Each pod sends its own copy, which
// is acceptable (kafka.md).
func (c *Consumer) sendDLQ(rec *kgo.Record, cause error) {
	dlq := kafkax.DLQRecord(rec, cause)
	c.cl.Produce(context.Background(), dlq, func(_ *kgo.Record, err error) {
		if err != nil {
			c.log.Warn("failed to produce to the DLQ", "topic", events.TopicRideEventsDLQ, "error", err)
		}
	})
}
