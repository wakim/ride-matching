package simulator

import (
	"container/list"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/kafkax"
)

// eventIDLRU is the bounded event_id deduper required by kafka.md. It is
// accessed only by the Kafka goroutine, but keeps a mutex so it can also be
// used by a test that calls the handler directly.
type eventIDLRU struct {
	mu    sync.Mutex
	size  int
	ids   map[string]*list.Element
	order *list.List
}

func newEventIDLRU(size int) *eventIDLRU {
	if size < 1 {
		size = 1
	}
	return &eventIDLRU{
		size:  size,
		ids:   make(map[string]*list.Element, size),
		order: list.New(),
	}
}

// Seen reports whether id was already seen; a new id is recorded.
func (l *eventIDLRU) Seen(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.ids[id]; ok {
		return true
	}
	l.order.PushFront(id)
	l.ids[id] = l.order.Front()
	for l.order.Len() > l.size {
		oldest := l.order.Back()
		delete(l.ids, oldest.Value.(string))
		l.order.Remove(oldest)
	}
	return false
}

// startConsumer discovers the partitions of ride-events and pins every
// partition at the current end offset BEFORE the snapshot is fetched, then
// starts the polling goroutine. No consumer group and no commits are used.
func (f *RideFollower) startConsumer(ctx context.Context) error {
	if f.deps.Kafka == nil {
		return fmt.Errorf("simulator: ride-events kafka client is nil")
	}
	f.consumerMu.Lock()
	defer f.consumerMu.Unlock()
	if f.consuming {
		return nil
	}

	// Only pinning is bounded: consumption must keep running for the whole
	// life of the simulator, not just the recovery window.
	pinCtx, cancel := context.WithTimeout(ctx, recoveryTimeout)
	defer cancel()

	adm := kadm.NewClient(f.deps.Kafka)
	md, err := adm.Metadata(pinCtx, events.TopicRideEvents)
	if err != nil {
		return fmt.Errorf("simulator: ride-events metadata: %w", err)
	}
	td, ok := md.Topics[events.TopicRideEvents]
	if !ok {
		return fmt.Errorf("simulator: topic %s not found", events.TopicRideEvents)
	}
	if td.Err != nil {
		return fmt.Errorf("simulator: topic %s: %w", events.TopicRideEvents, td.Err)
	}
	partitions := td.Partitions.Numbers()
	if len(partitions) != events.PartitionsRideEvents {
		f.log.Warn("ride-events partition count differs from contract",
			"got", len(partitions), "want", events.PartitionsRideEvents)
	}
	if len(partitions) == 0 {
		return fmt.Errorf("simulator: topic %s has no partitions", events.TopicRideEvents)
	}

	ends, err := adm.ListEndOffsets(pinCtx, events.TopicRideEvents)
	if err != nil {
		return fmt.Errorf("simulator: ride-events end offsets: %w", err)
	}
	if err := ends.Error(); err != nil {
		return fmt.Errorf("simulator: ride-events end offsets: %w", err)
	}
	offsets := ends.KOffsets()
	topicOffsets := offsets[events.TopicRideEvents]
	if topicOffsets == nil {
		topicOffsets = make(map[int32]kgo.Offset)
	}
	for _, p := range partitions {
		if _, exists := topicOffsets[p]; !exists {
			lo, found := ends.Lookup(events.TopicRideEvents, p)
			if !found {
				return fmt.Errorf("simulator: no end offset for %s/%d", events.TopicRideEvents, p)
			}
			topicOffsets[p] = kgo.NewOffset().At(lo.Offset)
		}
	}
	offsets[events.TopicRideEvents] = topicOffsets

	// Direct consumption: no ConsumerGroup, no commits.
	f.deps.Kafka.AddConsumePartitions(offsets)
	f.consuming = true
	f.log.Info("ride-events consumer pinned at end offsets", "partitions", len(topicOffsets))
	go f.consumeLoop(ctx)
	return nil
}

// retryConsumer keeps trying to reach ride-events every 10 s after a failed
// boot attempt. The first success stops the loop.
func (f *RideFollower) retryConsumer(ctx context.Context) {
	ticker := time.NewTicker(consumerRetry)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		f.consumerMu.Lock()
		done := f.consuming
		f.consumerMu.Unlock()
		if done {
			return
		}
		err := f.startConsumer(ctx)
		if err != nil {
			f.log.Warn("ride-events consumer retry failed", "err", err)
			continue
		}
		return
	}
}

// consumeLoop only decodes, deduplicates and enqueues. All effects happen on
// the engine goroutine in BeforeTick; WorldControl is not thread safe.
func (f *RideFollower) consumeLoop(ctx context.Context) {
	for {
		fetches := f.deps.Kafka.PollFetches(ctx)
		if errs := fetches.Errors(); len(errs) > 0 {
			for _, err := range errs {
				f.log.Warn("ride-events fetch error", "err", err)
			}
		}
		fetches.EachRecord(func(rec *kgo.Record) {
			if rec.Topic == events.TopicRideEvents {
				f.enqueueRecord(ctx, rec)
			}
		})
		if ctx.Err() != nil {
			return
		}
	}
}

// enqueueRecord sends one decoded envelope to the engine goroutine.
func (f *RideFollower) enqueueRecord(ctx context.Context, rec *kgo.Record) {
	var env events.Envelope
	if err := json.Unmarshal(rec.Value, &env); err != nil {
		f.deadLetter(ctx, rec, err)
		f.countEvent(events.EventType("unknown"), "bad_message")
		return
	}
	if err := f.deps.Schema.ValidateRideEvent(rec.Value); err != nil {
		f.deadLetter(ctx, rec, err)
		f.countEvent(env.Type, "bad_message")
		return
	}

	id, _ := kafkax.Header(rec, events.HeaderEventID)
	if id == "" {
		id = env.EventID
	}
	if id == "" {
		// A malformed envelope without an event_id must not collapse every
		// record into one dedupe entry.
		id = fmt.Sprintf("%s:%d:%d", rec.Topic, rec.Partition, rec.Offset)
	}
	if f.dedupe.Seen(id) {
		f.countEvent(env.Type, "duplicate")
		return
	}

	select {
	case f.queue <- env:
	case <-ctx.Done():
	}
}

// deadLetter copies an undecodable record to ride-events.dlq with the error
// header (kafka.md). A DLQ failure is logged but never blocks consumption.
func (f *RideFollower) deadLetter(ctx context.Context, rec *kgo.Record, cause error) {
	if f.deps.Kafka == nil {
		return
	}
	produceCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	if err := kafkax.SyncProduce(produceCtx, f.deps.Kafka, kafkax.DLQRecord(rec, cause)); err != nil {
		f.log.Warn("ride-events DLQ produce failed", "err", err)
	}
}
