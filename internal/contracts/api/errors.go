package api

// ErrorResponse is the body of every HTTP error: {"error","message"}.
type ErrorResponse struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

// Error codes of http-api.md.
const (
	ErrInvalidBody           = "invalid_body"
	ErrMissingIdempotencyKey = "missing_idempotency_key"
	ErrOutsideArea           = "outside_area"
	ErrNotFound              = "not_found"
	ErrNotYourOffer          = "not_your_offer"
	ErrOfferNotCurrent       = "offer_not_current"
	ErrOfferLost             = "offer_lost"
	ErrInvalidState          = "invalid_state"
	ErrTooFar                = "too_far"
	ErrNoPosition            = "no_position"
	ErrKafkaUnavailable      = "kafka_unavailable"
	ErrBatchTooLarge         = "batch_too_large"
	ErrBodyTooLarge          = "body_too_large"
	ErrUnauthorized          = "unauthorized"
	ErrForbidden             = "forbidden"
	ErrInvalidQuery          = "invalid_query"
	ErrDependencyUnavailable = "dependency_unavailable"
)

// IngestMaxBodyBytes is the 8 MiB request body limit (C18).
const IngestMaxBodyBytes = 8 << 20

// HeaderIdempotencyKey is required by POST /v1/rides.
const HeaderIdempotencyKey = "Idempotency-Key"
