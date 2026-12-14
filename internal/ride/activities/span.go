package activities

import (
	"context"

	"go.opentelemetry.io/otel/attribute"

	"ridematching/internal/contracts/ride"
	"ridematching/internal/platform/otelx"
)

// spanAttrs adds the activity and ride identifiers to the active activity
// span.
func spanAttrs(ctx context.Context, activity, rideID string, extra ...attribute.KeyValue) {
	attrs := []attribute.KeyValue{attribute.String("activity", activity)}
	if rideID != "" {
		attrs = append(attrs,
			attribute.String("ride_id", rideID),
			attribute.String("workflow_id", ride.WorkflowID(rideID)),
		)
	}
	attrs = append(attrs, extra...)
	otelx.SetAttributes(ctx, attrs...)
}

// spanDriver adds driver_id only when the driver is known and positive.
func spanDriver(ctx context.Context, driverID int) {
	if driverID > 0 {
		otelx.SetAttributes(ctx, attribute.Int("driver_id", driverID))
	}
}
