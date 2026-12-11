package events

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"ridematching/internal/geo"
)

// EntityKind is the prefix of an entity_id.
type EntityKind string

const (
	KindDriver    EntityKind = "driver"
	KindPassenger EntityKind = "passenger"
)

// Phase is the ride phase reported in a driver (or passenger) position.
type Phase string

const (
	PhasePickup Phase = "pickup"
	PhaseTrip   Phase = "trip"
)

// LocationItem is one record of the locations topic (events.md). ride_id and
// phase are optional and are omitted when absent (C12).
type LocationItem struct {
	EntityID string     `json:"entity_id"`
	Kind     EntityKind `json:"kind"`
	Seq      int64      `json:"seq"`
	Lat      float64    `json:"lat"`
	Lng      float64    `json:"lng"`
	SpeedKmh float64    `json:"speed_kmh"`
	Heading  float64    `json:"heading"`
	SimTsMs  int64      `json:"sim_ts_ms"`
	SentAtMs int64      `json:"sent_at_ms"`
	RideID   string     `json:"ride_id,omitempty"`
	Phase    Phase      `json:"phase,omitempty"`
}

// EntityID builds "driver:42" / "passenger:7".
func EntityID(kind EntityKind, id int) string { return fmt.Sprintf("%s:%d", kind, id) }

// ParseEntityID splits "driver:42" into its kind and positive id.
func ParseEntityID(s string) (EntityKind, int, error) {
	idx := strings.IndexByte(s, ':')
	if idx <= 0 || idx == len(s)-1 {
		return "", 0, fmt.Errorf("events: invalid entity_id %q", s)
	}
	prefix, num := s[:idx], s[idx+1:]
	if strings.Contains(num, ":") {
		return "", 0, fmt.Errorf("events: invalid entity_id %q", s)
	}
	id, err := strconv.Atoi(num)
	if err != nil || id <= 0 {
		return "", 0, fmt.Errorf("events: invalid entity_id %q", s)
	}
	kind := EntityKind(prefix)
	if kind != KindDriver && kind != KindPassenger {
		return "", 0, fmt.Errorf("events: invalid entity_id %q", s)
	}
	return kind, id, nil
}

// Ingest per-item rejection codes (events.md, C18). This list is closed.
const (
	RejectInvalidEntityID    = "invalid_entity_id"
	RejectKindMismatch       = "kind_mismatch"
	RejectOutsideArea        = "outside_area"
	RejectInvalidSeq         = "invalid_seq"
	RejectInvalidSpeed       = "invalid_speed"
	RejectInvalidHeading     = "invalid_heading"
	RejectInvalidPhase       = "invalid_phase"
	RejectRideIDWithoutPhase = "ride_id_without_phase"
)

// ValidationError carries the rejection code of an invalid LocationItem.
type ValidationError struct{ Reason string }

// Error returns the reason, which is the code expected by Ingest clients.
func (e ValidationError) Error() string { return e.Reason }

func invalid(reason string) error { return ValidationError{Reason: reason} }

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// Validate applies the rules of events.md in this order: entity_id, kind, seq,
// lat/lng, speed, heading, phase/ride_id. sim_ts_ms and sent_at_ms are not
// validated because the contract defines no rejection code for them.
func (it LocationItem) Validate() error {
	kind, _, err := ParseEntityID(it.EntityID)
	if err != nil {
		return invalid(RejectInvalidEntityID)
	}
	if kind != it.Kind {
		return invalid(RejectKindMismatch)
	}
	if it.Seq <= 0 {
		return invalid(RejectInvalidSeq)
	}
	if !finite(it.Lat) || !finite(it.Lng) || !geo.InBBox(geo.LatLng{Lat: it.Lat, Lng: it.Lng}, geo.RioBBox) {
		return invalid(RejectOutsideArea)
	}
	if !finite(it.SpeedKmh) || it.SpeedKmh < 0 {
		return invalid(RejectInvalidSpeed)
	}
	if !finite(it.Heading) || it.Heading < 0 || it.Heading > 360 {
		return invalid(RejectInvalidHeading)
	}
	switch it.Phase {
	case "":
		if it.RideID != "" {
			return invalid(RejectRideIDWithoutPhase)
		}
	case PhasePickup, PhaseTrip:
		if it.RideID == "" {
			return invalid(RejectInvalidPhase)
		}
	default:
		return invalid(RejectInvalidPhase)
	}
	return nil
}
