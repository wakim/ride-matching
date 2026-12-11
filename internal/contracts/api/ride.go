package api

import (
	"encoding/json"
	"time"

	"ridematching/internal/geo"
)

// LatLng is re-exported from geo.
type LatLng = geo.LatLng

// Ride API request and response types.
type CreateRideRequest struct {
	PassengerID int    `json:"passenger_id"`
	Pickup      LatLng `json:"pickup"`
	Dest        LatLng `json:"dest"`
}

type CreateRideResponse struct {
	RideID string `json:"ride_id"`
}

// RideView is a ride as shown in the panel. dist_m, fare_cents and driver_id
// are omitted until they exist.
type RideView struct {
	ID          string    `json:"id"`
	PassengerID int       `json:"passenger_id"`
	Status      string    `json:"status"`
	Mode        string    `json:"mode"`
	DriverID    *int      `json:"driver_id,omitempty"`
	Pickup      LatLng    `json:"pickup"`
	Dest        LatLng    `json:"dest"`
	DistM       *float64  `json:"dist_m,omitempty"`
	FareCents   *int      `json:"fare_cents,omitempty"`
	Version     int       `json:"version"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// OfferView is a pending offer; ID is "<ride_id>:<seq>" (C01, C29).
type OfferView struct {
	ID        string    `json:"id"`
	RideID    string    `json:"ride_id"`
	DriverID  int       `json:"driver_id"`
	Seq       int       `json:"seq"`
	Round     int       `json:"round"`
	ExpiresAt time.Time `json:"expires_at"`
}

type DriverStatus struct {
	ID     int    `json:"id"`
	Status string `json:"status"`
}

// Snapshot is GET /v1/rides?status=active.
type Snapshot struct {
	AsOfMs  int64          `json:"as_of_ms"`
	Rides   []RideView     `json:"rides"`
	Offers  []OfferView    `json:"offers"`
	Drivers []DriverStatus `json:"drivers"`
}

// MarshalJSON guarantees that empty collections are [] rather than null.
func (s Snapshot) MarshalJSON() ([]byte, error) {
	type alias Snapshot
	if s.Rides == nil {
		s.Rides = []RideView{}
	}
	if s.Offers == nil {
		s.Offers = []OfferView{}
	}
	if s.Drivers == nil {
		s.Drivers = []DriverStatus{}
	}
	return json.Marshal(alias(s))
}

type AcceptOfferResponse struct {
	Status string `json:"status"`
	RideID string `json:"ride_id"`
}

type StatusResponse struct {
	Status string `json:"status"`
}

type CompleteResponse struct {
	Status    string `json:"status"`
	FareCents int    `json:"fare_cents"`
}

type CancelRequest struct {
	Reason string `json:"reason"`
}

type ModeRequest struct {
	Mode string `json:"mode"`
}

const (
	ModeAuto   = "auto"
	ModeManual = "manual"
)

// Dev token endpoints.
type DevTokenRequest struct {
	Role string `json:"role"`
	ID   int    `json:"id"`
}

type DevTokenResponse struct {
	Token string `json:"token"`
}
