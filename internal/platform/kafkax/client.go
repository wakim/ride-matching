package kafkax

import (
	"context"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

// NewClient creates a client with the contract producer defaults. Extra opts
// (consumer groups, topics, balancers, ...) are appended.
func NewClient(brokers []string, opts ...kgo.Opt) (*kgo.Client, error) {
	baseOpts := []kgo.Opt{
		kgo.SeedBrokers(brokers...),
		kgo.RequiredAcks(kgo.AllISRAcks()),
		kgo.ProducerLinger(5 * time.Millisecond),
		kgo.ProducerBatchCompression(kgo.SnappyCompression()),
	}
	baseOpts = append(baseOpts, opts...)
	cl, err := kgo.NewClient(baseOpts...)
	if err != nil {
		return nil, fmt.Errorf("kafkax: new client: %w", err)
	}
	return cl, nil
}

// SyncProduce produces all records and waits until every one is acked.
// It returns the first error observed.
func SyncProduce(ctx context.Context, cl *kgo.Client, recs ...*kgo.Record) error {
	if len(recs) == 0 {
		return nil
	}
	ctx, span := startProduceBatch(ctx, recs)
	defer span.End()
	results := make(chan error, len(recs))
	for _, rec := range recs {
		cl.Produce(ctx, rec, func(_ *kgo.Record, err error) { results <- err })
	}
	var firstErr error
	for i := 0; i < len(recs); i++ {
		select {
		case err := <-results:
			if err != nil && firstErr == nil {
				firstErr = fmt.Errorf("kafkax: produce: %w", err)
			}
		case <-ctx.Done():
			err := fmt.Errorf("kafkax: produce: %w", ctx.Err())
			recordSpanError(span, err)
			return err
		}
	}
	if firstErr != nil {
		recordSpanError(span, firstErr)
	} else if len(recs) == 1 {
		span.SetAttributes(RecordAttrs(recs[0], "")...)
	}
	return firstErr
}

// Ping is a readiness check for httpx.Check.
func Ping(ctx context.Context, cl *kgo.Client) error {
	if err := cl.Ping(ctx); err != nil {
		return fmt.Errorf("kafkax: ping: %w", err)
	}
	return nil
}
