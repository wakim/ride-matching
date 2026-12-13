package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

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
}

// NewConsumer creates the Kafka consumer loop. schema may be nil.
func NewConsumer(cl *kgo.Client, store *Store, dedup *Dedup, hub *Hub, metrics *Metrics, schema *kafkax.Registry, log *slog.Logger) *Consumer {
	return &Consumer{cl: cl, store: store, dedup: dedup, hub: hub, metrics: metrics, schema: schema, log: log}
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
		fetches.EachRecord(c.handle)
	}
}

func (c *Consumer) handle(rec *kgo.Record) {
	switch rec.Topic {
	case events.TopicLocations:
		c.handleLocation(rec)
	case events.TopicRideEvents:
		c.handleRideEvent(rec)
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

func (c *Consumer) handleRideEvent(rec *kgo.Record) {
	var env events.Envelope
	if err := json.Unmarshal(rec.Value, &env); err != nil {
		c.metrics.RideEvents.WithLabelValues("dlq").Inc()
		c.sendDLQ(rec, err)
		return
	}
	if err := c.schema.ValidateRideEvent(rec.Value); err != nil {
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
