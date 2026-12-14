package location

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/trace"

	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/kafkax"
)

// maxTraceLinks bounds the record trace links attached to one batch span.
const maxTraceLinks = 8

// partitionBatch is every record of one partition in a polled batch, in
// offset order.
type partitionBatch struct {
	topic         string
	partition     int32
	highWatermark int64
	records       []*kgo.Record
}

// groupFetches groups a Fetches by partition, keeping the records in offset
// order and the partitions sorted.
func groupFetches(fetches kgo.Fetches) []partitionBatch {
	byPartition := make(map[int32]*partitionBatch)
	fetches.EachPartition(func(fp kgo.FetchTopicPartition) {
		if len(fp.Records) == 0 {
			return
		}
		pb := byPartition[fp.Partition]
		if pb == nil {
			pb = &partitionBatch{topic: fp.Topic, partition: fp.Partition}
			byPartition[fp.Partition] = pb
		}
		pb.highWatermark = fp.HighWatermark
		pb.records = append(pb.records, fp.Records...)
	})
	parts := make([]partitionBatch, 0, len(byPartition))
	for _, pb := range byPartition {
		parts = append(parts, *pb)
	}
	slices.SortFunc(parts, func(a, b partitionBatch) int { return cmp.Compare(a.partition, b.partition) })
	return parts
}

// processPartitionWithRetry retries a partition batch with exponential
// backoff until it succeeds or the context is canceled (shutdown).
func (p *Processor) processPartitionWithRetry(ctx context.Context, part partitionBatch) error {
	backoff := retryBackoff
	for attempt := 0; ; attempt++ {
		err := p.processPartition(ctx, part)
		if err == nil {
			p.failures.Store(0)
			p.ready.Store(true)
			return nil
		}

		p.metrics.BatchRetries.Inc()
		if p.failures.Add(1) >= readyFailures {
			p.ready.Store(false)
		}
		p.log.Warn("partition retry", "partition", part.partition, "attempt", attempt, "error", err)

		if ctx.Err() != nil {
			return ctx.Err()
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff *= 2
		if backoff > maxRetryBackoff {
			backoff = maxRetryBackoff
		}
	}
}

// processPartition decodes a partition batch, writes the GEO/last_seen
// pipeline and delivers the driver items with ride_id to the TripHandler, in
// order.
func (p *Processor) processPartition(ctx context.Context, part partitionBatch) error {
	start := time.Now()
	defer func() { p.metrics.PartitionDuration.Observe(time.Since(start).Seconds()) }()
	baseCtx := ctx
	ctx, span := kafkax.StartConsumeBatch(ctx, part.topic, part.partition, p.opts.Group, len(part.records))
	defer span.End()
	// StartConsumeBatch starts a fresh root; link the ingest traces carried by
	// the records instead of creating one span per record. Links are added
	// right after creation because the helper does not take span options; the
	// study sampler is AlwaysSample, so no sampling decision is lost.
	for _, link := range batchTraceLinks(baseCtx, part.records, maxTraceLinks) {
		span.AddLink(link)
	}

	items := make([]decodedItem, 0, len(part.records))
	for _, rec := range part.records {
		if err := p.schema.ValidateLocation(rec.Value); err != nil {
			p.metrics.Records.WithLabelValues("bad").Inc()
			p.metrics.BadMessages.Inc()
			p.logBadMessage(part.partition, rec.Offset, err)
			continue
		}
		it, err := decode(rec.Value)
		if err != nil {
			p.metrics.Records.WithLabelValues("bad").Inc()
			p.metrics.BadMessages.Inc()
			p.logBadMessage(part.partition, rec.Offset, err)
			continue
		}
		// With a traceparent header this is the producer's remote context;
		// without one it falls back to the batch span context.
		it.traceCtx = kafkax.ExtractTrace(ctx, rec)
		items = append(items, it)
	}
	p.metrics.Records.WithLabelValues("ok").Add(float64(len(items)))
	if len(items) == 0 {
		return nil
	}

	if err := p.writeGeo(ctx, items); err != nil {
		return err
	}

	var trip []TripItem
	for _, it := range items {
		if it.Kind == events.KindDriver && it.RideID != "" {
			trip = append(trip, TripItem{Location: it.LocationItem, TraceCtx: it.traceCtx})
		}
	}
	if len(trip) > 0 {
		if err := p.trip.HandleTrip(ctx, part.partition, trip); err != nil {
			return fmt.Errorf("trip handler: %w", err)
		}
	}
	return nil
}

// batchTraceLinks extracts up to limit distinct valid trace contexts from the
// records' traceparent headers, in offset order.
func batchTraceLinks(ctx context.Context, records []*kgo.Record, limit int) []trace.Link {
	links := make([]trace.Link, 0, min(limit, len(records)))
	type linkKey struct {
		traceID trace.TraceID
		spanID  trace.SpanID
	}
	seen := make(map[linkKey]struct{}, cap(links))
	for _, rec := range records {
		if len(links) >= limit {
			break
		}
		sc := trace.SpanContextFromContext(kafkax.ExtractTrace(ctx, rec))
		if !sc.IsValid() || !sc.IsRemote() {
			continue
		}
		key := linkKey{traceID: sc.TraceID(), spanID: sc.SpanID()}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		links = append(links, trace.Link{SpanContext: sc})
	}
	return links
}

// writeGeo sends the GEOADD/ZADD pipeline of the batch in one round-trip.
func (p *Processor) writeGeo(ctx context.Context, items []decodedItem) error {
	cmds, writes := buildGeoCommands(p.vk.B(), items)
	if len(cmds) == 0 {
		return nil
	}
	resps := p.vk.DoMulti(ctx, cmds...)
	var errs []error
	for _, resp := range resps {
		if err := resp.Error(); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("geo pipeline: %w", err)
	}
	for _, w := range writes {
		p.metrics.GeoWrites.WithLabelValues(w.key).Add(float64(w.members))
	}
	return nil
}

// logBadMessage logs at most one bad message per second (the rest are only
// counted) so a stream of garbage cannot flood stdout.
func (p *Processor) logBadMessage(partition int32, offset int64, err error) {
	now := time.Now().UnixNano()
	last := p.lastBadLog.Load()
	if now-last < badLogInterval.Nanoseconds() {
		return
	}
	if !p.lastBadLog.CompareAndSwap(last, now) {
		return
	}
	p.log.Warn("bad location message", "partition", partition, "offset", offset, "error", err)
}

func partitionCount(partitions map[string][]int32) int {
	n := 0
	for _, parts := range partitions {
		n += len(parts)
	}
	return n
}

func partitionList(partitions map[string][]int32) []int32 {
	var out []int32
	for _, parts := range partitions {
		out = append(out, parts...)
	}
	slices.Sort(out)
	return out
}
