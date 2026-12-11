package events

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"ridematching/internal/geo"
)

// EventType is one of the 13 types of docs/contracts/events.md.
type EventType string

const (
	TypeRideCreated     EventType = "RideCreated"
	TypeDriverOffered   EventType = "DriverOffered"
	TypeOfferExpired    EventType = "OfferExpired"
	TypeOfferRejected   EventType = "OfferRejected"
	TypeDriverAssigned  EventType = "DriverAssigned"
	TypeDriverArrived   EventType = "DriverArrived"
	TypeTripStarted     EventType = "TripStarted"
	TypeTripCompleted   EventType = "TripCompleted"
	TypeRideCancelled   EventType = "RideCancelled"
	TypeRideModeChanged EventType = "RideModeChanged"
	TypePassengerNoShow EventType = "PassengerNoShow"
	TypeNoDriverFound   EventType = "NoDriverFound"
	TypePaymentCaptured EventType = "PaymentCaptured"
)

// AllTypes lists the event types in the order of events.md.
var AllTypes = []EventType{
	TypeRideCreated,
	TypeDriverOffered,
	TypeOfferExpired,
	TypeOfferRejected,
	TypeDriverAssigned,
	TypeDriverArrived,
	TypeTripStarted,
	TypeTripCompleted,
	TypeRideCancelled,
	TypeRideModeChanged,
	TypePassengerNoShow,
	TypeNoDriverFound,
	TypePaymentCaptured,
}

// Envelope is the payload published to ride-events. OccurredAt comes from
// outbox.created_at and is serialized in UTC, RFC 3339 with milliseconds.
type Envelope struct {
	EventID    string          `json:"event_id"`
	Type       EventType       `json:"type"`
	RideID     string          `json:"ride_id"`
	Version    int             `json:"version"`
	OccurredAt time.Time       `json:"occurred_at"`
	Payload    json.RawMessage `json:"payload"`
}

// LatLng is re-exported so that users of events do not import geo directly.
type LatLng = geo.LatLng

// Payload is implemented by all concrete event payloads.
type Payload interface{ EventType() EventType }

// NewEnvelope serializes p and builds an envelope. OccurredAt is normalized
// to UTC truncated to milliseconds.
func NewEnvelope(eventID, rideID string, version int, occurredAt time.Time, p Payload) (Envelope, error) {
	if p == nil {
		return Envelope{}, fmt.Errorf("events: nil payload")
	}
	body, err := json.Marshal(p)
	if err != nil {
		return Envelope{}, fmt.Errorf("events: marshal payload: %w", err)
	}
	return Envelope{
		EventID:    eventID,
		Type:       p.EventType(),
		RideID:     rideID,
		Version:    version,
		OccurredAt: occurredAt.UTC().Truncate(time.Millisecond),
		Payload:    body,
	}, nil
}

func newPayload(t EventType) (Payload, bool) {
	switch t {
	case TypeRideCreated:
		return &RideCreated{}, true
	case TypeDriverOffered:
		return &DriverOffered{}, true
	case TypeOfferExpired:
		return &OfferExpired{}, true
	case TypeOfferRejected:
		return &OfferRejected{}, true
	case TypeDriverAssigned:
		return &DriverAssigned{}, true
	case TypeDriverArrived:
		return &DriverArrived{}, true
	case TypeTripStarted:
		return &TripStarted{}, true
	case TypeTripCompleted:
		return &TripCompleted{}, true
	case TypeRideCancelled:
		return &RideCancelled{}, true
	case TypeRideModeChanged:
		return &RideModeChanged{}, true
	case TypePassengerNoShow:
		return &PassengerNoShow{}, true
	case TypeNoDriverFound:
		return &NoDriverFound{}, true
	case TypePaymentCaptured:
		return &PaymentCaptured{}, true
	default:
		return nil, false
	}
}

// DecodePayload returns a pointer to the concrete payload named by env.Type.
func DecodePayload(env Envelope) (Payload, error) {
	p, ok := newPayload(env.Type)
	if !ok {
		return nil, fmt.Errorf("events: unknown event type %q", env.Type)
	}
	if err := json.Unmarshal(env.Payload, p); err != nil {
		return nil, fmt.Errorf("events: decode %s payload: %w", env.Type, err)
	}
	return p, nil
}

// Decode is a typed shortcut: var p DriverOffered; err := Decode(env, &p).
func Decode[T Payload](env Envelope, dst *T) error {
	var probe T
	if probe.EventType() != env.Type {
		return fmt.Errorf("events: expected %s, got %s", probe.EventType(), env.Type)
	}
	p, err := DecodePayload(env)
	if err != nil {
		return err
	}
	concrete, ok := any(p).(*T)
	if !ok {
		return fmt.Errorf("events: payload %s is not %T", env.Type, *dst)
	}
	*dst = *concrete
	return nil
}

// OfferID builds "<ride_id>:<seq>", with seq sequential per ride (C01).
func OfferID(rideID string, seq int) string { return fmt.Sprintf("%s:%d", rideID, seq) }

// ParseOfferID splits an offer id and rejects an invalid format or seq <= 0.
func ParseOfferID(s string) (rideID string, seq int, err error) {
	idx := strings.LastIndexByte(s, ':')
	if idx <= 0 || idx == len(s)-1 {
		return "", 0, fmt.Errorf("events: invalid offer_id %q", s)
	}
	seq, err = strconv.Atoi(s[idx+1:])
	if err != nil || seq <= 0 {
		return "", 0, fmt.Errorf("events: invalid offer_id %q", s)
	}
	rideID = s[:idx]
	if strings.Contains(rideID, ":") {
		return "", 0, fmt.Errorf("events: invalid offer_id %q", s)
	}
	return rideID, seq, nil
}
