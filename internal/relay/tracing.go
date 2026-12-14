package relay

import (
	"context"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/kafkax"
	"ridematching/internal/platform/otelx"
)

const tracerName = "ridematching/internal/relay"

type publishSpan struct {
	span trace.Span
}

// startPublishSpans starts one relay.publish span per outbox row, continuing
// the trace carried by the row's stored traceparent when present.
func startPublishSpans(ctx context.Context, rows []OutboxRow, recs []*kgo.Record, start time.Time) []publishSpan {
	tracer := otelx.Tracer(tracerName)
	spans := make([]publishSpan, len(rows))
	for i, row := range rows {
		parent := ctx
		if row.Traceparent != nil && *row.Traceparent != "" {
			parent = kafkax.ContextFromTraceparent(ctx, *row.Traceparent)
		}
		topic := events.TopicRideEvents
		if i < len(recs) && recs[i] != nil {
			topic = recs[i].Topic
		}
		spCtx, sp := tracer.Start(parent, "relay.publish",
			trace.WithTimestamp(start),
			trace.WithSpanKind(trace.SpanKindProducer),
			trace.WithAttributes(
				attribute.String("ride_id", row.RideID),
				attribute.String("event_id", row.EventID),
				attribute.String("event_type", string(row.Type)),
				semconv.MessagingSystemKey.String("kafka"),
				semconv.MessagingDestinationNameKey.String(topic),
				semconv.MessagingOperationTypeKey.String("send"),
			),
		)
		if i < len(recs) && recs[i] != nil {
			kafkax.InjectTrace(spCtx, recs[i])
		}
		spans[i] = publishSpan{span: sp}
	}
	return spans
}

// finishPublishSpans attaches the published topic, partition and offset of
// every record to its span and ends the spans.
func finishPublishSpans(spans []publishSpan, recIndex map[*kgo.Record]int, results kgo.ProduceResults, produceErr error) {
	for _, res := range results {
		if res.Record == nil {
			continue
		}
		i, ok := recIndex[res.Record]
		if !ok || i >= len(spans) {
			continue
		}
		if res.Err != nil {
			spans[i].span.RecordError(res.Err)
			spans[i].span.SetStatus(codes.Error, res.Err.Error())
			continue
		}
		spans[i].span.SetAttributes(kafkax.RecordAttrs(res.Record, "")...)
	}
	for i := range spans {
		if produceErr != nil {
			spans[i].span.RecordError(produceErr)
			spans[i].span.SetStatus(codes.Error, produceErr.Error())
		}
		spans[i].span.End()
	}
}
