// Package logx builds the JSON logger shared by all services.
package logx

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"go.opentelemetry.io/otel/trace"
)

// Attribute keys used in every log record.
const (
	KeyService  = "service"
	KeyTraceID  = "trace_id"
	KeySpanID   = "span_id"
	KeyRideID   = "ride_id"
	KeyDriverID = "driver_id"
)

// New creates a JSON logger writing to w with a fixed service attribute.
// An invalid level falls back to info. *Context calls add trace_id and
// span_id when ctx contains a valid OTel span.
func New(service, level string, w io.Writer) *slog.Logger {
	lvl, err := ParseLevel(level)
	if err != nil {
		lvl = slog.LevelInfo
	}
	base := slog.NewJSONHandler(w, &slog.HandlerOptions{Level: lvl})
	return slog.New(traceHandler{Handler: base}).With(slog.String(KeyService, service))
}

// ParseLevel converts a level name to slog.Level.
func ParseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("logx: invalid level %q", s)
	}
}

// WithRide returns a logger with the ride_id attribute.
func WithRide(l *slog.Logger, rideID string) *slog.Logger {
	return l.With(slog.String(KeyRideID, rideID))
}

// WithDriver returns a logger with the driver_id attribute.
func WithDriver(l *slog.Logger, driverID int) *slog.Logger {
	return l.With(slog.Int(KeyDriverID, driverID))
}

// traceHandler injects the active span identifiers into each record.
type traceHandler struct {
	slog.Handler
}

func (h traceHandler) Handle(ctx context.Context, record slog.Record) error {
	sc := trace.SpanContextFromContext(ctx)
	if sc.IsValid() {
		record.AddAttrs(
			slog.String(KeyTraceID, sc.TraceID().String()),
			slog.String(KeySpanID, sc.SpanID().String()),
		)
	}
	return h.Handler.Handle(ctx, record)
}

func (h traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return traceHandler{Handler: h.Handler.WithAttrs(attrs)}
}

func (h traceHandler) WithGroup(name string) slog.Handler {
	return traceHandler{Handler: h.Handler.WithGroup(name)}
}
