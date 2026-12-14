package kafkax

import (
	"context"
	"strconv"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	"ridematching/internal/platform/otelx"
)

const tracerName = "ridematching/internal/platform/kafkax"

// RecordAttrs returns the Kafka messaging attributes of rec. group is set only
// for consumer spans.
func RecordAttrs(rec *kgo.Record, group string) []attribute.KeyValue {
	if rec == nil {
		return nil
	}
	attrs := []attribute.KeyValue{
		semconv.MessagingSystemKey.String("kafka"),
		semconv.MessagingDestinationNameKey.String(rec.Topic),
		semconv.MessagingDestinationPartitionIDKey.String(strconv.Itoa(int(rec.Partition))),
		semconv.MessagingKafkaMessageOffsetKey.Int64(rec.Offset),
	}
	if group != "" {
		attrs = append(attrs, semconv.MessagingKafkaConsumerGroupKey.String(group))
	}
	return attrs
}

// TopicAttrs returns the Kafka messaging attributes of a topic partition when
// there is no single record offset to report.
func TopicAttrs(topic string, partition int32, group string) []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		semconv.MessagingSystemKey.String("kafka"),
		semconv.MessagingDestinationNameKey.String(topic),
	}
	if partition >= 0 {
		attrs = append(attrs, semconv.MessagingDestinationPartitionIDKey.String(strconv.Itoa(int(partition))))
	}
	if group != "" {
		attrs = append(attrs, semconv.MessagingKafkaConsumerGroupKey.String(group))
	}
	return attrs
}

// StartProduce starts a producer span for a batch of records. topic may be
// empty when the batch spans multiple topics.
func StartProduce(ctx context.Context, topic string, count int) (context.Context, trace.Span) {
	attrs := []attribute.KeyValue{
		semconv.MessagingSystemKey.String("kafka"),
		semconv.MessagingOperationTypeKey.String("send"),
	}
	if topic != "" {
		attrs = append(attrs, semconv.MessagingDestinationNameKey.String(topic))
	}
	if count > 0 {
		attrs = append(attrs, semconv.MessagingBatchMessageCountKey.Int(count))
	}
	return otelx.Tracer(tracerName).Start(ctx, "kafka.produce",
		trace.WithAttributes(attrs...),
		trace.WithSpanKind(trace.SpanKindProducer),
	)
}

// StartConsume starts a consumer span for rec. The traceparent header of the
// record, when present, becomes the parent of the span.
func StartConsume(ctx context.Context, rec *kgo.Record, group string) (context.Context, trace.Span) {
	ctx = ExtractTrace(ctx, rec)
	attrs := []attribute.KeyValue{
		semconv.MessagingOperationTypeKey.String("process"),
	}
	attrs = append(attrs, RecordAttrs(rec, group)...)
	return otelx.Tracer(tracerName).Start(ctx, "kafka.consume",
		trace.WithAttributes(attrs...),
		trace.WithSpanKind(trace.SpanKindConsumer),
	)
}

// StartConsumeBatch starts a consumer span for a polled batch of records of
// one topic partition.
func StartConsumeBatch(ctx context.Context, topic string, partition int32, group string, count int) (context.Context, trace.Span) {
	attrs := []attribute.KeyValue{
		semconv.MessagingOperationTypeKey.String("process"),
	}
	attrs = append(attrs, TopicAttrs(topic, partition, group)...)
	if count > 0 {
		attrs = append(attrs, semconv.MessagingBatchMessageCountKey.Int(count))
	}
	return otelx.Tracer(tracerName).Start(ctx, "kafka.consume_batch",
		trace.WithAttributes(attrs...),
		trace.WithSpanKind(trace.SpanKindConsumer),
	)
}

func recordSpanError(span trace.Span, err error) {
	if err == nil {
		return
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

// startProduceBatch derives the topic of a homogeneous batch and starts its
// producer span.
func startProduceBatch(ctx context.Context, recs []*kgo.Record) (context.Context, trace.Span) {
	topic := ""
	if len(recs) > 0 && recs[0] != nil {
		topic = recs[0].Topic
		for _, rec := range recs[1:] {
			if rec == nil || rec.Topic != topic {
				topic = ""
				break
			}
		}
	}
	return StartProduce(ctx, topic, len(recs))
}

var (
	messageOffsetMinKey = attribute.Key("messaging.kafka.message.offset.min")
	messageOffsetMaxKey = attribute.Key("messaging.kafka.message.offset.max")
)

// RecordProduceResults attaches the produced topic, partitions and offset
// range to the active span in ctx, records every failed record as a span event
// and returns the first produce error. Large batches are aggregated per
// topic partition so the span stays bounded.
func RecordProduceResults(ctx context.Context, results kgo.ProduceResults) error {
	firstErr := results.FirstErr()
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() || len(results) == 0 {
		return firstErr
	}

	type partitionKey struct {
		topic     string
		partition int32
	}
	type offsetRange struct {
		min, max int64
	}

	ranges := make(map[partitionKey]*offsetRange)
	for _, res := range results {
		if res.Err != nil {
			var attrs []attribute.KeyValue
			if res.Record != nil {
				attrs = append(attrs, RecordAttrs(res.Record, "")...)
			}
			span.RecordError(res.Err, trace.WithAttributes(attrs...))
			continue
		}
		rec := res.Record
		if rec == nil {
			continue
		}
		key := partitionKey{topic: rec.Topic, partition: rec.Partition}
		r := ranges[key]
		if r == nil {
			r = &offsetRange{min: rec.Offset, max: rec.Offset}
			ranges[key] = r
		}
		if rec.Offset < r.min {
			r.min = rec.Offset
		}
		if rec.Offset > r.max {
			r.max = rec.Offset
		}
	}
	if len(ranges) == 0 {
		return firstErr
	}

	topics := make(map[string]struct{})
	var overallMin, overallMax int64
	first := true
	for key, r := range ranges {
		topics[key.topic] = struct{}{}
		if first {
			overallMin, overallMax = r.min, r.max
			first = false
			continue
		}
		if r.min < overallMin {
			overallMin = r.min
		}
		if r.max > overallMax {
			overallMax = r.max
		}
	}

	var attrs []attribute.KeyValue
	if len(ranges) == 1 {
		for key, r := range ranges {
			attrs = append(attrs, TopicAttrs(key.topic, key.partition, "")...)
			attrs = append(attrs,
				messageOffsetMinKey.Int64(r.min),
				messageOffsetMaxKey.Int64(r.max),
			)
			if r.min == r.max {
				attrs = append(attrs, semconv.MessagingKafkaMessageOffsetKey.Int64(r.min))
			}
		}
	} else {
		topic := ""
		if len(topics) == 1 {
			for t := range topics {
				topic = t
			}
		}
		if topic != "" {
			attrs = append(attrs, TopicAttrs(topic, -1, "")...)
		} else {
			attrs = append(attrs, semconv.MessagingSystemKey.String("kafka"))
		}
		attrs = append(attrs,
			messageOffsetMinKey.Int64(overallMin),
			messageOffsetMaxKey.Int64(overallMax),
		)
		for key, r := range ranges {
			eventAttrs := append(TopicAttrs(key.topic, key.partition, ""),
				messageOffsetMinKey.Int64(r.min),
				messageOffsetMaxKey.Int64(r.max),
			)
			span.AddEvent("kafka.produce.partition", trace.WithAttributes(eventAttrs...))
		}
	}
	span.SetAttributes(attrs...)
	return firstErr
}
