package ride

import (
	"strconv"
	"time"
)

// Temporal identification (temporal.md).
const (
	Namespace        = "default"
	TaskQueue        = "ride"
	WorkflowType     = "RideWorkflow"
	WorkflowIDPrefix = "ride-"
	QueryState       = "state"

	UpdateAnswerOffer = "answer-offer"
	UpdateArrived     = "arrived"
	UpdateStart       = "start"
	UpdateComplete    = "complete"
	UpdateCancel      = "cancel"
	UpdateSetMode     = "set-mode"

	// Validator rejection codes: err.Error() must be exactly equal to these.
	RejectOfferNotCurrent = "offer_not_current"
	RejectInvalidState    = "invalid_state"
	RejectTooFar          = "too_far"

	ArrivalTolM = 100.0
)

// WorkflowID is "ride-" + rideID (REJECT_DUPLICATE on the caller side).
func WorkflowID(rideID string) string { return WorkflowIDPrefix + rideID }

func UpdateIDArrived(rideID string) string  { return rideID + ":arrived" }
func UpdateIDStart(rideID string) string    { return rideID + ":start" }
func UpdateIDComplete(rideID string) string { return rideID + ":complete" }
func UpdateIDCancel(rideID string) string   { return rideID + ":cancel" }

// UpdateIDSetMode uses a caller counter because the mode can change repeatedly.
func UpdateIDSetMode(rideID string, n int) string { return rideID + ":mode:" + strconv.Itoa(n) }

// Activity names registered in the worker.
const (
	ActCreateRide     = "CreateRide"
	ActFindCandidates = "FindCandidates"
	ActReserveDriver  = "ReserveDriver"
	ActExpireOffer    = "ExpireOffer"
	ActRejectOffer    = "RejectOffer"
	ActConfirmRide    = "ConfirmRide"
	ActMarkArrived    = "MarkArrived"
	ActMarkStarted    = "MarkStarted"
	ActReleaseDriver  = "ReleaseDriver"
	ActCompleteRide   = "CompleteRide"
	ActChargePayment  = "ChargePayment"
	ActCancelRide     = "CancelRide"
	ActMarkNoShow     = "MarkNoShow"
	ActMarkNoDriver   = "MarkNoDriver"
	ActSetMode        = "SetMode"
)

// Activity option defaults and limits.
const (
	ActStartToClose        = 5 * time.Second
	ActScheduleToClose     = 20 * time.Second
	ActRetryInitial        = 200 * time.Millisecond
	ActRetryBackoff        = 2.0
	ActRetryMaxAttempts    = 5
	ChargeScheduleToClose  = 10 * time.Minute
	ReserveStartToClose    = 60 * time.Second
	ReserveScheduleToClose = 90 * time.Second
	CandidateLimit         = 10
	GeoSearchCount         = 50
)

// RoundBackoffBase is divided by TIME_WARP in Timing (C09).
const RoundBackoffBase = 3 * time.Second

// Substates of REQUESTED/MATCHING (C03).
type Sub string

const (
	SubNone       Sub = ""
	SubSearching  Sub = "SEARCHING"
	SubOffering   Sub = "OFFERING"
	SubConfirming Sub = "CONFIRMING"
	SubExpiring   Sub = "EXPIRING"
)

// answer-offer results (C04).
const (
	ResultAssigned = "ASSIGNED"
	ResultRejected = "REJECTED"
	ResultLost     = "LOST"
)
