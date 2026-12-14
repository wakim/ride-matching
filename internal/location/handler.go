// Package location implements the Location Processor: it consumes the
// locations topic and maintains the GEO indexes and last_seen in Valkey.
package location

import (
	"context"
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/valkey-io/valkey-go"

	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/config"
	"ridematching/internal/platform/httpx"
)

// TripItem is one driver position with a ride_id plus the trace context
// extracted from its Kafka record, so trip spans continue the ingest trace.
type TripItem struct {
	Location events.LocationItem
	TraceCtx context.Context
}

// TripHandler receives the items with ride_id from ONE partition, in offset
// order. It is called at most once per partition per batch, after the GEO for
// that batch has been written. Implementations must be safe for concurrent
// calls (different partitions are processed in parallel).
//
// Returning an error means a transient infrastructure failure: the Processor
// does NOT commit, waits retryBackoff and reprocesses the entire partition
// batch (GEO + TripHandler). Problems with a single item (nonexistent trip,
// Update refused, ...) must be handled inside the handler and must NOT turn
// into an error.
type TripHandler interface {
	HandleTrip(ctx context.Context, partition int32, items []TripItem) error
}

// NoopTripHandler is the default TripHandler until B03 wires the trip logic.
type NoopTripHandler struct{}

// HandleTrip does nothing.
func (NoopTripHandler) HandleTrip(context.Context, int32, []TripItem) error { return nil }

// TripDeps gathers what a TripHandler may need, assembled by main before the
// marked line. B03's handler creates Postgres/Temporal from these.
type TripDeps struct {
	Common     config.Common
	Valkey     valkey.Client
	Admin      *httpx.Admin
	Registerer prometheus.Registerer
	Log        *slog.Logger
}

// NewNoopTripHandler returns the no-op TripHandler used until B03 lands.
func NewNoopTripHandler(TripDeps) (TripHandler, error) { return NoopTripHandler{}, nil }
