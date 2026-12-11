package logx

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

type record struct {
	Time    string `json:"time"`
	Level   string `json:"level"`
	Msg     string `json:"msg"`
	Service string `json:"service"`
	TraceID string `json:"trace_id"`
	SpanID  string `json:"span_id"`
	RideID  string `json:"ride_id"`
	Driver  int    `json:"driver_id"`
}

func decode(t *testing.T, b []byte) record {
	t.Helper()
	var rec record
	require.NoError(t, json.Unmarshal(b, &rec))
	return rec
}

func TestNew(t *testing.T) {
	var buf bytes.Buffer
	logger := New("ingest", "debug", &buf)
	logger.Info("hello", "key", "value")

	rec := decode(t, buf.Bytes())
	assert.Equal(t, "ingest", rec.Service)
	assert.Equal(t, "INFO", rec.Level)
	assert.Equal(t, "hello", rec.Msg)
	assert.Empty(t, rec.TraceID)
	assert.Empty(t, rec.SpanID)
	_, err := time.Parse(time.RFC3339Nano, rec.Time)
	require.NoError(t, err)
}

func TestNewInvalidLevelFallsBackToInfo(t *testing.T) {
	_, err := ParseLevel("verbose")
	require.Error(t, err)

	var buf bytes.Buffer
	logger := New("svc", "verbose", &buf)
	logger.Debug("hidden")
	logger.Info("shown")
	rec := decode(t, buf.Bytes())
	assert.Equal(t, "shown", rec.Msg)
	assert.Equal(t, "INFO", rec.Level)
}

func TestParseLevel(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"debug", "DEBUG"},
		{"info", "INFO"},
		{"warn", "WARN"},
		{"error", "ERROR"},
	} {
		lvl, err := ParseLevel(tc.in)
		require.NoError(t, err)
		assert.Equal(t, tc.want, lvl.String())
	}
}

func TestTraceAttributes(t *testing.T) {
	tp := sdktrace.NewTracerProvider()
	ctx, span := tp.Tracer("test").Start(context.Background(), "operation")
	defer span.End()
	sc := span.SpanContext()

	var buf bytes.Buffer
	logger := New("svc", "info", &buf)
	logger.InfoContext(ctx, "with span")
	rec := decode(t, buf.Bytes())
	assert.Equal(t, sc.TraceID().String(), rec.TraceID)
	assert.Equal(t, sc.SpanID().String(), rec.SpanID)

	buf.Reset()
	logger.InfoContext(context.Background(), "without span")
	rec = decode(t, buf.Bytes())
	assert.Empty(t, rec.TraceID)
	assert.Empty(t, rec.SpanID)
}

func TestWithRideAndDriver(t *testing.T) {
	var buf bytes.Buffer
	l := WithDriver(WithRide(New("svc", "info", &buf), "ride-7"), 42)
	l.Info("tagged")

	rec := decode(t, buf.Bytes())
	assert.Equal(t, "ride-7", rec.RideID)
	assert.Equal(t, 42, rec.Driver)
	assert.Equal(t, "svc", rec.Service)
}

func TestWithGroupPreservesHandler(t *testing.T) {
	var buf bytes.Buffer
	l := New("svc", "info", &buf).WithGroup("ctx").With(slog.String("ride", "r1"))
	ctx, span := sdktrace.NewTracerProvider().Tracer("test").Start(context.Background(), "op")
	defer span.End()
	l.InfoContext(ctx, "grouped")

	var payload map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &payload))
	assert.Equal(t, "svc", payload["service"])
	group, ok := payload["ctx"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "r1", group["ride"])
	// slog applies the group to attributes added by the handler too.
	assert.Equal(t, span.SpanContext().TraceID().String(), group["trace_id"])
}
