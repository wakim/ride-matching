package pgx

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// otelTracer is a minimal pgx.QueryTracer that turns SQL statements into OTel
// spans. It avoids adding a third-party pgx instrumentation dependency.
type otelTracer struct{ tracer trace.Tracer }

func newOTelTracer(t trace.Tracer) pgx.QueryTracer { return &otelTracer{tracer: t} }

func (t *otelTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	attrs := []attribute.KeyValue{
		attribute.String("db.system", "postgresql"),
		attribute.String("db.statement", data.SQL),
	}
	if op := sqlOperation(data.SQL); op != "" {
		attrs = append(attrs, attribute.String("db.operation", op))
	}
	if conn != nil {
		if cfg := conn.Config(); cfg != nil && cfg.Database != "" {
			attrs = append(attrs, attribute.String("db.namespace", cfg.Database))
		}
	}
	// Query arguments are deliberately never added as attributes.
	ctx, _ = t.tracer.Start(ctx, "pgx.query",
		trace.WithAttributes(attrs...),
		trace.WithSpanKind(trace.SpanKindClient),
	)
	return ctx
}

// sqlOperation returns the first SQL keyword uppercased (SELECT, INSERT, ...).
func sqlOperation(sql string) string {
	fields := strings.Fields(sql)
	if len(fields) == 0 {
		return ""
	}
	return strings.ToUpper(strings.TrimRight(fields[0], ";"))
}

func (t *otelTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	span := trace.SpanFromContext(ctx)
	if data.Err != nil {
		span.RecordError(data.Err)
		span.SetStatus(codes.Error, data.Err.Error())
	}
	span.End()
}
