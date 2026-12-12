package ingest

import (
	"context"

	"github.com/twmb/franz-go/pkg/kgo"

	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/kafkax"
)

// toRecord builds the locations record of a validated item: key entity_id,
// canonical JSON value and traceparent header from the request context
// (kafka.md).
func toRecord(ctx context.Context, it events.LocationItem) (*kgo.Record, error) {
	return kafkax.LocationRecord(ctx, it)
}
