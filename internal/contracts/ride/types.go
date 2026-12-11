package ride

import (
	"time"

	"ridematching/internal/geo"
)

// LatLng is re-exported from geo.
type LatLng = geo.LatLng

// Status mirrors rides.status.
type Status string

const (
	StatusRequested  Status = "REQUESTED"
	StatusMatching   Status = "MATCHING"
	StatusAssigned   Status = "ASSIGNED"
	StatusArrived    Status = "ARRIVED"
	StatusInProgress Status = "IN_PROGRESS"
	StatusCompleted  Status = "COMPLETED"
	StatusCancelled  Status = "CANCELLED" //nolint:misspell // contract literal
	StatusNoShow     Status = "NO_SHOW"
	StatusNoDriver   Status = "NO_DRIVER"
)

// Terminal reports whether s is a final ride status.
func (s Status) Terminal() bool {
	switch s {
	case StatusCompleted, StatusCancelled, StatusNoShow, StatusNoDriver:
		return true
	default:
		return false
	}
}

// Timing is built by the Ride API from its environment (OFFER_TIMEOUT_S and
// ARRIVAL_WAIT_S divided by TIME_WARP, C09).
type Timing struct {
	OfferTimeout time.Duration
	MaxRounds    int
	SearchRadiiM []float64
	ArrivalWait  time.Duration
	ArrivalTolM  float64
	RoundBackoff time.Duration
}

// RadiusForRound returns SearchRadiiM[min(round-1, len-1)] for round >= 1.
func (t Timing) RadiusForRound(round int) float64 {
	if len(t.SearchRadiiM) == 0 {
		return 0
	}
	if round < 1 {
		round = 1
	}
	idx := round - 1
	if idx >= len(t.SearchRadiiM) {
		idx = len(t.SearchRadiiM) - 1
	}
	return t.SearchRadiiM[idx]
}

// RideInput is the workflow input.
type RideInput struct {
	RideID      string
	PassengerID int
	Pickup      LatLng
	Dest        LatLng
	Timing      Timing
}

// Hold is the fencing-token holder returned by ReserveDriver.
type Hold struct {
	OfferID  string
	RideID   string
	DriverID int
	Fence    int64
	Round    int
	Seq      int
}

// RideState is the result of the "state" query (no Version, C06).
type RideState struct {
	Status       Status
	Sub          Sub
	Round        int
	CurrentOffer *Hold
	DriverID     int
	Mode         string
}

// Update inputs and results.
type AnswerOfferInput struct {
	OfferID  string
	DriverID int
	Accepted bool
}

type AnswerOfferResult struct{ Status string }

type ArrivedInput struct{ At LatLng }

type StartInput struct{}

type CompleteInput struct {
	At    LatLng
	DistM float64
	DurS  float64
}

type CompleteResult struct {
	Status    string
	FareCents int
}

type CancelInput struct{ Reason string }

type StatusResult struct{ Status string }

type SetModeInput struct{ Mode string }

type SetModeResult struct{ Mode string }

// Activity inputs and outputs.
type FindCandidatesInput struct {
	RideID  string
	Pickup  LatLng
	RadiusM float64
	Exclude []int
	Limit   int
}

type Candidate struct {
	DriverID  int
	DistanceM float64
}

type ReserveDriverInput struct {
	RideID    string
	DriverID  int
	Round     int
	Seq       int
	ExpiresAt time.Time
	DistanceM float64
}

type MarkArrivedInput struct {
	RideID string
	At     LatLng
}

type MarkStartedInput struct{ RideID string }

type ReleaseDriverInput struct {
	RideID string
	Hold   Hold
}

type CompleteRideInput struct {
	RideID string
	DistM  float64
	DurS   float64
}

type CompleteRideOutput struct{ FareCents int }

type ChargePaymentInput struct {
	RideID      string
	AmountCents int
}

type CancelRideInput struct {
	RideID   string
	Reason   string
	DriverID *int
}

type MarkNoShowInput struct {
	RideID   string
	DriverID int
}

type MarkNoDriverInput struct {
	RideID string
	Rounds int
}

// SetModeActInput is the input of the SetMode activity (C11).
type SetModeActInput struct {
	RideID string
	Mode   string
}
