---
id: F02
title: Contract types, infrastructure clients, geo, outbox, devauth
track: foundation
status: review
assignee: F02-worker
depends_on: [F01]
contracts: [events.md, http-api.md, temporal.md, kafka.md, valkey.md, database.md, config.md]
---

## Context

After F01 the repository compiles, but each service would still have to redefine payloads, Update names, Valkey keys, and infrastructure clients. This task turns `docs/contracts/` into **shared Go code** so that tasks B01–B12 can run in parallel without diverging. Everything here is library code: no binaries.

Read beforehand, in full: all files in `docs/contracts/`, `docs/conventions.md`, and the code in `internal/platform/{config,logx,otelx,httpx}` (F01).

## Objective

Packages `internal/contracts/{events,api,ride}`, `internal/geo`, and `internal/platform/{kafkax,valkeyx,pgx,temporalx,outbox,devauth}` implemented, documented, and tested, with names **identical** to those in the contracts.

## Scope

**In scope**

- Go types for all payloads, requests/responses, workflow inputs/outputs, Updates, and activities, with JSON tags.
- Name constants (topics, headers, groups, Valkey keys, Updates, activities, error codes).
- `LocationItem` validation.
- Kafka, Valkey (with embedded Lua scripts), Postgres, and Temporal clients/helpers.
- Everything added to the contracts in round 2 (`docs/contracts/CHANGES.md` C01–C26): `RideModeChanged` event, offer `seq`, `DistanceM` in `ReserveDriver`, Update `set-mode`, error `ErrInvalidState`, `outbox.traceparent`, `removed` in `positions`, key `debug:pause_until_ms`.
- Outbox helper, dev JWT, pure geographic functions.
- Unit tests (and integration tests with build tag `integration` for `valkeyx`, `pgx`, `outbox`, `kafkax`).

**Out of scope**

- Business logic (workflow, activities, processor, etc.).
- `apply_trip_position.lua` (B03). Here only the mechanism that loads it automatically when the file exists.
- SQL migrations (I03). The `outbox` integration tests create only the table they need.

## Files

You may create/change:

- `internal/contracts/**` (`events/`, `api/`, `ride/`)
- `internal/platform/kafkax/**`
- `internal/platform/valkeyx/**` (includes `scripts/release_lock.lua`)
- `internal/platform/pgx/**`
- `internal/platform/temporalx/**`
- `internal/platform/outbox/**`
- `internal/platform/devauth/**`
- `internal/geo/**`
- `go.mod`, `go.sum` (additions)

## Specification

### Dependency graph between packages (no cycles)

```
geo            ← (nothing from the project)
contracts/events ← geo
contracts/api    ← events, geo
contracts/ride   ← geo   (+ go.temporal.io/sdk/temporal for errors)
platform/kafkax  ← events
platform/valkeyx ← (nothing from the project)
platform/pgx     ← (nothing from the project)
platform/outbox  ← events, platform/pgx (only jackc/pgx types)
platform/temporalx ← platform/config
platform/devauth ← (nothing from the project)
```

`LatLng` is defined **once** in `internal/geo` and re-exported by alias (`type LatLng = geo.LatLng`) in `events`, `api`, and `ride`.

### 1. `internal/geo`

```go
package geo

const EarthRadiusM = 6371000.0

type LatLng struct {
    Lat float64 `json:"lat"`
    Lng float64 `json:"lng"`
}

type BBox struct{ MinLng, MinLat, MaxLng, MaxLat float64 }

var RioBBox = BBox{MinLng: -43.80, MinLat: -23.08, MaxLng: -43.09, MaxLat: -22.74}
var MapCenter = LatLng{Lat: -22.9068, Lng: -43.1729}
const MapZoom = 12

type Hotspot struct {
    Name   string
    Center LatLng
    Weight int
}
var Hotspots = []Hotspot{
    {"Centro", LatLng{-22.9035, -43.1780}, 5},
    {"Copacabana", LatLng{-22.9711, -43.1822}, 4},
    {"Barra", LatLng{-23.0004, -43.3659}, 3},
    {"Galeão", LatLng{-22.8100, -43.2506}, 2},
    {"Maracanã", LatLng{-22.9122, -43.2302}, 2},
}
const HotspotSpreadM = 1500.0

func Haversine(a, b LatLng) float64          // meters; formula with atan2 (same as the Lua one in valkey.md)
func Bearing(a, b LatLng) float64            // degrees [0,360), 0 = north, clockwise
func Lerp(a, b LatLng, t float64) LatLng     // linear interpolation in lat/lng, t clamped to [0,1]
func InBBox(p LatLng, b BBox) bool           // inclusive edges
func (b BBox) Contains(p LatLng) bool        // = InBBox
func Offset(p LatLng, distM, bearingDeg float64) LatLng // destination at distM on the given bearing (useful for the simulator)
func WithinRadius(p, center LatLng, radiusM float64) bool // Haversine <= radiusM (geofence)
```

Haversine exactly like the Lua (so B03 tests can compare):

```go
dLat := rad(b.Lat-a.Lat); dLng := rad(b.Lng-a.Lng)
h := sin(dLat/2)^2 + cos(rad(a.Lat))*cos(rad(b.Lat))*sin(dLng/2)^2
return EarthRadiusM * 2 * math.Atan2(math.Sqrt(h), math.Sqrt(1-h))
```

### 2. `internal/contracts/events`

#### Kafka names (`kafka.go`)

```go
const (
    TopicLocations     = "locations"
    TopicRideEvents    = "ride-events"
    TopicRideEventsDLQ = "ride-events.dlq"

    PartitionsLocations  = 12
    PartitionsRideEvents = 12

    HeaderEventID     = "event_id"
    HeaderType        = "type"
    HeaderTraceparent = "traceparent"
    HeaderError       = "error"   // DLQ

    GroupProcessor = "processor"
)
func GatewayGroup(podName string) string // "gateway-" + podName
```

#### `LocationItem` (`location.go`)

```go
type EntityKind string
const (
    KindDriver    EntityKind = "driver"
    KindPassenger EntityKind = "passenger"
)
type Phase string
const (
    PhasePickup Phase = "pickup"
    PhaseTrip   Phase = "trip"
)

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

func EntityID(kind EntityKind, id int) string            // "driver:42"
func ParseEntityID(s string) (EntityKind, int, error)    // error if prefix/number invalid or id <= 0

// Ingest rejection codes ("reason" field; closed list in events.md, CHANGES.md C18).
const (
    RejectInvalidEntityID    = "invalid_entity_id"     // invalid prefix/number or id <= 0
    RejectKindMismatch       = "kind_mismatch"         // kind different from the entity_id prefix
    RejectOutsideArea        = "outside_area"          // outside geo.RioBBox (also NaN/Inf)
    RejectInvalidSeq         = "invalid_seq"           // seq <= 0
    RejectInvalidSpeed       = "invalid_speed"         // speed_kmh < 0, NaN or Inf
    RejectInvalidHeading     = "invalid_heading"       // outside [0,360], NaN or Inf
    RejectInvalidPhase       = "invalid_phase"         // non-empty phase and different from pickup/trip, or phase without ride_id
    RejectRideIDWithoutPhase = "ride_id_without_phase" // ride_id present without phase
)

// ValidationError carries the code; Error() returns the code.
type ValidationError struct{ Reason string }

// Validate applies the rules from events.md. Order: entity_id, kind, seq,
// lat/lng (geo.RioBBox), speed, heading, phase/ride_id.
func (it LocationItem) Validate() error
```

The codes are exactly those from `events.md` (C18); do not invent others. The contract does not define a code for `sim_ts_ms`/`sent_at_ms`, so `Validate` does not check them.

#### `Envelope` and payloads (`envelope.go`, `payloads.go`)

```go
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
    TypeRideModeChanged EventType = "RideModeChanged" // C11
    TypePassengerNoShow EventType = "PassengerNoShow"
    TypeNoDriverFound   EventType = "NoDriverFound"
    TypePaymentCaptured EventType = "PaymentCaptured"
)
var AllTypes = []EventType{ /* the 13 above, in this order (as in events.md) */ }

type Envelope struct {
    EventID    string          `json:"event_id"`
    Type       EventType       `json:"type"`
    RideID     string          `json:"ride_id"`
    Version    int             `json:"version"`
    OccurredAt time.Time       `json:"occurred_at"`   // = outbox.created_at (C13); serialize in UTC, RFC 3339 with ms
    Payload    json.RawMessage `json:"payload"`
}

type LatLng = geo.LatLng

type RideCreated     struct { PassengerID int `json:"passenger_id"`; Pickup LatLng `json:"pickup"`; Dest LatLng `json:"dest"` }
type DriverOffered   struct { OfferID string `json:"offer_id"`; DriverID int `json:"driver_id"`; Seq int `json:"seq"`; Round int `json:"round"`; ExpiresAt time.Time `json:"expires_at"`; DistanceM float64 `json:"distance_m"` }
type OfferExpired    struct { OfferID string `json:"offer_id"`; DriverID int `json:"driver_id"` }
type OfferRejected   struct { OfferID string `json:"offer_id"`; DriverID int `json:"driver_id"` }
type DriverAssigned  struct { OfferID string `json:"offer_id"`; DriverID int `json:"driver_id"`; Pickup LatLng `json:"pickup"`; Dest LatLng `json:"dest"` }
type DriverArrived   struct { DriverID int `json:"driver_id"`; At LatLng `json:"at"` }
type TripStarted     struct { DriverID int `json:"driver_id"`; PassengerID int `json:"passenger_id"`; Dest LatLng `json:"dest"` }
type TripCompleted   struct { DriverID int `json:"driver_id"`; DistM float64 `json:"dist_m"`; DurS float64 `json:"dur_s"`; FareCents int `json:"fare_cents"` }
type RideCancelled   struct { DriverID *int `json:"driver_id,omitempty"`; Reason string `json:"reason"` } // omitted when there was no driver (C12)
type RideModeChanged struct { Mode string `json:"mode"` } // "auto" | "manual" (C11)
type PassengerNoShow struct { DriverID int `json:"driver_id"` }
type NoDriverFound   struct { Rounds int `json:"rounds"` }
type PaymentCaptured struct { AmountCents int `json:"amount_cents"` }

// Payload is implemented by all the structs above.
type Payload interface{ EventType() EventType }

// NewEnvelope serializes the payload; Type comes from p.EventType(); OccurredAt in UTC truncated to ms.
func NewEnvelope(eventID, rideID string, version int, occurredAt time.Time, p Payload) (Envelope, error)
// DecodePayload returns the concrete struct (pointer) according to env.Type; unknown type = error.
func DecodePayload(env Envelope) (Payload, error)
// Decode is a generic shortcut: var p DriverOffered; err := events.Decode(env, &p) (checks the type).
func Decode[T Payload](env Envelope, dst *T) error
func OfferID(rideID string, seq int) string              // "<ride_id>:<seq>", seq sequential per ride (C01)
func ParseOfferID(s string) (rideID string, seq int, err error) // error if seq <= 0 or invalid format
```

Optional-field serialization: optional fields are **omitted** when absent (`omitempty`), never `null` (`events.md`, C12). Applies to `ride_id`/`phase` of `LocationItem` and `driver_id` of `RideCancelled`.

### 3. `internal/contracts/api`

```go
type LatLng = geo.LatLng

// Errors (http-api.md): body {"error","message"}
type ErrorResponse struct { Error string `json:"error"`; Message string `json:"message"` }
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
    ErrBatchTooLarge         = "batch_too_large"        // 413, above INGEST_MAX_BATCH (C18)
    ErrBodyTooLarge          = "body_too_large"         // 413, body above 8 MiB (C18)
    ErrUnauthorized          = "unauthorized"           // 401 without token or invalid token (C19)
    ErrForbidden             = "forbidden"              // 403 wrong role (C19)
    ErrInvalidQuery          = "invalid_query"          // 400 (C19)
    ErrDependencyUnavailable = "dependency_unavailable" // 503 Temporal, Postgres or Valkey down (C19)
)
const IngestMaxBodyBytes = 8 << 20 // 8 MiB
const HeaderIdempotencyKey = "Idempotency-Key"

// Ride API
type CreateRideRequest  struct { PassengerID int `json:"passenger_id"`; Pickup LatLng `json:"pickup"`; Dest LatLng `json:"dest"` }
type CreateRideResponse struct { RideID string `json:"ride_id"` }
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
type OfferView      struct { ID string `json:"id"`; RideID string `json:"ride_id"`; DriverID int `json:"driver_id"`; Round int `json:"round"`; ExpiresAt time.Time `json:"expires_at"` } // ID = "<ride_id>:<seq>"
type DriverStatus   struct { ID int `json:"id"`; Status string `json:"status"` }
type Snapshot       struct { AsOfMs int64 `json:"as_of_ms"`; Rides []RideView `json:"rides"`; Offers []OfferView `json:"offers"`; Drivers []DriverStatus `json:"drivers"` }
type AcceptOfferResponse struct { Status string `json:"status"`; RideID string `json:"ride_id"` }
type StatusResponse      struct { Status string `json:"status"` }
type CompleteResponse    struct { Status string `json:"status"`; FareCents int `json:"fare_cents"` }
type CancelRequest       struct { Reason string `json:"reason"` }
type ModeRequest         struct { Mode string `json:"mode"` }
const ( ModeAuto = "auto"; ModeManual = "manual" )
type DevTokenRequest  struct { Role string `json:"role"`; ID int `json:"id"` }
type DevTokenResponse struct { Token string `json:"token"` }

// Ingest
type LocationBatch         struct { Items []events.LocationItem `json:"items"` }
type ItemRejection         struct { Index int `json:"index"`; Reason string `json:"reason"` }
type LocationBatchResponse struct { Accepted int `json:"accepted"`; Rejected []ItemRejection `json:"rejected"` } // [] and not null

// Gateway (WebSocket), discriminator field "t"
const ( MsgViewport = "viewport"; MsgPing = "ping"; MsgHello = "hello"; MsgPositions = "positions"; MsgRideEvent = "ride_event"; MsgPong = "pong" )
type ClientMessage struct { T string `json:"t"`; BBox *[4]float64 `json:"bbox,omitempty"` } // [minLng,minLat,maxLng,maxLat]
type HelloMessage     struct { T string `json:"t"`; Pod string `json:"pod"`; ServerTimeMs int64 `json:"server_time_ms"` }
type PositionItem     struct { ID string `json:"id"`; Lat float64 `json:"lat"`; Lng float64 `json:"lng"`; Heading float64 `json:"heading"`; SpeedKmh float64 `json:"speed_kmh"`; RideID string `json:"ride_id,omitempty"`; Phase string `json:"phase,omitempty"` }
type PositionsMessage struct { T string `json:"t"`; TsMs int64 `json:"ts_ms"`; Items []PositionItem `json:"items"`; Removed []string `json:"removed"`; Full bool `json:"full"` } // ID and Removed = full entity_id (C21); empty Items/Removed = []
type RideEventMessage struct { T string `json:"t"`; Event events.Envelope `json:"event"` }
type PongMessage      struct { T string `json:"t"` }

// Simulator
type SimConfig struct {
    Paused bool `json:"paused"`; SpeedKmh float64 `json:"speed_kmh"`; SpeedMode string `json:"speed_mode"`
    SpeedJitter float64 `json:"speed_jitter"`; Stops bool `json:"stops"`; GPSNoiseM float64 `json:"gps_noise_m"`
    ActiveDrivers int `json:"active_drivers"`; ActivePassengers int `json:"active_passengers"`
}
// SimConfigPatch: partial PUT (merge). Pointer fields; nil = do not change.
type SimConfigPatch struct { Paused *bool `json:"paused,omitempty"`; /* ... same set, all pointers */ }
func (c SimConfig) Apply(p SimConfigPatch) SimConfig
func DefaultSimConfig() SimConfig // {false, 40, "fixed", 0.15, false, 4, 500, 200}
type SimStats struct { Pod string `json:"pod"`; Drivers int `json:"drivers"`; Passengers int `json:"passengers"`; OnTrip int `json:"on_trip"`; Ticks int64 `json:"ticks"`; LastTickMs int64 `json:"last_tick_ms"` }

// Worker admin (C05)
type PauseRequest struct { Seconds int `json:"seconds"` }
const ( PauseDefaultSeconds = 35; PauseMaxSeconds = 60 ) // 1–60
```

### 4. `internal/contracts/ride`

```go
type LatLng = geo.LatLng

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
    UpdateSetMode     = "set-mode" // C11

    // Validator rejection codes (err.Error() exactly equal)
    RejectOfferNotCurrent = "offer_not_current"
    RejectInvalidState    = "invalid_state"
    RejectTooFar          = "too_far"

    ArrivalTolM = 100.0
)
func WorkflowID(rideID string) string                 // "ride-" + rideID
func UpdateIDArrived(rideID string) string             // "<ride_id>:arrived"
func UpdateIDStart(rideID string) string               // "<ride_id>:start"
func UpdateIDComplete(rideID string) string            // "<ride_id>:complete"
func UpdateIDCancel(rideID string) string              // "<ride_id>:cancel"
func UpdateIDSetMode(rideID string, n int) string      // "<ride_id>:mode:<n>" (n = caller counter)
// answer-offer uses UpdateID = OfferID

// Activities (names registered in the worker)
const (
    ActCreateRide = "CreateRide"; ActFindCandidates = "FindCandidates"; ActReserveDriver = "ReserveDriver"
    ActExpireOffer = "ExpireOffer"; ActRejectOffer = "RejectOffer"; ActConfirmRide = "ConfirmRide"
    ActMarkArrived = "MarkArrived"; ActMarkStarted = "MarkStarted"; ActReleaseDriver = "ReleaseDriver"
    ActCompleteRide = "CompleteRide"; ActChargePayment = "ChargePayment"; ActCancelRide = "CancelRide"
    ActMarkNoShow = "MarkNoShow"; ActMarkNoDriver = "MarkNoDriver"; ActSetMode = "SetMode"
)

type Status string
const (
    StatusRequested Status = "REQUESTED"; StatusMatching Status = "MATCHING"; StatusAssigned Status = "ASSIGNED"
    StatusArrived Status = "ARRIVED"; StatusInProgress Status = "IN_PROGRESS"; StatusCompleted Status = "COMPLETED"
    StatusCancelled Status = "CANCELLED"; StatusNoShow Status = "NO_SHOW"; StatusNoDriver Status = "NO_DRIVER"
)
func (s Status) Terminal() bool
type Sub string
const ( SubNone Sub = ""; SubSearching Sub = "SEARCHING"; SubOffering Sub = "OFFERING"; SubConfirming Sub = "CONFIRMING"; SubExpiring Sub = "EXPIRING" ) // C03
const ( ResultAssigned = "ASSIGNED"; ResultRejected = "REJECTED"; ResultLost = "LOST" ) // answer-offer

// Input/state
type Timing struct {
    OfferTimeout time.Duration; MaxRounds int; SearchRadiiM []float64; ArrivalWait time.Duration; ArrivalTolM float64
    RoundBackoff time.Duration // 3s / TIME_WARP (C09)
}
const RoundBackoffBase = 3 * time.Second
func (t Timing) RadiusForRound(round int) float64 // round starts at 1; uses SearchRadiiM[min(round-1, len-1)]
type RideInput struct { RideID string; PassengerID int; Pickup LatLng; Dest LatLng; Timing Timing }
type Hold struct { OfferID string; RideID string; DriverID int; Fence int64; Round int; Seq int }
type RideState struct { Status Status; Sub Sub; Round int; CurrentOffer *Hold; DriverID int; Mode string } // no Version (C06)

// Updates
type AnswerOfferInput  struct { OfferID string; DriverID int; Accepted bool }
type AnswerOfferResult struct { Status string }
type ArrivedInput      struct { At LatLng }
type StartInput        struct{}
type CompleteInput     struct { At LatLng; DistM float64; DurS float64 }
type CompleteResult    struct { Status string; FareCents int }
type CancelInput       struct { Reason string }
type StatusResult      struct { Status string }
type SetModeInput      struct { Mode string }  // "auto" | "manual"
type SetModeResult     struct { Mode string }

// Activities
type FindCandidatesInput struct { RideID string; Pickup LatLng; RadiusM float64; Exclude []int; Limit int } // Limit default 10
type Candidate           struct { DriverID int; DistanceM float64 }
type ReserveDriverInput  struct { RideID string; DriverID int; Round int; Seq int; ExpiresAt time.Time; DistanceM float64 } // C01, C02
type MarkArrivedInput    struct { RideID string; At LatLng }
type MarkStartedInput    struct { RideID string }
type ReleaseDriverInput  struct { RideID string; Hold Hold }
type CompleteRideInput   struct { RideID string; DistM float64; DurS float64 }
type CompleteRideOutput  struct { FareCents int }
type ChargePaymentInput  struct { RideID string; AmountCents int }
type CancelRideInput     struct { RideID string; Reason string; DriverID *int }
type MarkNoShowInput     struct { RideID string; DriverID int }
type MarkNoDriverInput   struct { RideID string; Rounds int }
type SetModeActInput     struct { RideID string; Mode string } // activity SetMode (C11)

// Fare (temporal.md#activities)
const ( FareBaseCents = 500; FarePerKmCents = 250; FarePerMinCents = 40 )
func Fare(distM, durS float64) int // 500 + round(distM/1000*250) + round(durS/60*40), math.Round

// Activity options
const (
    ActStartToClose      = 5 * time.Second
    ActScheduleToClose   = 20 * time.Second
    ActRetryInitial      = 200 * time.Millisecond
    ActRetryBackoff      = 2.0
    ActRetryMaxAttempts  = 5
    ChargeScheduleToClose = 10 * time.Minute // and unlimited attempts
    ReserveStartToClose   = 60 * time.Second // ReserveDriver covers the debug pause (C05)
    ReserveScheduleToClose = 90 * time.Second
    CandidateLimit       = 10
    GeoSearchCount       = 50
)

// Non-retryable errors: ApplicationError type = name
const ( ErrTypeDriverTaken = "ErrDriverTaken"; ErrTypeFenceLost = "ErrFenceLost"; ErrTypeInvalidState = "ErrInvalidState" ) // C07
func NewErrDriverTaken(msg string) error // temporal.NewNonRetryableApplicationError(msg, ErrTypeDriverTaken, nil)
func NewErrFenceLost(msg string) error
func NewErrInvalidState(msg string) error
func IsDriverTaken(err error) bool       // errors.As(*temporal.ApplicationError) && Type()==ErrTypeDriverTaken
func IsFenceLost(err error) bool
func IsInvalidState(err error) bool
// Domain errors for use inside activities before converting:
var ErrDriverTaken   = errors.New("ErrDriverTaken")
var ErrFenceLost     = errors.New("ErrFenceLost")
var ErrInvalidState  = errors.New("ErrInvalidState")
```

The workflow/activities structs **do not** have JSON tags (the contract defines them without tags; the Temporal data converter uses the field names). Do not add tags so as not to diverge between caller and worker.

### 5. `internal/platform/kafkax`

```go
// NewClient creates a *kgo.Client with contract defaults: SeedBrokers, RequiredAcks(AllISRAcks),
// ProducerLinger(5ms), ProducerBatchCompression(SnappyCompression()), idempotency (franz-go default).
// extra opts are appended (e.g.: kgo.ConsumerGroup, kgo.ConsumeTopics, kgo.Balancers(kgo.CooperativeStickyBalancer())).
func NewClient(brokers []string, opts ...kgo.Opt) (*kgo.Client, error)

// SyncProduce produces all records and waits for ack from all; returns the first error.
func SyncProduce(ctx context.Context, cl *kgo.Client, recs ...*kgo.Record) error

// Ping for httpx.Check.
func Ping(ctx context.Context, cl *kgo.Client) error

// Headers
func SetHeader(r *kgo.Record, key, value string)   // replaces if it already exists
func Header(r *kgo.Record, key string) (string, bool)
// W3C Trace: uses otel.GetTextMapPropagator() with a carrier over r.Headers.
func InjectTrace(ctx context.Context, r *kgo.Record)
func ExtractTrace(ctx context.Context, r *kgo.Record) context.Context
type RecordCarrier struct{ R *kgo.Record } // implements propagation.TextMapCarrier

// Record constructors
func LocationRecord(ctx context.Context, it events.LocationItem) (*kgo.Record, error)  // topic locations, key entity_id, traceparent
func RideEventRecord(ctx context.Context, env events.Envelope) (*kgo.Record, error)    // topic ride-events, key ride_id, headers event_id/type/traceparent
// ContextFromTraceparent creates a ctx from a traceparent in text (outbox.traceparent column, C13); "" returns parent.
func ContextFromTraceparent(parent context.Context, traceparent string) context.Context
func DLQRecord(src *kgo.Record, cause error) *kgo.Record                                // topic ride-events.dlq, same key/value, original headers + error

// Dedup for ride-events consumers (kafka.md#consumption)
type Deduper struct{ /* LRU of event_id + map ride_id -> last version */ }
func NewDeduper(size int) *Deduper  // size 10000 recommended
// Seen returns true if the event should be IGNORED (event_id already seen or version <= last of the ride).
// Otherwise it records it and returns false. Safe for concurrent use.
func (d *Deduper) Seen(env events.Envelope) bool
```

The LRU can be implemented with `container/list` (no new dependency). The `ride_id → version` map must also have a limit (LRU eviction with the same size).

### 6. `internal/platform/valkeyx`

```go
const (
    KeyDriversAll      = "drivers:all"
    KeyPassengersAll   = "passengers:all"
    KeyDriversLastSeen = "drivers:last_seen"
    KeySimConfig       = "sim:config"
    KeyDebugPauseUntilMs = "debug:pause_until_ms" // C05, TTL 60 s
    TripTTL            = 6 * time.Hour
    RideModeTTL        = 24 * time.Hour
    DebugPauseTTL      = 60 * time.Second
)
func KeyDriverLock(driverID int) string  // "lock:driver:42"
func KeyTrip(rideID string) string       // "trip:<ride_id>"
func KeyRideMode(rideID string) string   // "ride:<ride_id>:mode"

// Fields of the trip:{ride_id} hash
const (
    TripDriverID = "driver_id"; TripPhase = "phase"; TripTargetLat = "target_lat"; TripTargetLng = "target_lng"
    TripLastSeq = "last_seq"; TripLastLat = "last_lat"; TripLastLng = "last_lng"; TripLastSimTsMs = "last_sim_ts_ms"
    TripDistM = "dist_m"; TripStartSimTsMs = "trip_start_sim_ts_ms"; TripHits = "hits"
    TripArrivedAcked = "arrived_acked"; TripCompleteAcked = "complete_acked"
)

// Script names = file name without .lua
const (
    ScriptReleaseLock       = "release_lock"
    ScriptApplyTripPosition = "apply_trip_position" // file delivered by B03
)

func NewClient(addr string) (valkey.Client, error) // valkey.NewClient(valkey.ClientOption{InitAddress: []string{addr}, DisableCache: true})
func Ping(ctx context.Context, c valkey.Client) error

//go:embed scripts/*.lua
var scriptFS embed.FS

type Scripts struct{ /* map[string]*valkey.Lua */ }

// LoadScripts reads all embedded scripts/*.lua, creates valkey.NewLuaScript for each
// and does SCRIPT LOAD on the server (warm-up). SCRIPT LOAD failure is not fatal (EVALSHA falls back).
func LoadScripts(ctx context.Context, c valkey.Client) (*Scripts, error)
func (s *Scripts) Has(name string) bool
// Exec runs via EVALSHA with automatic fallback to EVAL on NOSCRIPT (valkey.Lua.Exec does this).
// Nonexistent script → ErrScriptNotFound.
func (s *Scripts) Exec(ctx context.Context, c valkey.Client, name string, keys, args []string) valkey.ValkeyResult
var ErrScriptNotFound = errors.New("valkeyx: script not found")
func Names() []string // embedded names, sorted

// Lock helpers (valkey.md#lock-acquisition-without-script)
// AcquireDriverLock: SET NX PX; if nil, GET; same rideID → PEXPIRE and true; other → false.
func AcquireDriverLock(ctx context.Context, c valkey.Client, driverID int, rideID string, ttl time.Duration) (bool, error)
// ReleaseDriverLock: release_lock.lua; returns true if it deleted.
func (s *Scripts) ReleaseDriverLock(ctx context.Context, c valkey.Client, driverID int, rideID string) (bool, error)
```

`scripts/release_lock.lua` with the exact content from `valkey.md`. **Extension mechanism for B03:** `//go:embed scripts/*.lua` picks up any new file in the folder; B03 only adds `scripts/apply_trip_position.lua` and starts calling `s.Exec(ctx, c, valkeyx.ScriptApplyTripPosition, ...)`. Nothing in this task may list files by hand.

### 7. `internal/platform/pgx`

Package named `pgx` (same as the directory). Anyone importing it together with `github.com/jackc/pgx/v5` uses an alias: `rmpg "ridematching/internal/platform/pgx"`.

```go
// NewPool: pgxpool.ParseConfig(dsn), MaxConns 10 (overridable via opts), optional OTel tracer, initial Ping
// with retry until ctx (500 ms backoff) to tolerate Postgres starting up.
func NewPool(ctx context.Context, dsn string, opts ...Option) (*pgxpool.Pool, error)
type Option func(*pgxpool.Config)
func WithMaxConns(n int32) Option

// WithTx opens a transaction (ReadCommitted), calls fn, commits; rollback on error or panic (repanics).
func WithTx(ctx context.Context, pool *pgxpool.Pool, fn func(tx pgx.Tx) error) error
func Ping(ctx context.Context, pool *pgxpool.Pool) error
```

### 8. `internal/platform/outbox`

```go
// Insert writes the envelope to the outbox table (database.md) inside tx.
// INSERT INTO outbox (event_id, ride_id, type, version, payload, traceparent) VALUES (...)
// ON CONFLICT (event_id) DO NOTHING. payload = env.Payload.
// created_at keeps Postgres's DEFAULT now(): it is what becomes occurred_at of the envelope
// published by the Relay (C13); env.OccurredAt is ignored. Returns the created_at written.
// traceparent = W3C context of the active span in ctx (otel.GetTextMapPropagator()); NULL without a valid span.
func Insert(ctx context.Context, tx pgx.Tx, env events.Envelope) (createdAt time.Time, err error)

// BumpVersion: UPDATE rides SET version = version + 1, updated_at = now() WHERE id = $1 RETURNING version.
// No row → ErrRideNotFound.
func BumpVersion(ctx context.Context, tx pgx.Tx, rideID string) (int, error)
var ErrRideNotFound = errors.New("outbox: ride not found")

// Emit = BumpVersion + NewEnvelope(uuid.NewString(), rideID, version, now.UTC(), p) + Insert.
// Shortcut used by the activities; returns the stored envelope, with OccurredAt = created_at returned by Insert.
func Emit(ctx context.Context, tx pgx.Tx, rideID string, now time.Time, p events.Payload) (events.Envelope, error)
```

Note: `CreateRide` creates the ride already with `version=1` (temporal.md); it **does not** use `BumpVersion`, but rather `NewEnvelope(..., version=1, ...)` + `Insert`. Document this in `doc.go`.

### 9. `internal/platform/temporalx`

```go
// Dial connects to Temporal with:
//  - HostPort = cfg.TemporalAddr, Namespace = cfg.TemporalNamespace
//  - Logger = log.NewStructuredLogger(logger) (go.temporal.io/sdk/log)
//  - Interceptors = opentelemetry.NewTracingInterceptor (go.temporal.io/sdk/contrib/opentelemetry)
//  - MetricsHandler = opentelemetry.NewMetricsHandler with otel.GetMeterProvider()
// Retries until ctx expires (Temporal may start after the service).
func Dial(ctx context.Context, cfg config.Common, logger *slog.Logger) (client.Client, error)
func Ping(ctx context.Context, c client.Client) error // c.CheckHealth
```

### 10. `internal/platform/devauth`

```go
type Role string
const ( RoleOps Role = "ops"; RoleDriver Role = "driver"; RolePassenger Role = "passenger" )
const TokenTTL = 12 * time.Hour

type Claims struct {
    Role        Role `json:"role"`
    DriverID    int  `json:"driver_id,omitempty"`
    PassengerID int  `json:"passenger_id,omitempty"`
    jwt.RegisteredClaims // only exp and iat are used
}

// Issue: HS256. role=driver requires id>0 in DriverID; passenger likewise in PassengerID; ops ignores id.
func Issue(secret []byte, role Role, id int, now time.Time, ttl time.Duration) (string, error)
// Verify: only accepts HS256 (jwt.WithValidMethods), requires exp, validates known role.
func Verify(secret []byte, token string, now time.Time) (*Claims, error)
var ErrInvalidToken = errors.New("devauth: invalid token")

// HTTP Middleware: reads "Authorization: Bearer <jwt>", verifies, puts Claims in the context.
// No token or invalid → 401 {"error":"unauthorized"}.
func Middleware(secret []byte, next http.Handler) http.Handler
func ClaimsFrom(ctx context.Context) (*Claims, bool)
```

## Metrics and logs

This task does not define business metrics. Optional, but if you do, use these names (the `service` label comes from `httpx`'s `Registerer`):

- `rm_kafka_produce_duration_seconds` (histogram, label `topic`) in `SyncProduce` when it receives a `prometheus.Registerer` via an option.

Logs: no package here logs on its own, except `temporalx` (via the logger it receives) and `pgx.NewPool` (retry at `debug`).

## Acceptance criteria

- [x] `make lint` and `make test` pass; `go.mod` still has `go 1.23`.
- [x] `events`: for **each** of the 13 types (includes `RideModeChanged`) there is a file `internal/contracts/events/testdata/<Type>.json` with a complete envelope (fields from `events.md`, realistic Rio values, `offer_id` in the format `<ride_id>:<seq>`, and `DriverOffered` with `seq`); the test decodes with `json.Unmarshal` into `Envelope`, calls `DecodePayload`, re-serializes, and compares with `assert.JSONEq`. Also `LocationItem.json` (example from `events.md` with a real UUID) and `LocationItem_no_ride.json` (without `ride_id`/`phase`, which **must not** appear in the output).
- [x] `events`: test that ensures `RideCancelled{DriverID: nil}` serializes **without** the `driver_id` key (C12) and that no output JSON contains `null`.
- [x] `events`: table tests for `Validate` covering each of the 8 codes from `events.md` (C18) and a valid item; `ParseEntityID`/`OfferID`/`ParseOfferID` with invalid cases (`OfferID("r", 3) == "r:3"`).
- [x] `api`: JSON round-trip of `RideView` (without `driver_id`/`dist_m`/`fare_cents` when nil: keys absent), `Snapshot`, `LocationBatchResponse` (rejected empty = `[]`), `PositionsMessage` (with `removed`, empty = `[]`), `SimConfig`, and `SimConfig.Apply` for a partial patch; constants `batch_too_large`, `body_too_large`, `invalid_query`, `dependency_unavailable` exist.
- [x] `ride`: `UpdateSetMode`, `UpdateIDSetMode("r", 2) == "r:mode:2"`, `ActSetMode`, `SubExpiring`, `Hold.Seq`, `ReserveDriverInput.{Seq,DistanceM}`, `Timing.RoundBackoff` exist; `RideState` has no `Version`; `IsInvalidState(NewErrInvalidState("x"))` is true and the error is non-retryable.
- [x] `ride`: `Fare` with cases (0 m/0 s = 500; 5 000 m/600 s = 500+1250+400 = 2150; rounding 1 234 m/61 s = 500+309+41 = 850); `RadiusForRound` (round 1 → 1000, round 9 → 8000); `IsDriverTaken(NewErrDriverTaken("x"))` is true and `IsFenceLost` is false for it; `WorkflowID`/UpdateIDs.
- [x] `geo`: Haversine Centro→Copacabana ≈ 7 530 m (±1%) and zero distance; `Bearing` north=0 and east≈90; `Lerp` t=0/0.5/1 and clamp; `InBBox` at the edges; `Offset` followed by `Haversine` returns the distance (±0,5 m); all `Hotspots` within `RioBBox`.
- [x] `kafkax`: unit tests for headers, `InjectTrace`/`ExtractTrace` (span context round-trip), `RideEventRecord` (key, `event_id`/`type` headers), `DLQRecord` (`error` header), `Deduper` (repeated event_id, lower version, LRU eviction). Integration (`//go:build integration`, Redpanda `v24.2.7` via testcontainers): create a topic, `SyncProduce` 100 records, consume and verify.
- [x] `valkeyx`: unit tests for key names (includes `debug:pause_until_ms`) and `Names()` containing `release_lock`. Integration (`valkey/valkey:8.0`): `LoadScripts`; `AcquireDriverLock` (same ride renews, another ride is denied); `ReleaseDriverLock` only deletes from the owner; `Exec` after `SCRIPT FLUSH` still works (EVAL fallback); `Exec` of a nonexistent name → `ErrScriptNotFound`.
- [x] `pgx`/`outbox` integration (`postgres:16`): create `rides` and `outbox` according to `database.md` in the test; `WithTx` rolls back on error; `Emit` increments `version` and writes the row with `payload` JSONB equal to `env.Payload`, `traceparent` populated when the ctx has a valid span (NULL without a span), and `created_at` from Postgres returned as `OccurredAt`; repeated `Insert` of the same `event_id` does not duplicate.
- [x] `devauth`: issue/verify the three roles; expired token, wrong signature, and `alg: none` rejected; `Middleware` returns 401 without a header and puts claims in the ctx with a valid header.
- [x] `temporalx`: unit test that `Dial` with a short ctx against an unreachable address returns an error (without hanging).
- [x] No import cycle (`go vet ./...` passes) and the graph follows the "Dependency graph" section.

## How to test

```bash
make lint
make test
go test -tags=integration ./internal/platform/... -count=1 -v   # requires Docker
go test ./internal/contracts/... ./internal/geo/... -v
```

## Pitfalls

- **JSON tags on Temporal structs.** Do not add them: the Ride API and the worker must serialize identically; changing only one side breaks Updates silently.
- **`null` in JSON**: the contract forbids it (C12). Every optional field (pointer or empty string) gets `omitempty`; required slices (`items`, `removed`, `rejected`) come out as `[]`.
- **`time.Time` in JSON**: `OccurredAt`/`ExpiresAt` must come out in UTC. Use `.UTC().Truncate(time.Millisecond)` when constructing them; the round-trip test compares exact strings.
- **`json.RawMessage` and JSONB**: Postgres reorders keys and removes spaces from `jsonb`. When comparing in the outbox test, use `JSONEq`, not byte equality.
- **`go:embed` with a glob that matches no files** fails to compile; `release_lock.lua` guarantees at least one. Do not use `scripts/*` (it would catch non-Lua files).
- **valkey-go `DisableCache`**: client-side caching requires RESP3/tracking; leave it disabled so it does not confuse `trip:*` reads.
- **Package `pgx` with the same name**: always alias it in the import (`rmpg`); explain it in `doc.go`.
- **Testcontainers on Windows/WSL**: Ryuk may fail; document `TESTCONTAINERS_RYUK_DISABLED=true` as an alternative, without leaving it in the code.
- **`go.temporal.io/sdk/contrib/opentelemetry`** is a separate module; pin a version compatible with the SDK and with Go 1.23.
- **Versions that require Go ≥ 1.24** (testcontainers-go, recent otel): pin earlier versions instead of raising the `go` directive.

## Implementer notes

### Decisions

- **Pinned dependencies for Go 1.23**: franz-go v1.17.1 (+ kadm v1.12.0), valkey-go v1.0.45, pgx/v5 v5.7.1, Temporal SDK v1.31.0 with contrib/opentelemetry v0.6.0, testcontainers-go v0.34.0 (incl. postgres/valkey/redpanda modules), otel v1.34.0, jwt/v5 v5.2.1. `go.mod` keeps `go 1.23` and has no `toolchain` line. contrib/opentelemetry v0.7.0 with SDK >= v1.32 is incompatible: MVS selects a `go.temporal.io/api` version that removed `cloud/cloudservice/v1`, which the SDK still imports.
- `LatLng` is defined once in `internal/geo` and aliased in events/api/ride. `contracts/api` imports events for WebSocket payloads; no cycles (`go vet ./...` clean).
- `api.OfferView` includes `Seq int` to follow http-api.md and C29; the struct snippet in this task omitted it, so this is an additive reconciliation with the contract (source of truth).
- `Snapshot`, `LocationBatchResponse` and `PositionsMessage` have small custom `MarshalJSON` methods so required slices are `[]` instead of `null` even when callers leave them nil (C12).
- `kafkax.Deduper` keeps two bounded LRUs (event ids and ride -> last version); every operation is mutex-protected.
- `valkeyx.Scripts.Exec` for an unknown name returns a `ValkeyResult` carrying `ErrScriptNotFound`. valkey-go v1.0.45 has no public constructor for an error result (it appears only in versions requiring Go >= 1.26), so the helper uses a context whose `Err()` is the sentinel; valkey-go returns `newErrResult(ctx.Err())`. The integration test verifies `errors.Is(res.Error(), ErrScriptNotFound)`.
- `pgx` implements a small OTel `pgx.QueryTracer` locally instead of adding another dependency; `WithQueryTracer` can override it. `outbox.Insert` returns the original `created_at` on `ON CONFLICT DO NOTHING` and ignores `env.OccurredAt` as specified.
- The optional `rm_kafka_produce_duration_seconds` histogram was not added (the contract marks it optional and no Registerer option was requested by any task).

### Test results

- `make lint` (golangci-lint v2.16.0): 0 issues. `make test RACE=`: all packages pass. `go vet ./...`: clean. `go test ./internal/contracts/... ./internal/geo/... -v`: all pass (13 event payload fixtures round-trip).
- Integration tests compile with `-tags=integration`. Executed successfully against the podman machine API (`DOCKER_HOST=npipe:////./pipe/podman-machine-default`, `TESTCONTAINERS_RYUK_DISABLED=true`): valkeyx (LoadScripts, lock renew/deny/owner release, EVAL fallback after SCRIPT FLUSH, unknown script) and outbox/pgx (schema, WithTx rollback, Emit version+payload+traceparent+created_at, duplicate Insert no-op, ErrRideNotFound).
- **Not executed**: `kafkax` integration test (Redpanda `v24.2.7`). Pulling `docker.redpanda.com/redpandadata/redpanda:v24.2.7` failed with `toomanyrequests: You have reached your unauthenticated pull rate limit` on this machine (both via testcontainers and `podman pull`). The test is written with `//go:build integration`, compiles, and must be rerun where the image is available.
- On Windows with `core.autocrlf=true`, git checkout gives CRLF working-tree files that gofmt flags; `go fmt ./...` normalizes them locally. No F01 file has a content change in this commit.

### Open items

- B03 must add `internal/platform/valkeyx/scripts/apply_trip_position.lua`; `//go:embed scripts/*.lua` and `Names()` pick it up automatically.
- Re-run `go test -tags=integration ./internal/platform/kafkax/...` on a machine with Redpanda image access.

