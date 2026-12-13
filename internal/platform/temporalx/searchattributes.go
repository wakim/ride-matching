package temporalx

import "go.temporal.io/sdk/temporal"

// Search attribute names registered per namespace by the Helm hook Job in
// deploy/infra/temporal/search-attributes (docs/contracts/temporal.md).
const (
	SearchAttributeRideStatus  = "RideStatus"
	SearchAttributePassengerID = "PassengerID"
	SearchAttributeDriverID    = "DriverID"
	SearchAttributeRideID      = "RideID"
)

// Typed keys for workflow.UpsertTypedSearchAttributes. The four attributes are
// Keyword fields, so numeric ids are written as decimal strings.
var (
	RideStatusKey  = temporal.NewSearchAttributeKeyKeyword(SearchAttributeRideStatus)
	PassengerIDKey = temporal.NewSearchAttributeKeyKeyword(SearchAttributePassengerID)
	DriverIDKey    = temporal.NewSearchAttributeKeyKeyword(SearchAttributeDriverID)
	RideIDKey      = temporal.NewSearchAttributeKeyKeyword(SearchAttributeRideID)
)
