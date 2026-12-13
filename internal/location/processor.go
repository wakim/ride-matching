package location

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/valkey-io/valkey-go"

	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/kafkax"
)

const (
	maxPollRecords = 5000

	retryBackoff    = 200 * time.Millisecond
	maxRetryBackoff = 5 * time.Second
	commitTimeout   = 5 * time.Second
	readyFailures   = 3
	badLogInterval  = time.Second
	processDeadline = 15 * time.Second
)

// Options configures the Processor.
type Options struct {
	Brokers     []string
	Group       string     // "processor"
	Topic       string     // "locations"
	ResetOffset kgo.Offset // zero value defaults to kgo.NewOffset().AtEnd()
	Trip        TripHandler
	Schema      *kafkax.Registry // optional: validates records after decode
}

// Processor consumes the locations topic in the processor group and keeps
// the GEO indexes and drivers:last_seen up to date in Valkey.
type Processor struct {
	opts    Options
	client  *kgo.Client
	vk      valkey.Client
	metrics *Metrics
	log     *slog.Logger
	trip    TripHandler
	schema  *kafkax.Registry

	ready      atomic.Bool
	failures   atomic.Int32
	lastBadLog atomic.Int64

	mu        sync.Mutex
	processed map[topicPartition]*kgo.Record
	committed map[topicPartition]int64
}

type topicPartition struct {
	topic     string
	partition int32
}

// New builds the Processor and its Kafka consumer. The caller keeps ownership
// of vk (Run does not close it); the Kafka client is closed by Run.
func New(opts Options, vk valkey.Client, m *Metrics, log *slog.Logger) (*Processor, error) {
	if vk == nil {
		return nil, errors.New("location: nil valkey client")
	}
	if opts.Group == "" {
		opts.Group = events.GroupProcessor
	}
	if opts.Topic == "" {
		opts.Topic = events.TopicLocations
	}
	if opts.Trip == nil {
		opts.Trip = NoopTripHandler{}
	}
	if opts.ResetOffset == (kgo.Offset{}) {
		opts.ResetOffset = kgo.NewOffset().AtEnd()
	}
	if m == nil {
		m = NewMetrics(prometheus.NewRegistry())
	}
	if log == nil {
		log = slog.Default()
	}

	p := &Processor{
		opts:      opts,
		vk:        vk,
		metrics:   m,
		log:       log,
		trip:      opts.Trip,
		schema:    opts.Schema,
		processed: make(map[topicPartition]*kgo.Record),
		committed: make(map[topicPartition]int64),
	}
	p.ready.Store(true)

	cl, err := kafkax.NewClient(opts.Brokers,
		kgo.ConsumerGroup(opts.Group),
		kgo.ConsumeTopics(opts.Topic),
		kgo.Balancers(kgo.CooperativeStickyBalancer()),
		kgo.ConsumeResetOffset(opts.ResetOffset),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
		kgo.OnPartitionsAssigned(p.onAssigned),
		kgo.OnPartitionsRevoked(p.onRevoked),
		kgo.OnPartitionsLost(p.onLost),
	)
	if err != nil {
		return nil, err
	}
	p.client = cl
	return p, nil
}

// Ready reports whether the processor is healthy (for /readyz).
func (p *Processor) Ready() bool { return p.ready.Load() }

// Run polls batches until ctx is canceled. An in-flight batch keeps up to
// processDeadline to finish after the cancellation, then the processed
// offsets are committed and the Kafka client leaves the group.
func (p *Processor) Run(ctx context.Context) error {
	workCtx, stopWork := p.workContext(ctx)
	defer stopWork()

	for {
		fetches := p.client.PollRecords(ctx, maxPollRecords)
		if fetches.IsClientClosed() {
			break
		}
		if ctx.Err() != nil && fetches.NumRecords() == 0 {
			break
		}

		p.processBatch(workCtx, fetches)
		p.client.AllowRebalance()

		if ctx.Err() != nil {
			break
		}
	}

	p.finalCommit(workCtx)
	if closer, ok := p.trip.(io.Closer); ok {
		if err := closer.Close(); err != nil {
			p.log.Warn("trip handler close", "error", err)
		}
	}
	p.client.AllowRebalance()
	p.client.Close()
	return nil
}

// workContext returns the context used to process a batch. It is independent
// from the poll context so that SIGTERM only interrupts PollRecords; an
// in-flight batch gets processDeadline to finish before being canceled.
func (p *Processor) workContext(ctx context.Context) (context.Context, context.CancelFunc) {
	workCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			timer := time.NewTimer(processDeadline)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-done:
			}
			cancel()
		case <-done:
		}
	}()
	return workCtx, func() {
		close(done)
		cancel()
	}
}

// processBatch processes every partition of a fetched batch in parallel and
// then commits the partitions that succeeded.
func (p *Processor) processBatch(workCtx context.Context, fetches kgo.Fetches) {
	start := time.Now()

	fetches.EachError(func(topic string, partition int32, err error) {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		p.metrics.FetchErrors.Inc()
		p.log.Warn("fetch error", "topic", topic, "partition", partition, "error", err)
	})

	parts := groupFetches(fetches)
	commits := make([]*kgo.Record, len(parts))
	var wg sync.WaitGroup
	for i := range parts {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			part := parts[i]
			if err := p.processPartitionWithRetry(workCtx, part); err != nil {
				p.log.Warn("partition not processed", "partition", part.partition, "error", err)
				return
			}
			last := part.records[len(part.records)-1]
			commits[i] = last
			p.rememberProcessed(last)
		}(i)
	}
	wg.Wait()

	var recs []*kgo.Record
	for _, rec := range commits {
		if rec != nil {
			recs = append(recs, rec)
		}
	}
	if len(recs) > 0 {
		p.commit(workCtx, recs, "batch")
	}

	for i, rec := range commits {
		if rec == nil {
			continue
		}
		lag := parts[i].highWatermark - (rec.Offset + 1)
		if lag < 0 {
			lag = 0
		}
		p.metrics.Lag.WithLabelValues(strconv.Itoa(int(parts[i].partition))).Set(float64(lag))
	}

	p.metrics.BatchDuration.Observe(time.Since(start).Seconds())
	p.metrics.BatchRecords.Observe(float64(fetches.NumRecords()))
}

// commit commits the given records with a bounded context and records the
// result. Commit failures are logged: the batch is redelivered and idempotent.
func (p *Processor) commit(ctx context.Context, recs []*kgo.Record, reason string) {
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	defer cancel()
	if err := p.client.CommitRecords(commitCtx, recs...); err != nil {
		p.metrics.CommitErrors.Inc()
		p.log.Warn("commit failed", "reason", reason, "error", err)
		return
	}
	p.markCommitted(recs)
}

func (p *Processor) rememberProcessed(rec *kgo.Record) {
	p.mu.Lock()
	p.processed[topicPartition{topic: rec.Topic, partition: rec.Partition}] = rec
	p.mu.Unlock()
}

func (p *Processor) markCommitted(recs []*kgo.Record) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, rec := range recs {
		tp := topicPartition{topic: rec.Topic, partition: rec.Partition}
		if next := rec.Offset + 1; next > p.committed[tp] {
			p.committed[tp] = next
		}
	}
}

// finalCommit commits the last processed offset of every partition that is
// still ahead of what was already committed (safety net after a failed batch
// commit).
func (p *Processor) finalCommit(ctx context.Context) {
	p.mu.Lock()
	recs := make([]*kgo.Record, 0, len(p.processed))
	for tp, rec := range p.processed {
		if rec.Offset+1 > p.committed[tp] {
			recs = append(recs, rec)
		}
	}
	p.mu.Unlock()
	if len(recs) == 0 {
		return
	}
	p.commit(ctx, recs, "final")
}

func (p *Processor) onAssigned(_ context.Context, _ *kgo.Client, assigned map[string][]int32) {
	p.metrics.Rebalances.WithLabelValues("assigned").Inc()
	p.metrics.PartitionsAssigned.Add(float64(partitionCount(assigned)))
	p.log.Info("partitions assigned", "partitions", partitionList(assigned))
}

func (p *Processor) onRevoked(ctx context.Context, cl *kgo.Client, revoked map[string][]int32) {
	p.metrics.Rebalances.WithLabelValues("revoked").Inc()
	p.metrics.PartitionsAssigned.Sub(float64(partitionCount(revoked)))
	p.forgetLag(revoked)
	p.log.Info("partitions revoked", "partitions", partitionList(revoked))

	// Synchronous commit of what has already been processed but maybe not
	// committed (a failed batch commit). Offsets only move forward.
	if ctx.Err() != nil {
		return
	}
	recs := p.pendingFor(revoked)
	if len(recs) == 0 {
		return
	}
	if err := cl.CommitRecords(ctx, recs...); err != nil {
		p.metrics.CommitErrors.Inc()
		p.log.Warn("commit on revoke failed", "error", err)
		return
	}
	p.markCommitted(recs)
}

func (p *Processor) onLost(_ context.Context, _ *kgo.Client, lost map[string][]int32) {
	p.metrics.Rebalances.WithLabelValues("lost").Inc()
	p.metrics.PartitionsAssigned.Sub(float64(partitionCount(lost)))
	p.forgetLag(lost)
	p.log.Warn("partitions lost", "partitions", partitionList(lost))
}

// forgetLag removes the lag gauge of partitions this pod no longer owns.
func (p *Processor) forgetLag(partitions map[string][]int32) {
	for _, parts := range partitions {
		for _, part := range parts {
			p.metrics.Lag.Delete(prometheus.Labels{"partition": strconv.Itoa(int(part))})
		}
	}
}

// pendingFor returns the processed records of the given partitions that are
// still ahead of the last committed offset.
func (p *Processor) pendingFor(partitions map[string][]int32) []*kgo.Record {
	p.mu.Lock()
	defer p.mu.Unlock()
	var recs []*kgo.Record
	for topic, parts := range partitions {
		for _, part := range parts {
			tp := topicPartition{topic: topic, partition: part}
			if rec, ok := p.processed[tp]; ok && rec.Offset+1 > p.committed[tp] {
				recs = append(recs, rec)
			}
		}
	}
	return recs
}
