package temporalx

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"
	"go.temporal.io/sdk/client"
	otelmetricshandler "go.temporal.io/sdk/contrib/opentelemetry"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/log"

	"ridematching/internal/platform/config"
)

const dialBackoff = 500 * time.Millisecond

// Dial connects to Temporal, retrying until ctx expires because Temporal may
// start after the service that uses it.
func Dial(ctx context.Context, cfg config.Common, logger *slog.Logger) (client.Client, error) {
	tracing, err := otelmetricshandler.NewTracingInterceptor(otelmetricshandler.TracerOptions{
		TextMapPropagator: otel.GetTextMapPropagator(),
	})
	if err != nil {
		return nil, fmt.Errorf("temporalx: tracing interceptor: %w", err)
	}

	opts := client.Options{
		HostPort:  cfg.TemporalAddr,
		Namespace: cfg.TemporalNamespace,
		Logger:    log.NewStructuredLogger(logger),
		MetricsHandler: otelmetricshandler.NewMetricsHandler(otelmetricshandler.MetricsHandlerOptions{
			Meter: otel.GetMeterProvider().Meter("ridematching/internal/platform/temporalx"),
		}),
		Interceptors: []interceptor.ClientInterceptor{tracing},
	}

	for {
		c, err := client.DialContext(ctx, opts)
		if err == nil {
			return c, nil
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("temporalx: dial: %w", err)
		}
		logger.Debug("temporalx: waiting for temporal", "error", err.Error())
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("temporalx: dial: %w", ctx.Err())
		case <-time.After(dialBackoff):
		}
	}
}

// Ping checks Temporal's gRPC health endpoint.
func Ping(ctx context.Context, c client.Client) error {
	if _, err := c.CheckHealth(ctx, &client.CheckHealthRequest{}); err != nil {
		return fmt.Errorf("temporalx: health check: %w", err)
	}
	return nil
}
