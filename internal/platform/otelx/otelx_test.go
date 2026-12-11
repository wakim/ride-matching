package otelx

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

func TestSetupEmptyEndpoint(t *testing.T) {
	shutdown, err := Setup(context.Background(), Options{ServiceName: "svc"})
	require.NoError(t, err)
	require.NotNil(t, shutdown)
	require.NoError(t, shutdown(context.Background()))

	assert.NotNil(t, Tracer("test"))
	assert.NotNil(t, Meter("test"))
}

func TestSetupInstallsPropagator(t *testing.T) {
	shutdown, err := Setup(context.Background(), Options{ServiceName: "svc", PodName: "pod-1"})
	require.NoError(t, err)
	require.NotNil(t, shutdown)
	defer func() { require.NoError(t, shutdown(context.Background())) }()

	// With an empty endpoint the global tracer is a noop, so use a valid
	// remote span context to verify the propagator is installed.
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{1},
		SpanID:     trace.SpanID{2},
		TraceFlags: trace.FlagsSampled,
	})
	ctx := trace.ContextWithSpanContext(context.Background(), sc)

	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	traceparent := carrier.Get("traceparent")
	require.NotEmpty(t, traceparent)
	assert.True(t, strings.HasPrefix(traceparent, "00-"))
	assert.Contains(t, traceparent, sc.TraceID().String())
	assert.Contains(t, traceparent, sc.SpanID().String())
}

func TestSetupUnreachableEndpointDoesNotBlock(t *testing.T) {
	start := time.Now()
	shutdown, err := Setup(context.Background(), Options{
		ServiceName: "svc",
		Endpoint:    "http://127.0.0.1:1",
	})
	require.NoError(t, err)
	require.NotNil(t, shutdown)
	assert.Less(t, time.Since(start), time.Second)

	if shutdown != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_ = shutdown(ctx)
	}
}

func TestSetupWithEndpointAndShutdown(t *testing.T) {
	shutdown, err := Setup(context.Background(), Options{
		ServiceName: "svc",
		Version:     "v1",
		Endpoint:    "http://127.0.0.1:1",
	})
	require.NoError(t, err)
	require.NotNil(t, shutdown)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_ = shutdown(ctx)
}
