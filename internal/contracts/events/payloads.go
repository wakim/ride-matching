package events

import "time"

// LatLng re-exported alias lives in envelope.go.

// RideCreated is the payload of a newly requested ride.
type RideCreated struct {
	PassengerID int    `json:"passenger_id"`
	Pickup      LatLng `json:"pickup"`
	Dest        LatLng `json:"dest"`
}

func (RideCreated) EventType() EventType { return TypeRideCreated }

// DriverOffered carries the offer made to a driver (C01, C02).
type DriverOffered struct {
	OfferID   string    `json:"offer_id"`
	DriverID  int       `json:"driver_id"`
	Seq       int       `json:"seq"`
	Round     int       `json:"round"`
	ExpiresAt time.Time `json:"expires_at"`
	DistanceM float64   `json:"distance_m"`
}

func (DriverOffered) EventType() EventType { return TypeDriverOffered }

// OfferExpired is emitted when an offer times out.
type OfferExpired struct {
	OfferID  string `json:"offer_id"`
	DriverID int    `json:"driver_id"`
}

func (OfferExpired) EventType() EventType { return TypeOfferExpired }

// OfferRejected is emitted when a driver refuses an offer.
type OfferRejected struct {
	OfferID  string `json:"offer_id"`
	DriverID int    `json:"driver_id"`
}

func (OfferRejected) EventType() EventType { return TypeOfferRejected }

// DriverAssigned follows an accepted offer.
type DriverAssigned struct {
	OfferID  string `json:"offer_id"`
	DriverID int    `json:"driver_id"`
	Pickup   LatLng `json:"pickup"`
	Dest     LatLng `json:"dest"`
}

func (DriverAssigned) EventType() EventType { return TypeDriverAssigned }

// DriverArrived is emitted when the driver reaches the pickup point.
type DriverArrived struct {
	DriverID int    `json:"driver_id"`
	At       LatLng `json:"at"`
}

func (DriverArrived) EventType() EventType { return TypeDriverArrived }

// TripStarted is emitted when the passenger boards.
type TripStarted struct {
	DriverID    int    `json:"driver_id"`
	PassengerID int    `json:"passenger_id"`
	Dest        LatLng `json:"dest"`
}

func (TripStarted) EventType() EventType { return TypeTripStarted }

// TripCompleted is emitted with the final distance, duration and fare.
type TripCompleted struct {
	DriverID  int     `json:"driver_id"`
	DistM     float64 `json:"dist_m"`
	DurS      float64 `json:"dur_s"`
	FareCents int     `json:"fare_cents"`
}

func (TripCompleted) EventType() EventType { return TypeTripCompleted }

// RideCancelled omits driver_id when there was no driver (C12).
type RideCancelled struct {
	DriverID *int   `json:"driver_id,omitempty"`
	Reason   string `json:"reason"`
}

func (RideCancelled) EventType() EventType { return TypeRideCancelled }

// RideModeChanged is emitted by the SetMode activity (C11).
type RideModeChanged struct {
	Mode string `json:"mode"`
}

func (RideModeChanged) EventType() EventType { return TypeRideModeChanged }

// PassengerNoShow ends a ride when the passenger does not board.
type PassengerNoShow struct {
	DriverID int `json:"driver_id"`
}

func (PassengerNoShow) EventType() EventType { return TypePassengerNoShow }

// NoDriverFound ends a ride after all matching rounds fail.
type NoDriverFound struct {
	Rounds int `json:"rounds"`
}

func (NoDriverFound) EventType() EventType { return TypeNoDriverFound }

// PaymentCaptured is emitted by the mock payment activity.
type PaymentCaptured struct {
	AmountCents int `json:"amount_cents"`
}

func (PaymentCaptured) EventType() EventType { return TypePaymentCaptured }
