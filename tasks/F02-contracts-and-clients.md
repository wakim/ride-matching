---
id: F02
title: Tipos dos contratos, clientes de infraestrutura, geo, outbox, devauth
track: fundação
status: todo
assignee: ""
depends_on: [F01]
contracts: [events.md, http-api.md, temporal.md, kafka.md, valkey.md, database.md, config.md]
---

## Contexto

Depois da F01 o repositório compila, mas cada serviço ainda teria que redefinir payloads, nomes de Updates, chaves do Valkey e clientes de infraestrutura. Esta tarefa transforma `docs/contracts/` em **código Go compartilhado** para que as tarefas B01–B12 rodem em paralelo sem divergir. Tudo aqui é biblioteca: nenhum binário.

Leia antes, inteiros: todos os arquivos de `docs/contracts/`, `docs/conventions.md` e o código de `internal/platform/{config,logx,otelx,httpx}` (F01).

## Objetivo

Pacotes `internal/contracts/{events,api,ride}`, `internal/geo` e `internal/platform/{kafkax,valkeyx,pgx,temporalx,outbox,devauth}` implementados, documentados e testados, com nomes **idênticos** aos dos contratos.

## Escopo

**Dentro**

- Tipos Go de todos os payloads, requests/responses, inputs/outputs de workflow, Updates e activities, com tags JSON.
- Constantes de nomes (tópicos, headers, grupos, chaves Valkey, Updates, activities, códigos de erro).
- Validação de `LocationItem`.
- Clientes/helpers de Kafka, Valkey (com scripts Lua embutidos), Postgres, Temporal.
- Tudo o que entrou nos contratos pela rodada 2 (`docs/contracts/CHANGES.md` C01–C26): evento `RideModeChanged`, `seq` da oferta, `DistanceM` no `ReserveDriver`, Update `set-mode`, erro `ErrInvalidState`, `outbox.traceparent`, `removed` em `positions`, chave `debug:pause_until_ms`.
- Helper de outbox, JWT de dev, funções geográficas puras.
- Testes de unidade (e de integração com build tag `integration` para `valkeyx`, `pgx`, `outbox`, `kafkax`).

**Fora**

- Lógica de negócio (workflow, activities, processor, etc.).
- `apply_trip_position.lua` (B03). Aqui só o mecanismo que o carrega automaticamente quando o arquivo existir.
- Migrations SQL (I03). Os testes de integração de `outbox` criam só a tabela de que precisam.

## Arquivos

Pode criar/alterar:

- `internal/contracts/**` (`events/`, `api/`, `ride/`)
- `internal/platform/kafkax/**`
- `internal/platform/valkeyx/**` (inclui `scripts/release_lock.lua`)
- `internal/platform/pgx/**`
- `internal/platform/temporalx/**`
- `internal/platform/outbox/**`
- `internal/platform/devauth/**`
- `internal/geo/**`
- `go.mod`, `go.sum` (acréscimos)

## Especificação

### Grafo de dependências entre pacotes (sem ciclos)

```
geo            ← (nada do projeto)
contracts/events ← geo
contracts/api    ← events, geo
contracts/ride   ← geo   (+ go.temporal.io/sdk/temporal para erros)
platform/kafkax  ← events
platform/valkeyx ← (nada do projeto)
platform/pgx     ← (nada do projeto)
platform/outbox  ← events, platform/pgx (só tipos de jackc/pgx)
platform/temporalx ← platform/config
platform/devauth ← (nada do projeto)
```

`LatLng` é definido **uma vez** em `internal/geo` e reexportado por alias (`type LatLng = geo.LatLng`) em `events`, `api` e `ride`.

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

func Haversine(a, b LatLng) float64          // metros; fórmula com atan2 (igual à do Lua em valkey.md)
func Bearing(a, b LatLng) float64            // graus [0,360), 0 = norte, sentido horário
func Lerp(a, b LatLng, t float64) LatLng     // interpolação linear em lat/lng, t limitado a [0,1]
func InBBox(p LatLng, b BBox) bool           // bordas inclusivas
func (b BBox) Contains(p LatLng) bool        // = InBBox
func Offset(p LatLng, distM, bearingDeg float64) LatLng // destino a distM no rumo dado (útil ao simulador)
func WithinRadius(p, center LatLng, radiusM float64) bool // Haversine <= radiusM (geofence)
```

Haversine exatamente como o Lua (para os testes de B03 compararem):

```go
dLat := rad(b.Lat-a.Lat); dLng := rad(b.Lng-a.Lng)
h := sin(dLat/2)^2 + cos(rad(a.Lat))*cos(rad(b.Lat))*sin(dLng/2)^2
return EarthRadiusM * 2 * math.Atan2(math.Sqrt(h), math.Sqrt(1-h))
```

### 2. `internal/contracts/events`

#### Nomes Kafka (`kafka.go`)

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
func ParseEntityID(s string) (EntityKind, int, error)    // erro se prefixo/numero inválidos ou id <= 0

// Códigos de rejeição do Ingest (campo "reason"; lista fechada em events.md, CHANGES.md C18).
const (
    RejectInvalidEntityID    = "invalid_entity_id"     // prefixo/número inválidos ou id <= 0
    RejectKindMismatch       = "kind_mismatch"         // kind diferente do prefixo de entity_id
    RejectOutsideArea        = "outside_area"          // fora de geo.RioBBox (também NaN/Inf)
    RejectInvalidSeq         = "invalid_seq"           // seq <= 0
    RejectInvalidSpeed       = "invalid_speed"         // speed_kmh < 0, NaN ou Inf
    RejectInvalidHeading     = "invalid_heading"       // fora de [0,360], NaN ou Inf
    RejectInvalidPhase       = "invalid_phase"         // phase não vazia e diferente de pickup/trip, ou phase sem ride_id
    RejectRideIDWithoutPhase = "ride_id_without_phase" // ride_id presente sem phase
)

// ValidationError carrega o código; Error() devolve o código.
type ValidationError struct{ Reason string }

// Validate aplica as regras de events.md. Ordem: entity_id, kind, seq,
// lat/lng (geo.RioBBox), speed, heading, phase/ride_id.
func (it LocationItem) Validate() error
```

Os códigos são exatamente os de `events.md` (C18); não invente outros. O contrato não define código para `sim_ts_ms`/`sent_at_ms`, então `Validate` não os checa.

#### `Envelope` e payloads (`envelope.go`, `payloads.go`)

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
var AllTypes = []EventType{ /* os 13 acima, nesta ordem (a de events.md) */ }

type Envelope struct {
    EventID    string          `json:"event_id"`
    Type       EventType       `json:"type"`
    RideID     string          `json:"ride_id"`
    Version    int             `json:"version"`
    OccurredAt time.Time       `json:"occurred_at"`   // = outbox.created_at (C13); serializar em UTC, RFC 3339 com ms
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
type RideCancelled   struct { DriverID *int `json:"driver_id,omitempty"`; Reason string `json:"reason"` } // omitido quando não havia motorista (C12)
type RideModeChanged struct { Mode string `json:"mode"` } // "auto" | "manual" (C11)
type PassengerNoShow struct { DriverID int `json:"driver_id"` }
type NoDriverFound   struct { Rounds int `json:"rounds"` }
type PaymentCaptured struct { AmountCents int `json:"amount_cents"` }

// Payload é implementado por todos os structs acima.
type Payload interface{ EventType() EventType }

// NewEnvelope serializa o payload; Type vem de p.EventType(); OccurredAt em UTC truncado a ms.
func NewEnvelope(eventID, rideID string, version int, occurredAt time.Time, p Payload) (Envelope, error)
// DecodePayload devolve o struct concreto (ponteiro) conforme env.Type; tipo desconhecido = erro.
func DecodePayload(env Envelope) (Payload, error)
// Decode é atalho genérico: var p DriverOffered; err := events.Decode(env, &p) (confere o tipo).
func Decode[T Payload](env Envelope, dst *T) error
func OfferID(rideID string, seq int) string              // "<ride_id>:<seq>", seq sequencial por corrida (C01)
func ParseOfferID(s string) (rideID string, seq int, err error) // erro se seq <= 0 ou formato inválido
```

Serialização de opcionais: campos opcionais são **omitidos** quando ausentes (`omitempty`), nunca `null` (`events.md`, C12). Vale para `ride_id`/`phase` de `LocationItem` e `driver_id` de `RideCancelled`.

### 3. `internal/contracts/api`

```go
type LatLng = geo.LatLng

// Erros (http-api.md): corpo {"error","message"}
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
    ErrBatchTooLarge         = "batch_too_large"        // 413, acima de INGEST_MAX_BATCH (C18)
    ErrBodyTooLarge          = "body_too_large"         // 413, corpo acima de 8 MiB (C18)
    ErrUnauthorized          = "unauthorized"           // 401 sem token ou token inválido (C19)
    ErrForbidden             = "forbidden"              // 403 papel errado (C19)
    ErrInvalidQuery          = "invalid_query"          // 400 (C19)
    ErrDependencyUnavailable = "dependency_unavailable" // 503 Temporal, Postgres ou Valkey fora (C19)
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
type LocationBatchResponse struct { Accepted int `json:"accepted"`; Rejected []ItemRejection `json:"rejected"` } // [] e não null

// Gateway (WebSocket), campo discriminador "t"
const ( MsgViewport = "viewport"; MsgPing = "ping"; MsgHello = "hello"; MsgPositions = "positions"; MsgRideEvent = "ride_event"; MsgPong = "pong" )
type ClientMessage struct { T string `json:"t"`; BBox *[4]float64 `json:"bbox,omitempty"` } // [minLng,minLat,maxLng,maxLat]
type HelloMessage     struct { T string `json:"t"`; Pod string `json:"pod"`; ServerTimeMs int64 `json:"server_time_ms"` }
type PositionItem     struct { ID string `json:"id"`; Lat float64 `json:"lat"`; Lng float64 `json:"lng"`; Heading float64 `json:"heading"`; SpeedKmh float64 `json:"speed_kmh"`; RideID string `json:"ride_id,omitempty"`; Phase string `json:"phase,omitempty"` }
type PositionsMessage struct { T string `json:"t"`; TsMs int64 `json:"ts_ms"`; Items []PositionItem `json:"items"`; Removed []string `json:"removed"`; Full bool `json:"full"` } // ID e Removed = entity_id completo (C21); Items/Removed vazios = []
type RideEventMessage struct { T string `json:"t"`; Event events.Envelope `json:"event"` }
type PongMessage      struct { T string `json:"t"` }

// Simulador
type SimConfig struct {
    Paused bool `json:"paused"`; SpeedKmh float64 `json:"speed_kmh"`; SpeedMode string `json:"speed_mode"`
    SpeedJitter float64 `json:"speed_jitter"`; Stops bool `json:"stops"`; GPSNoiseM float64 `json:"gps_noise_m"`
    ActiveDrivers int `json:"active_drivers"`; ActivePassengers int `json:"active_passengers"`
}
// SimConfigPatch: PUT parcial (merge). Campos ponteiro; nil = não alterar.
type SimConfigPatch struct { Paused *bool `json:"paused,omitempty"`; /* ... mesmo conjunto, todos ponteiros */ }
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

    // Códigos de recusa do validator (err.Error() exatamente igual)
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
func UpdateIDSetMode(rideID string, n int) string      // "<ride_id>:mode:<n>" (n = contador do chamador)
// answer-offer usa UpdateID = OfferID

// Activities (nomes registrados no worker)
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

// Input/estado
type Timing struct {
    OfferTimeout time.Duration; MaxRounds int; SearchRadiiM []float64; ArrivalWait time.Duration; ArrivalTolM float64
    RoundBackoff time.Duration // 3s / TIME_WARP (C09)
}
const RoundBackoffBase = 3 * time.Second
func (t Timing) RadiusForRound(round int) float64 // round começa em 1; usa SearchRadiiM[min(round-1, len-1)]
type RideInput struct { RideID string; PassengerID int; Pickup LatLng; Dest LatLng; Timing Timing }
type Hold struct { OfferID string; RideID string; DriverID int; Fence int64; Round int; Seq int }
type RideState struct { Status Status; Sub Sub; Round int; CurrentOffer *Hold; DriverID int; Mode string } // sem Version (C06)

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

// Tarifa (temporal.md#activities)
const ( FareBaseCents = 500; FarePerKmCents = 250; FarePerMinCents = 40 )
func Fare(distM, durS float64) int // 500 + round(distM/1000*250) + round(durS/60*40), math.Round

// Opções de activity
const (
    ActStartToClose      = 5 * time.Second
    ActScheduleToClose   = 20 * time.Second
    ActRetryInitial      = 200 * time.Millisecond
    ActRetryBackoff      = 2.0
    ActRetryMaxAttempts  = 5
    ChargeScheduleToClose = 10 * time.Minute // e tentativas ilimitadas
    ReserveStartToClose   = 60 * time.Second // ReserveDriver cobre a pausa de debug (C05)
    ReserveScheduleToClose = 90 * time.Second
    CandidateLimit       = 10
    GeoSearchCount       = 50
)

// Erros não retentáveis: tipo do ApplicationError = nome
const ( ErrTypeDriverTaken = "ErrDriverTaken"; ErrTypeFenceLost = "ErrFenceLost"; ErrTypeInvalidState = "ErrInvalidState" ) // C07
func NewErrDriverTaken(msg string) error // temporal.NewNonRetryableApplicationError(msg, ErrTypeDriverTaken, nil)
func NewErrFenceLost(msg string) error
func NewErrInvalidState(msg string) error
func IsDriverTaken(err error) bool       // errors.As(*temporal.ApplicationError) && Type()==ErrTypeDriverTaken
func IsFenceLost(err error) bool
func IsInvalidState(err error) bool
// Erros de domínio para uso dentro das activities antes de converter:
var ErrDriverTaken   = errors.New("ErrDriverTaken")
var ErrFenceLost     = errors.New("ErrFenceLost")
var ErrInvalidState  = errors.New("ErrInvalidState")
```

Os structs de workflow/activities **não** têm tags JSON (o contrato os define sem tags; o data converter do Temporal usa os nomes dos campos). Não adicione tags para não divergir entre chamador e worker.

### 5. `internal/platform/kafkax`

```go
// NewClient cria um *kgo.Client com defaults do contrato: SeedBrokers, RequiredAcks(AllISRAcks),
// ProducerLinger(5ms), ProducerBatchCompression(SnappyCompression()), idempotência (padrão do franz-go).
// opts extras são anexados (ex.: kgo.ConsumerGroup, kgo.ConsumeTopics, kgo.Balancers(kgo.CooperativeStickyBalancer())).
func NewClient(brokers []string, opts ...kgo.Opt) (*kgo.Client, error)

// SyncProduce produz todos os registros e espera ack de todos; devolve o primeiro erro.
func SyncProduce(ctx context.Context, cl *kgo.Client, recs ...*kgo.Record) error

// Ping para httpx.Check.
func Ping(ctx context.Context, cl *kgo.Client) error

// Headers
func SetHeader(r *kgo.Record, key, value string)   // substitui se já existir
func Header(r *kgo.Record, key string) (string, bool)
// Trace W3C: usa otel.GetTextMapPropagator() com um carrier sobre r.Headers.
func InjectTrace(ctx context.Context, r *kgo.Record)
func ExtractTrace(ctx context.Context, r *kgo.Record) context.Context
type RecordCarrier struct{ R *kgo.Record } // implementa propagation.TextMapCarrier

// Construtores de registro
func LocationRecord(ctx context.Context, it events.LocationItem) (*kgo.Record, error)  // topic locations, key entity_id, traceparent
func RideEventRecord(ctx context.Context, env events.Envelope) (*kgo.Record, error)    // topic ride-events, key ride_id, headers event_id/type/traceparent
// ContextFromTraceparent cria um ctx a partir de um traceparent em texto (coluna outbox.traceparent, C13); "" devolve parent.
func ContextFromTraceparent(parent context.Context, traceparent string) context.Context
func DLQRecord(src *kgo.Record, cause error) *kgo.Record                                // topic ride-events.dlq, mesma key/valor, headers originais + error

// Dedup para consumidores de ride-events (kafka.md#regras)
type Deduper struct{ /* LRU de event_id + mapa ride_id -> última version */ }
func NewDeduper(size int) *Deduper  // size 10000 recomendado
// Seen devolve true se o evento deve ser IGNORADO (event_id já visto ou version <= última do ride).
// Caso contrário registra e devolve false. Seguro para uso concorrente.
func (d *Deduper) Seen(env events.Envelope) bool
```

O LRU pode ser implementado com `container/list` (sem dependência nova). O mapa `ride_id → version` também deve ter limite (descarte LRU com o mesmo tamanho).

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

// Campos do hash trip:{ride_id}
const (
    TripDriverID = "driver_id"; TripPhase = "phase"; TripTargetLat = "target_lat"; TripTargetLng = "target_lng"
    TripLastSeq = "last_seq"; TripLastLat = "last_lat"; TripLastLng = "last_lng"; TripLastSimTsMs = "last_sim_ts_ms"
    TripDistM = "dist_m"; TripStartSimTsMs = "trip_start_sim_ts_ms"; TripHits = "hits"
    TripArrivedAcked = "arrived_acked"; TripCompleteAcked = "complete_acked"
)

// Nomes de scripts = nome do arquivo sem .lua
const (
    ScriptReleaseLock       = "release_lock"
    ScriptApplyTripPosition = "apply_trip_position" // arquivo entregue pela B03
)

func NewClient(addr string) (valkey.Client, error) // valkey.NewClient(valkey.ClientOption{InitAddress: []string{addr}, DisableCache: true})
func Ping(ctx context.Context, c valkey.Client) error

//go:embed scripts/*.lua
var scriptFS embed.FS

type Scripts struct{ /* map[string]*valkey.Lua */ }

// LoadScripts lê todos os scripts/*.lua embutidos, cria valkey.NewLuaScript para cada um
// e faz SCRIPT LOAD no servidor (aquecimento). Falha de SCRIPT LOAD não é fatal (EVALSHA faz fallback).
func LoadScripts(ctx context.Context, c valkey.Client) (*Scripts, error)
func (s *Scripts) Has(name string) bool
// Exec roda por EVALSHA com fallback automático para EVAL em NOSCRIPT (valkey.Lua.Exec faz isso).
// Script inexistente → ErrScriptNotFound.
func (s *Scripts) Exec(ctx context.Context, c valkey.Client, name string, keys, args []string) valkey.ValkeyResult
var ErrScriptNotFound = errors.New("valkeyx: script not found")
func Names() []string // nomes embutidos, ordenados

// Helpers de lock (valkey.md#aquisição-do-lock)
// AcquireDriverLock: SET NX PX; se nil, GET; mesmo rideID → PEXPIRE e true; outro → false.
func AcquireDriverLock(ctx context.Context, c valkey.Client, driverID int, rideID string, ttl time.Duration) (bool, error)
// ReleaseDriverLock: release_lock.lua; devolve true se apagou.
func (s *Scripts) ReleaseDriverLock(ctx context.Context, c valkey.Client, driverID int, rideID string) (bool, error)
```

`scripts/release_lock.lua` com o conteúdo exato de `valkey.md`. **Mecanismo de extensão para a B03:** o `//go:embed scripts/*.lua` pega qualquer arquivo novo da pasta; a B03 só adiciona `scripts/apply_trip_position.lua` e passa a chamar `s.Exec(ctx, c, valkeyx.ScriptApplyTripPosition, ...)`. Nada nesta tarefa pode listar arquivos à mão.

### 7. `internal/platform/pgx`

Pacote com nome `pgx` (igual ao diretório). Quem importar junto com `github.com/jackc/pgx/v5` usa alias: `rmpg "ridematching/internal/platform/pgx"`.

```go
// NewPool: pgxpool.ParseConfig(dsn), MaxConns 10 (sobrescrevível por opts), tracer OTel opcional, Ping inicial
// com retry até ctx (backoff 500 ms) para tolerar Postgres subindo.
func NewPool(ctx context.Context, dsn string, opts ...Option) (*pgxpool.Pool, error)
type Option func(*pgxpool.Config)
func WithMaxConns(n int32) Option

// WithTx abre transação (ReadCommitted), chama fn, faz commit; rollback em erro ou panic (repanica).
func WithTx(ctx context.Context, pool *pgxpool.Pool, fn func(tx pgx.Tx) error) error
func Ping(ctx context.Context, pool *pgxpool.Pool) error
```

### 8. `internal/platform/outbox`

```go
// Insert grava o envelope na tabela outbox (database.md) dentro de tx.
// INSERT INTO outbox (event_id, ride_id, type, version, payload, traceparent) VALUES (...)
// ON CONFLICT (event_id) DO NOTHING. payload = env.Payload.
// created_at fica com o DEFAULT now() do Postgres: é ele que vira occurred_at do envelope
// publicado pelo Relay (C13); env.OccurredAt é ignorado. Devolve o created_at gravado.
// traceparent = contexto W3C do span ativo em ctx (otel.GetTextMapPropagator()); NULL sem span válido.
func Insert(ctx context.Context, tx pgx.Tx, env events.Envelope) (createdAt time.Time, err error)

// BumpVersion: UPDATE rides SET version = version + 1, updated_at = now() WHERE id = $1 RETURNING version.
// Sem linha → ErrRideNotFound.
func BumpVersion(ctx context.Context, tx pgx.Tx, rideID string) (int, error)
var ErrRideNotFound = errors.New("outbox: ride not found")

// Emit = BumpVersion + NewEnvelope(uuid.NewString(), rideID, version, now.UTC(), p) + Insert.
// Atalho usado pelas activities; devolve o envelope gravado, com OccurredAt = created_at devolvido por Insert.
func Emit(ctx context.Context, tx pgx.Tx, rideID string, now time.Time, p events.Payload) (events.Envelope, error)
```

Observação: `CreateRide` cria a corrida já com `version=1` (temporal.md); ela **não** usa `BumpVersion`, e sim `NewEnvelope(..., version=1, ...)` + `Insert`. Documente isso no `doc.go`.

### 9. `internal/platform/temporalx`

```go
// Dial conecta ao Temporal com:
//  - HostPort = cfg.TemporalAddr, Namespace = cfg.TemporalNamespace
//  - Logger = log.NewStructuredLogger(logger) (go.temporal.io/sdk/log)
//  - Interceptors = opentelemetry.NewTracingInterceptor (go.temporal.io/sdk/contrib/opentelemetry)
//  - MetricsHandler = opentelemetry.NewMetricsHandler com otel.GetMeterProvider()
// Tenta de novo até ctx expirar (Temporal pode subir depois do serviço).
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
    jwt.RegisteredClaims // só exp e iat são usados
}

// Issue: HS256. role=driver exige id>0 em DriverID; passenger idem em PassengerID; ops ignora id.
func Issue(secret []byte, role Role, id int, now time.Time, ttl time.Duration) (string, error)
// Verify: só aceita HS256 (jwt.WithValidMethods), exige exp, valida role conhecida.
func Verify(secret []byte, token string, now time.Time) (*Claims, error)
var ErrInvalidToken = errors.New("devauth: invalid token")

// Middleware HTTP: lê "Authorization: Bearer <jwt>", verifica, põe Claims no contexto.
// Sem token ou inválido → 401 {"error":"unauthorized"}.
func Middleware(secret []byte, next http.Handler) http.Handler
func ClaimsFrom(ctx context.Context) (*Claims, bool)
```

## Métricas e logs

Esta tarefa não define métricas de negócio. Opcional, mas se fizer, use estes nomes (label `service` vem do `Registerer` do `httpx`):

- `rm_kafka_produce_duration_seconds` (histogram, label `topic`) em `SyncProduce` quando receber um `prometheus.Registerer` via opção.

Logs: nenhum pacote aqui loga por conta própria, exceto `temporalx` (via logger recebido) e `pgx.NewPool` (retry em `debug`).

## Critérios de aceite

- [ ] `make lint` e `make test` passam; `go.mod` continua com `go 1.23`.
- [ ] `events`: para **cada** um dos 13 tipos (inclui `RideModeChanged`) existe um arquivo `internal/contracts/events/testdata/<Type>.json` com um envelope completo (campos de `events.md`, valores realistas do Rio, `offer_id` no formato `<ride_id>:<seq>` e `DriverOffered` com `seq`); o teste decodifica com `json.Unmarshal` em `Envelope`, chama `DecodePayload`, re-serializa e compara com `assert.JSONEq`. Também `LocationItem.json` (exemplo de `events.md` com UUID real) e `LocationItem_no_ride.json` (sem `ride_id`/`phase`, que **não** podem aparecer na saída).
- [ ] `events`: teste que garante que `RideCancelled{DriverID: nil}` serializa **sem** a chave `driver_id` (C12) e nenhum JSON de saída contém `null`.
- [ ] `events`: testes de tabela de `Validate` cobrindo cada um dos 8 códigos de `events.md` (C18) e um item válido; `ParseEntityID`/`OfferID`/`ParseOfferID` com casos inválidos (`OfferID("r", 3) == "r:3"`).
- [ ] `api`: round-trip JSON de `RideView` (sem `driver_id`/`dist_m`/`fare_cents` quando nil: chaves ausentes), `Snapshot`, `LocationBatchResponse` (rejeitados vazio = `[]`), `PositionsMessage` (com `removed`, vazio = `[]`), `SimConfig` e `SimConfig.Apply` de patch parcial; constantes `batch_too_large`, `body_too_large`, `invalid_query`, `dependency_unavailable` existem.
- [ ] `ride`: `UpdateSetMode`, `UpdateIDSetMode("r", 2) == "r:mode:2"`, `ActSetMode`, `SubExpiring`, `Hold.Seq`, `ReserveDriverInput.{Seq,DistanceM}`, `Timing.RoundBackoff` existem; `RideState` não tem `Version`; `IsInvalidState(NewErrInvalidState("x"))` verdadeiro e o erro é não retentável.
- [ ] `ride`: `Fare` com casos (0 m/0 s = 500; 5 000 m/600 s = 500+1250+400 = 2150; arredondamento 1 234 m/61 s = 500+309+41 = 850); `RadiusForRound` (rodada 1 → 1000, rodada 9 → 8000); `IsDriverTaken(NewErrDriverTaken("x"))` verdadeiro e `IsFenceLost` falso para ele; `WorkflowID`/UpdateIDs.
- [ ] `geo`: Haversine Centro→Copacabana ≈ 7 530 m (±1%) e distância zero; `Bearing` norte=0 e leste≈90; `Lerp` t=0/0.5/1 e clamp; `InBBox` nas bordas; `Offset` seguido de `Haversine` devolve a distância (±0,5 m); todos os `Hotspots` dentro de `RioBBox`.
- [ ] `kafkax`: unidade para headers, `InjectTrace`/`ExtractTrace` (round-trip de span context), `RideEventRecord` (key, headers `event_id`/`type`), `DLQRecord` (header `error`), `Deduper` (event_id repetido, version menor, evicção LRU). Integração (`//go:build integration`, Redpanda `v24.2.7` via testcontainers): criar tópico, `SyncProduce` 100 registros, consumir e conferir.
- [ ] `valkeyx`: unidade para nomes de chave (inclui `debug:pause_until_ms`) e `Names()` contendo `release_lock`. Integração (`valkey/valkey:8.0`): `LoadScripts`; `AcquireDriverLock` (mesmo ride renova, outro ride nega); `ReleaseDriverLock` só apaga do dono; `Exec` após `SCRIPT FLUSH` ainda funciona (fallback EVAL); `Exec` de nome inexistente → `ErrScriptNotFound`.
- [ ] `pgx`/`outbox` integração (`postgres:16`): criar `rides` e `outbox` conforme `database.md` no teste; `WithTx` faz rollback em erro; `Emit` incrementa `version` e grava a linha com `payload` JSONB igual a `env.Payload`, `traceparent` preenchido quando o ctx tem span válido (NULL sem span) e `created_at` do Postgres devolvido como `OccurredAt`; `Insert` repetido do mesmo `event_id` não duplica.
- [ ] `devauth`: emitir/verificar os três papéis; token expirado, assinatura errada e `alg: none` rejeitados; `Middleware` 401 sem header e põe claims no ctx com header válido.
- [ ] `temporalx`: teste de unidade que `Dial` com ctx curto contra endereço inalcançável retorna erro (sem pendurar).
- [ ] Nenhum ciclo de import (`go vet ./...` passa) e o grafo segue a seção "Grafo de dependências".

## Como testar

```bash
make lint
make test
go test -tags=integration ./internal/platform/... -count=1 -v   # requer Docker
go test ./internal/contracts/... ./internal/geo/... -v
```

## Armadilhas

- **Tags JSON nos structs de Temporal.** Não coloque: o Ride API e o worker precisam serializar igual; mudar só um lado quebra Updates silenciosamente.
- **`null` em JSON**: o contrato proíbe (C12). Todo campo opcional (ponteiro ou string vazia) leva `omitempty`; slices obrigatórias (`items`, `removed`, `rejected`) saem `[]`.
- **`time.Time` em JSON**: `OccurredAt`/`ExpiresAt` devem sair em UTC. Use `.UTC().Truncate(time.Millisecond)` ao construir; o teste de round-trip compara strings exatas.
- **`json.RawMessage` e JSONB**: o Postgres reordena chaves e remove espaços do `jsonb`. Ao comparar no teste de outbox, use `JSONEq`, não igualdade de bytes.
- **`go:embed` com glob sem arquivos** falha na compilação; `release_lock.lua` garante ao menos um. Não use `scripts/*` (pegaria arquivos não-Lua).
- **valkey-go `DisableCache`**: client-side caching exige RESP3/tracking; deixe desligado para não confundir leituras de `trip:*`.
- **Pacote `pgx` homônimo**: sempre alias no import (`rmpg`); explique no `doc.go`.
- **Testcontainers no Windows/WSL**: Ryuk pode falhar; documente `TESTCONTAINERS_RYUK_DISABLED=true` como alternativa, sem deixar no código.
- **`go.temporal.io/sdk/contrib/opentelemetry`** é um módulo separado; pinar versão compatível com o SDK e com Go 1.23.
- **Versões que exigem Go ≥ 1.24** (testcontainers-go, otel recentes): fixe versões anteriores em vez de subir a diretiva `go`.

## Notas do implementador

