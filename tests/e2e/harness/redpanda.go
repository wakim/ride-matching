//go:build e2e

package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"ridematching/internal/contracts/events"
)

// Redpanda reads ride-events with rpk inside the broker pod: the broker
// advertises its internal address, so a Kafka client on the host through a
// port-forward is not reliable (Q01 pitfalls).
type Redpanda struct {
	Kube      *Kube
	Namespace string
	Pod       string
	Container string
}

// Offsets is the next offset per partition.
type Offsets map[int32]int64

// EndOffsets reads the high watermark of every ride-events partition
// (rpk topic describe -p) before a scenario.
func (r *Redpanda) EndOffsets(ctx context.Context) (Offsets, error) {
	out, err := r.Kube.ExecIn(ctx, r.Namespace, r.Pod, r.Container,
		"rpk", "topic", "describe", events.TopicRideEvents, "-p")
	if err != nil {
		return nil, err
	}
	offsets, err := ParsePartitionOffsets(out)
	if err != nil {
		return nil, fmt.Errorf("parse rpk topic describe: %w\n%s", err, out)
	}
	return offsets, nil
}

// ParsePartitionOffsets reads the partition table printed by
// "rpk topic describe <topic> -p", using HIGH-WATERMARK (or
// LAST-STABLE-OFFSET when that column is absent).
func ParsePartitionOffsets(out string) (Offsets, error) {
	lines := strings.Split(out, "\n")
	headerIdx := -1
	var headers []string
	for i, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hasPartition, hasWatermark := false, false
		for _, f := range fields {
			switch strings.ToUpper(f) {
			case "PARTITION":
				hasPartition = true
			case "HIGH-WATERMARK", "LAST-STABLE-OFFSET":
				hasWatermark = true
			}
		}
		if hasPartition && hasWatermark {
			headerIdx = i
			headers = fields
			break
		}
	}
	if headerIdx < 0 {
		return nil, fmt.Errorf("no PARTITION/HIGH-WATERMARK header found")
	}

	partitionCol, watermarkCol := -1, -1
	for i, f := range headers {
		switch strings.ToUpper(f) {
		case "PARTITION":
			partitionCol = i
		case "HIGH-WATERMARK":
			watermarkCol = i
		}
	}
	if watermarkCol < 0 {
		for i, f := range headers {
			if strings.ToUpper(f) == "LAST-STABLE-OFFSET" {
				watermarkCol = i
			}
		}
	}

	offsets := Offsets{}
	for _, line := range lines[headerIdx+1:] {
		fields := strings.Fields(line)
		// Some rpk versions prefix the topic name; align from the right.
		shift := len(fields) - len(headers)
		if shift < 0 || shift > 1 {
			continue
		}
		partitionField := fields[partitionCol+shift]
		watermarkField := fields[watermarkCol+shift]
		partition, err := strconv.ParseInt(partitionField, 10, 32)
		if err != nil {
			continue
		}
		watermark, err := strconv.ParseInt(watermarkField, 10, 64)
		if err != nil {
			continue
		}
		offsets[int32(partition)] = watermark
	}
	if len(offsets) == 0 {
		return nil, fmt.Errorf("partition table is empty")
	}
	return offsets, nil
}

// TopicRecord is one ride-events record read with rpk.
type TopicRecord struct {
	Partition int32
	Offset    int64
	Envelope  events.Envelope
}

// ConsumeRideEvents reads ride-events from fromOffsets (one rpk consumer per
// partition) until settle elapses, returning every record parsed so far.
func (r *Redpanda) ConsumeRideEvents(ctx context.Context, fromOffsets Offsets, settle time.Duration) ([]TopicRecord, error) {
	consumeCtx, cancel := context.WithTimeout(ctx, settle)
	defer cancel()

	var (
		mu      sync.Mutex
		records []TopicRecord
		errs    []string
		wg      sync.WaitGroup
	)
	for partition, offset := range fromOffsets {
		wg.Add(1)
		go func(partition int32, offset int64) {
			defer wg.Done()
			part, err := r.consumePartition(consumeCtx, partition, offset)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err.Error())
				return
			}
			records = append(records, part...)
		}(partition, offset)
	}
	wg.Wait()

	if len(errs) > 0 {
		return records, fmt.Errorf("rpk consume: %s", strings.Join(errs, "; "))
	}
	out := records
	slices.SortFunc(out, func(a, b TopicRecord) int {
		if a.Partition != b.Partition {
			return int(a.Partition - b.Partition)
		}
		return int(a.Offset - b.Offset)
	})
	return out, nil
}

func (r *Redpanda) consumePartition(ctx context.Context, partition int32, offset int64) ([]TopicRecord, error) {
	cmd := exec.CommandContext(ctx, r.Kube.Kubectl, "-n", r.Namespace, "exec", r.Pod, "-c", r.Container, "--",
		"rpk", "topic", "consume", events.TopicRideEvents,
		"-p", strconv.Itoa(int(partition)),
		"-o", strconv.FormatInt(offset, 10),
		"--format", "json",
		"-n", "100000")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	// The consumer is expected to be killed by the settle deadline.
	if ctx.Err() == nil && err != nil {
		return nil, fmt.Errorf("partition %d: %w: %s", partition, err, strings.TrimSpace(out.String()))
	}
	return parseRPKRecords(out.Bytes()), nil
}

type rpkRecord struct {
	Partition int32  `json:"partition"`
	Offset    int64  `json:"offset"`
	Value     string `json:"value"`
}

func parseRPKRecords(raw []byte) []TopicRecord {
	var out []TopicRecord
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var rec rpkRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		var env events.Envelope
		if err := json.Unmarshal([]byte(rec.Value), &env); err != nil {
			continue
		}
		out = append(out, TopicRecord{Partition: rec.Partition, Offset: rec.Offset, Envelope: env})
	}
	return out
}
