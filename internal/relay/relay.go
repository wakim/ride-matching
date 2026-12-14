package relay

import (
	"context"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"ridematching/internal/contracts/events"
)

const (
	produceTimeout = 10 * time.Second
	statsInterval  = 5 * time.Second
	statsTimeout   = 2 * time.Second

	defaultBatch    = 200
	defaultPollWait = 100 * time.Millisecond
)

// Producer is the synchronous subset of franz-go used by Relay.
type Producer interface {
	ProduceSync(ctx context.Context, recs ...*kgo.Record) kgo.ProduceResults
}

// Relay publishes pending outbox rows while it is the leader.
type Relay struct {
	store        Store
	producer     Producer
	batch        int
	pollWait     time.Duration
	afterProduce func() error // test hook; nil in production
	m            *Metrics
	log          *slog.Logger
}

// Options configures a Relay.
type Options struct {
	Store        Store
	Producer     Producer
	Batch        int
	PollWait     time.Duration
	AfterProduce func() error
	Metrics      *Metrics
	Log          *slog.Logger
}

// New builds a Relay, applying the contract defaults for empty options.
func New(opts Options) *Relay {
	if opts.Batch <= 0 {
		opts.Batch = defaultBatch
	}
	if opts.PollWait <= 0 {
		opts.PollWait = defaultPollWait
	}
	return &Relay{
		store:        opts.Store,
		producer:     opts.Producer,
		batch:        opts.Batch,
		pollWait:     opts.PollWait,
		afterProduce: opts.AfterProduce,
		m:            opts.Metrics,
		log:          opts.Log,
	}
}

// Lead is the Leader callback: publish until leadCtx is canceled. Every
// batch context derives from leadCtx, so losing leadership interrupts the
// in-flight produce and mark instead of publishing with a stale lock.
func (r *Relay) Lead(leadCtx context.Context) {
	b := &backoff{}
	r.log.Info("relay: publish loop started", "batch", r.batch)

	for leadCtx.Err() == nil {
		rows, err := r.store.FetchPending(leadCtx, r.batch)
		if err != nil {
			r.m.addError("fetch")
			r.log.Warn("relay: fetch pending failed", "error", err)
			if !wait(leadCtx, b.next()) {
				return
			}
			continue
		}
		if len(rows) == 0 {
			if !wait(leadCtx, r.pollWait) {
				return
			}
			continue
		}

		recs := make([]*kgo.Record, 0, len(rows))
		for _, row := range rows {
			rec, err := toRecord(leadCtx, row)
			if err != nil {
				r.m.addError("produce")
				r.log.Warn("relay: build record failed", "event_id", row.EventID, "error", err)
				recs = nil
				break
			}
			recs = append(recs, rec)
		}
		if recs == nil || leadCtx.Err() != nil {
			if recs == nil && !wait(leadCtx, b.next()) {
				return
			}
			continue
		}

		publishStart := time.Now()
		ctx, cancel := context.WithTimeout(leadCtx, produceTimeout)
		recIndex := make(map[*kgo.Record]int, len(recs))
		for i, rec := range recs {
			recIndex[rec] = i
		}
		spans := startPublishSpans(leadCtx, rows, recs, publishStart)
		results := r.producer.ProduceSync(ctx, recs...)
		produceErr := results.FirstErr()
		finishPublishSpans(spans, recIndex, results, produceErr)
		if produceErr != nil {
			cancel()
			r.m.addError("produce")
			r.log.Warn("relay: produce failed", "rows", len(recs), "error", produceErr)
			// Do not mark anything: partial marking could publish version 3
			// before 2. Republishing is safe, consumers dedupe by event_id.
			if !wait(leadCtx, b.next()) {
				return
			}
			continue
		}

		perType := make(map[events.EventType]int, len(rows))
		for _, row := range rows {
			perType[row.Type]++
		}
		for typ, n := range perType {
			r.m.addPublished(string(typ), n)
		}
		r.m.observeBatch(len(recs))
		for _, row := range rows {
			r.log.Debug("relay: event published", "event_id", row.EventID,
				"ride_id", row.RideID, "type", string(row.Type))
		}

		// Simulates a crash after the ack and before marking (integration hook).
		if r.afterProduce != nil {
			if err := r.afterProduce(); err != nil {
				cancel()
				r.log.Warn("relay: afterProduce hook", "error", err)
				return
			}
		}

		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.EventID)
		}
		if err := r.store.MarkPublished(ctx, ids); err != nil {
			r.m.addError("mark")
			r.log.Warn("relay: mark published failed", "rows", len(ids), "error", err)
		}
		cancel()
		r.m.observeDuration(time.Since(publishStart))
		r.log.Debug("relay: batch published", "rows", len(recs),
			"duration_ms", time.Since(publishStart).Milliseconds())
		b.reset()

		if len(rows) < r.batch && !wait(leadCtx, r.pollWait) {
			return
		}
	}
	r.log.Info("relay: publish loop stopped")
}

// RunStats reports the backlog on every replica, leader or not, so the
// queue stays visible while the leader is down.
func (r *Relay) RunStats(ctx context.Context) {
	r.collectStats(ctx)
	ticker := time.NewTicker(statsInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.collectStats(ctx)
		}
	}
}

func (r *Relay) collectStats(ctx context.Context) {
	statsCtx, cancel := context.WithTimeout(ctx, statsTimeout)
	defer cancel()
	count, oldest, err := r.store.PendingStats(statsCtx)
	if err != nil {
		r.m.addError("fetch")
		r.log.Warn("relay: pending stats failed", "error", err)
		return
	}
	r.m.stats(count, oldest)
}
