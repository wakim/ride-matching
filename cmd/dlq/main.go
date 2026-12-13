// Command dlq inspects and replays the ride-events dead-letter queue.
//
// It is a short-lived tool, like migrate: it does not start the admin server
// that every long-lived service runs (documented exception to conventions.md).
// Kafka is not reachable from the host (the broker advertises its internal
// address), so the make targets run it as a one-off pod in the cluster.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/config"
	"ridematching/internal/platform/kafkax"
	"ridematching/internal/platform/logx"
)

const (
	defaultLimit = 20
	// firstPollTimeout covers metadata discovery and the first fetch; after a
	// fetch with records, pollTimeout ends the read once the DLQ is exhausted.
	firstPollTimeout = 10 * time.Second
	pollTimeout      = 2 * time.Second
	produceTimeout   = 10 * time.Second
	// headerReplayedAt marks a replayed record (kafka.md).
	headerReplayedAt = "replayed_at"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("dlq failed", "error", err)
		os.Exit(1)
	}
}

type options struct {
	list   bool
	replay bool
	dryRun bool
	limit  int
}

func parseOptions(args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet("dlq", flag.ContinueOnError)
	fs.BoolVar(&o.list, "list", false, "list records of "+events.TopicRideEventsDLQ)
	fs.BoolVar(&o.replay, "replay", false, "produce the records back to "+events.TopicRideEvents)
	fs.BoolVar(&o.dryRun, "dry-run", false, "with --replay, print what would be produced")
	fs.IntVar(&o.limit, "limit", defaultLimit, "maximum number of records")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	switch {
	case o.list && o.replay:
		return options{}, errors.New("dlq: --list and --replay are mutually exclusive")
	case !o.list && !o.replay:
		return options{}, errors.New("dlq: one of --list or --replay is required")
	}
	if o.limit <= 0 {
		return options{}, fmt.Errorf("dlq: --limit must be > 0, got %d", o.limit)
	}
	if o.dryRun && !o.replay {
		return options{}, errors.New("dlq: --dry-run requires --replay")
	}
	return o, nil
}

func run(args []string) error {
	opts, err := parseOptions(args)
	if err != nil {
		return err
	}
	cfg, err := config.Load("dlq")
	if err != nil {
		return fmt.Errorf("dlq: config: %w", err)
	}
	logger := logx.New(cfg.ServiceName, cfg.LogLevel, os.Stdout)
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// No consumer group: read the DLQ from the beginning, as a manual
	// inspection consumer (kafka.md).
	cl, err := kafkax.NewClient(cfg.KafkaBrokers,
		kgo.ConsumeTopics(events.TopicRideEventsDLQ),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	if err != nil {
		return err
	}
	defer cl.Close()

	records, err := readDLQ(ctx, cl, opts.limit)
	if err != nil {
		return err
	}

	if opts.list {
		list(records)
		fmt.Printf("listed %d\n", len(records))
		logger.Info("dlq listed", "count", len(records), "topic", events.TopicRideEventsDLQ)
		return nil
	}

	replayed, failed := replay(ctx, cl, records, opts.dryRun, logger)
	fmt.Printf("replayed %d, failed %d\n", replayed, failed)
	logger.Info("dlq replayed", "count", replayed, "failed", failed, "topic", events.TopicRideEvents)
	if failed > 0 {
		return fmt.Errorf("dlq: %d record(s) failed to replay", failed)
	}
	return nil
}

// readDLQ collects at most limit records from the start of the DLQ. It stops
// when the limit is reached or a poll brings nothing new.
func readDLQ(ctx context.Context, cl *kgo.Client, limit int) ([]*kgo.Record, error) {
	records := make([]*kgo.Record, 0, limit)
	timeout := firstPollTimeout
	for len(records) < limit {
		pollCtx, cancel := context.WithTimeout(ctx, timeout)
		fetches := cl.PollFetches(pollCtx)
		cancel()
		if err := ctx.Err(); err != nil {
			return records, err
		}
		var fetchErr error
		fetches.EachError(func(topic string, partition int32, err error) {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return
			}
			if fetchErr == nil {
				fetchErr = fmt.Errorf("dlq: fetch %s/%d: %w", topic, partition, err)
			}
		})
		if fetchErr != nil {
			return records, fetchErr
		}
		n := 0
		fetches.EachRecord(func(rec *kgo.Record) {
			n++
			if len(records) < limit {
				records = append(records, rec)
			}
		})
		if n == 0 {
			break
		}
		timeout = pollTimeout
	}
	return records, nil
}

// list prints offset, key, type and error header of each record.
func list(records []*kgo.Record) {
	for _, rec := range records {
		errorHeader, ok := kafkax.Header(rec, events.HeaderError)
		if !ok || errorHeader == "" {
			errorHeader = "-"
		}
		fmt.Printf("offset=%d key=%s type=%s error=%q\n", rec.Offset, keyOrDash(rec), recordType(rec), errorHeader)
	}
}

// replay produces the records back to ride-events with the original key and
// headers, dropping error and adding replayed_at. It returns the counts of
// succeeded and failed records.
func replay(ctx context.Context, cl *kgo.Client, records []*kgo.Record, dryRun bool, log *slog.Logger) (replayed, failed int) {
	for _, rec := range records {
		out := replayRecord(rec)
		if dryRun {
			fmt.Printf("dry-run offset=%d key=%s type=%s\n", rec.Offset, keyOrDash(rec), recordType(rec))
			replayed++
			continue
		}
		produceCtx, cancel := context.WithTimeout(ctx, produceTimeout)
		err := kafkax.SyncProduce(produceCtx, cl, out)
		cancel()
		if err != nil {
			failed++
			log.Warn("dlq replay failed", "offset", rec.Offset, "key", string(rec.Key), "error", err)
			continue
		}
		replayed++
	}
	return replayed, failed
}

// replayRecord copies a DLQ record to ride-events without the error header.
func replayRecord(src *kgo.Record) *kgo.Record {
	rec := &kgo.Record{
		Topic: events.TopicRideEvents,
		Key:   append([]byte(nil), src.Key...),
		Value: append([]byte(nil), src.Value...),
	}
	for _, h := range src.Headers {
		if h.Key == events.HeaderError {
			continue
		}
		rec.Headers = append(rec.Headers, kgo.RecordHeader{Key: h.Key, Value: append([]byte(nil), h.Value...)})
	}
	kafkax.SetHeader(rec, headerReplayedAt, time.Now().UTC().Format(time.RFC3339))
	return rec
}

// recordType prefers the type header and falls back to the envelope.
func recordType(rec *kgo.Record) string {
	if t, ok := kafkax.Header(rec, events.HeaderType); ok && t != "" {
		return t
	}
	var env events.Envelope
	if err := json.Unmarshal(rec.Value, &env); err == nil && env.Type != "" {
		return string(env.Type)
	}
	return "-"
}

func keyOrDash(rec *kgo.Record) string {
	if len(rec.Key) == 0 {
		return "-"
	}
	return string(rec.Key)
}
