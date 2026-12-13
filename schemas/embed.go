// Package schemas embeds the JSON Schemas of the domain topic values.
//
// They mirror docs/contracts/events.md field by field: change both together.
// The subjects are "<topic>-value" (docs/contracts/kafka.md).
package schemas

import _ "embed"

// LocationsValue is the schema of the locations topic value (LocationItem).
//
//go:embed locations-value.json
var LocationsValue []byte

// RideEventsValue is the schema of the ride-events topic value (Envelope).
//
//go:embed ride-events-value.json
var RideEventsValue []byte
