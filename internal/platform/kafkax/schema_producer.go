package kafkax

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/twmb/franz-go/pkg/kgo"

	"ridematching/internal/contracts/events"
)

// BatchProducer is the synchronous batch producer used by Ingest.
type BatchProducer interface {
	ProduceBatch(ctx context.Context, recs []*kgo.Record) error
}

// ValidatingBatchProducer validates every record before handing it to the
// wrapped producer. Records that do not match their topic schema are counted
// (rm_kafka_schema_invalid_total) and dropped instead of reaching Kafka.
type ValidatingBatchProducer struct {
	next     BatchProducer
	registry *Registry
	log      *slog.Logger
}

// NewValidatingBatchProducer wraps next.
func NewValidatingBatchProducer(next BatchProducer, registry *Registry, log *slog.Logger) *ValidatingBatchProducer {
	if log == nil {
		log = slog.Default()
	}
	return &ValidatingBatchProducer{next: next, registry: registry, log: log}
}

// ProduceBatch validates the batch and produces the valid records.
func (p *ValidatingBatchProducer) ProduceBatch(ctx context.Context, recs []*kgo.Record) error {
	ctx, span := startProduceBatch(ctx, recs)
	defer span.End()
	return p.produceBatch(ctx, recs)
}

func (p *ValidatingBatchProducer) produceBatch(ctx context.Context, recs []*kgo.Record) error {
	if !p.registry.Enabled() {
		return p.next.ProduceBatch(ctx, recs)
	}
	valid := make([]*kgo.Record, 0, len(recs))
	for _, rec := range recs {
		if err := p.registry.ValidateRecord(rec); err != nil {
			p.log.Warn("dropping record that does not match its schema", "topic", rec.Topic, "error", err)
			continue
		}
		valid = append(valid, rec)
	}
	return p.next.ProduceBatch(ctx, valid)
}

// SyncProducer is the synchronous producer used by Relay.
type SyncProducer interface {
	ProduceSync(ctx context.Context, recs ...*kgo.Record) kgo.ProduceResults
}

// ValidatingSyncProducer validates ride-events before producing them. An
// invalid record is copied to ride-events.dlq with an error header instead of
// being published; the result reports success so that the Relay marks the
// outbox row as published (otherwise the same bad row would be retried
// forever).
type ValidatingSyncProducer struct {
	next     SyncProducer
	registry *Registry
	log      *slog.Logger
}

// NewValidatingSyncProducer wraps next.
func NewValidatingSyncProducer(next SyncProducer, registry *Registry, log *slog.Logger) *ValidatingSyncProducer {
	if log == nil {
		log = slog.Default()
	}
	return &ValidatingSyncProducer{next: next, registry: registry, log: log}
}

// ProduceSync validates the records, dead-letters the invalid ones and
// produces the valid ones. Tracing of the individual publishes belongs to
// the caller (Relay owns the per-row relay.publish spans).
func (p *ValidatingSyncProducer) ProduceSync(ctx context.Context, recs ...*kgo.Record) kgo.ProduceResults {
	if !p.registry.Enabled() {
		return p.next.ProduceSync(ctx, recs...)
	}
	results := make(kgo.ProduceResults, 0, len(recs))
	valid := make([]*kgo.Record, 0, len(recs))
	for _, rec := range recs {
		if err := p.registry.ValidateRecord(rec); err != nil {
			eventID, _ := Header(rec, events.HeaderEventID)
			p.log.Warn("ride event does not match its schema, sending it to the DLQ",
				"topic", rec.Topic, "ride_id", string(rec.Key), "event_id", eventID, "error", err)
			dlqRec := DLQRecord(rec, err)
			dlqCtx, dlqSpan := StartProduce(ctx, dlqRec.Topic, 1)
			dlqResults := p.next.ProduceSync(dlqCtx, dlqRec)
			dlqErr := RecordProduceResults(dlqCtx, dlqResults)
			dlqSpan.End()
			if dlqErr != nil {
				results = append(results, kgo.ProduceResult{Record: rec, Err: fmt.Errorf("kafkax: DLQ produce: %w", dlqErr)})
				continue
			}
			results = append(results, dlqResults...)
			continue
		}
		valid = append(valid, rec)
	}
	if len(valid) > 0 {
		results = append(results, p.next.ProduceSync(ctx, valid...)...)
	}
	return results
}
