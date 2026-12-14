package ingest

import (
	"context"
	"fmt"

	"github.com/twmb/franz-go/pkg/kgo"

	"ridematching/internal/platform/kafkax"
)

// Producer produces a batch of records. ProduceBatch only returns after every
// record was acked and returns an error if any of them failed.
type Producer interface {
	ProduceBatch(ctx context.Context, recs []*kgo.Record) error
}

// KafkaProducer is the franz-go implementation of Producer.
type KafkaProducer struct {
	cl *kgo.Client
}

// NewKafkaProducer wraps a franz-go client created by kafkax.
func NewKafkaProducer(cl *kgo.Client) *KafkaProducer {
	return &KafkaProducer{cl: cl}
}

// ProduceBatch produces the records synchronously. A single ProduceSync per
// batch preserves the order of records with the same key: no goroutine per
// item (kafka.md, architecture.md flow 1).
func (p *KafkaProducer) ProduceBatch(ctx context.Context, recs []*kgo.Record) error {
	if len(recs) == 0 {
		return nil
	}
	results := p.cl.ProduceSync(ctx, recs...)
	if err := kafkax.RecordProduceResults(ctx, results); err != nil {
		return fmt.Errorf("ingest: produce batch: %w", err)
	}
	return nil
}
