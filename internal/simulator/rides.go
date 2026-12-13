package simulator

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/valkey-io/valkey-go"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"ridematching/internal/contracts/events"
	"ridematching/internal/geo"
	"ridematching/internal/platform/kafkax"
)

const (
	// terminalRideTTL keeps a finished ride in the map long enough to discard
	// delayed events by version (B12 §2).
	terminalRideTTL = 10 * time.Minute
	// recoveryTimeout bounds each blocking recovery step (B12 §6).
	recoveryTimeout = 30 * time.Second
	// consumerRetry is the interval between attempts to reach ride-events.
	consumerRetry = 10 * time.Second
	// requestTimeout is the HTTP timeout of token/snapshot recovery.
	requestTimeout = 5 * time.Second
	// eventQueueSize is the bounded hand-off queue of the Kafka goroutine.
	eventQueueSize = 10000
	// dedupeSize is the event_id LRU size required by kafka.md.
	dedupeSize = 10000
	// maxDriverScan/maxPassengerScan mirror the SIM_DRIVERS/SIM_PASSENGERS
	// bounds of config.md, used when no explicit owned ids were configured.
	maxDriverScan    = 2000
	maxPassengerScan = 1000
)

// RideFollowerDeps are the collaborators of the real RideTracker. Metrics is
// optional: when nil, the B12 series are registered on the default registry.
type RideFollowerDeps struct {
	Kafka   *kgo.Client
	Valkey  valkey.Client
	RideAPI string
	HTTP    *http.Client
	Clock   Clock
	Logger  *slog.Logger
	Metrics *RideMetrics
	Schema  *kafkax.Registry // optional: validates ride-events after decode
}

// trackedRide is the simulator-side state of a ride (B12 §2). rides is only
// touched on the engine goroutine.
type trackedRide struct {
	RideID      string
	Version     int
	DriverID    int // 0 if unknown
	PassengerID int // 0 until TripStarted
	Pickup      geo.LatLng
	Dest        geo.LatLng
	Phase       string // "pickup", "trip" or "" (terminal)
	Terminal    bool
	TerminalAt  time.Time
	DriverLocal bool
	PassLocal   bool
}

// RideFollower implements RideTracker: it consumes ride-events, follows the
// rides of its own shard and recovers positions/rides on restart.
type RideFollower struct {
	deps    RideFollowerDeps
	clock   Clock
	log     *slog.Logger
	metrics *RideMetrics

	rides   map[string]*trackedRide
	queue   chan events.Envelope
	dedupe  *eventIDLRU
	remotes *remoteCarPositions

	// driverIDs/passengerIDs are this pod's entities, used by recovery.
	driverIDs    []int
	passengerIDs []int

	consumerMu sync.Mutex
	consuming  bool
}

var _ RideTracker = (*RideFollower)(nil)

// NewRideFollower builds a follower from explicit dependencies.
func NewRideFollower(deps RideFollowerDeps) *RideFollower {
	if deps.Clock == nil {
		deps.Clock = RealClock{}
	}
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	if deps.HTTP == nil {
		deps.HTTP = &http.Client{Timeout: requestTimeout, Transport: otelhttp.NewTransport(http.DefaultTransport)}
	}
	m := deps.Metrics
	if m == nil {
		m = newRideMetrics(prometheus.DefaultRegisterer)
	}
	return &RideFollower{
		deps:    deps,
		clock:   deps.Clock,
		log:     deps.Logger,
		metrics: m,
		rides:   make(map[string]*trackedRide),
		queue:   make(chan events.Envelope, eventQueueSize),
		dedupe:  newEventIDLRU(dedupeSize),
		remotes: newRemoteCarPositions(),
	}
}

// NewRideFollowerFromConfig builds the Kafka client (producer for the DLQ,
// direct consumer for ride-events) and the instrumented HTTP client used on
// the marked line of cmd/simulator/main.go. It never fails: a construction
// error is logged and the returned tracker only records, retrying Kafka in
// Start.
func NewRideFollowerFromConfig(ctx context.Context, cfg Config, vk valkey.Client, clock Clock, schema *kafkax.Registry, log *slog.Logger) RideTracker {
	if clock == nil {
		clock = RealClock{}
	}
	if log == nil {
		log = slog.Default()
	}
	kafka, err := kafkax.NewClient(cfg.KafkaBrokers)
	if err != nil {
		log.Warn("ride follower: kafka client unavailable", "err", err)
	}
	f := NewRideFollower(RideFollowerDeps{
		Kafka:   kafka,
		Valkey:  vk,
		RideAPI: cfg.RideAPIURL,
		HTTP:    &http.Client{Timeout: requestTimeout, Transport: otelhttp.NewTransport(http.DefaultTransport)},
		Clock:   clock,
		Logger:  log,
		Schema:  schema,
	})
	f.driverIDs = OwnedIDs(cfg.Drivers, cfg.Replicas, cfg.Ordinal)
	f.passengerIDs = OwnedIDs(cfg.Passengers, cfg.Replicas, cfg.Ordinal)
	_ = ctx // the connection itself is retried in Start
	return f
}

// Start pins the ride-events offsets before fetching the snapshot, recovers
// positions and active rides, and starts the remote-car lookup loop. Every
// failure is non-fatal. It runs on the engine goroutine.
func (f *RideFollower) Start(ctx context.Context, w WorldControl) error {
	started := f.clock.Now()

	err := f.startConsumer(ctx)
	if err != nil {
		f.log.Warn("ride-events consumer unavailable at boot", "err", err)
		go f.retryConsumer(ctx)
	}

	if len(f.driverIDs) == 0 && len(f.passengerIDs) == 0 {
		f.driverIDs = ownedIDsFromWorld(w, true, maxDriverScan)
		f.passengerIDs = ownedIDsFromWorld(w, false, maxPassengerScan)
	}
	f.recoverPositions(ctx, w)

	token, ok := f.fetchOpsToken(ctx)
	if ok {
		if snap, ok := f.fetchSnapshot(ctx, token); ok {
			f.applySnapshot(snap, w)
		}
	}

	go f.followRemoteLoop(ctx)

	seconds := f.clock.Now().Sub(started).Seconds()
	if seconds < 0 {
		seconds = 0
	}
	f.metrics.RecoverySeconds.Set(seconds)
	f.log.Info("ride follower ready", "recovery_seconds", seconds, "rides_tracked", len(f.rides))
	return nil
}

// BeforeTick drops expired terminal rides, applies the queued events and
// publishes the tracked-ride gauges. It runs on the engine goroutine.
func (f *RideFollower) BeforeTick(_ int64, w WorldControl) {
	now := f.clock.Now()
	for id, r := range f.rides {
		if r.Terminal && now.Sub(r.TerminalAt) >= terminalRideTTL {
			delete(f.rides, id)
		}
	}
	for {
		select {
		case env := <-f.queue:
			f.applyEnvelope(env, w)
		default:
			f.publishTracked()
			return
		}
	}
}

// AfterMove makes each local passenger of a trip follow its car. It runs on
// the engine goroutine, after cars moved and before the batch is assembled.
func (f *RideFollower) AfterMove(_ int64, w WorldControl) {
	remote := make([]int, 0)
	for _, r := range f.rides {
		if r.Terminal || r.Phase != string(events.PhaseTrip) || !r.PassLocal ||
			r.PassengerID == 0 || !w.OwnsPassenger(r.PassengerID) {
			continue
		}
		pos, ok := geo.LatLng{}, false
		if r.DriverLocal && r.DriverID > 0 && w.OwnsDriver(r.DriverID) {
			if d, exists := w.Driver(r.DriverID); exists && d.HasPos {
				pos, ok = d.Pos, true
			}
		}
		if !ok {
			pos, ok = f.remotes.get(r.DriverID)
		}
		if !ok {
			// No car position yet: keep the passenger where it is, but stamp it.
			if p, exists := w.Passenger(r.PassengerID); exists && p.HasPos {
				pos, ok = p.Pos, true
			}
		}
		if ok {
			w.FollowPassenger(r.PassengerID, r.RideID, pos)
		}
		if !r.DriverLocal && r.DriverID > 0 {
			remote = append(remote, r.DriverID)
		}
	}
	f.remotes.setIDs(remote)
}

func (f *RideFollower) publishTracked() {
	var pickup, trip float64
	for _, r := range f.rides {
		if r.Terminal {
			continue
		}
		switch r.Phase {
		case string(events.PhasePickup):
			pickup++
		case string(events.PhaseTrip):
			trip++
		}
	}
	f.metrics.RidesTracked.WithLabelValues(string(events.PhasePickup)).Set(pickup)
	f.metrics.RidesTracked.WithLabelValues(string(events.PhaseTrip)).Set(trip)
}

func (f *RideFollower) countEvent(t events.EventType, result string) {
	f.metrics.RideEvents.WithLabelValues(string(t), result).Inc()
}

func (f *RideFollower) ensureRide(id string) *trackedRide {
	r := f.rides[id]
	if r == nil {
		r = &trackedRide{RideID: id}
		f.rides[id] = r
	}
	return r
}

// applyEnvelope applies one event on the engine goroutine (B12 §4).
func (f *RideFollower) applyEnvelope(env events.Envelope, w WorldControl) {
	ride := f.rides[env.RideID]
	if ride != nil && env.Version <= ride.Version {
		f.countEvent(env.Type, "stale")
		return
	}
	payload, err := events.DecodePayload(env)
	if err != nil {
		f.log.Warn("ride event payload failed", "ride_id", env.RideID,
			"type", string(env.Type), "version", env.Version, "err", err)
		f.countEvent(events.EventType("unknown"), "bad_message")
		return
	}

	driverID, passengerID := eventEntities(env.Type, payload)
	owned := ride != nil && (ride.DriverLocal || ride.PassLocal)
	if !owned {
		owned = (driverID > 0 && w.OwnsDriver(driverID)) ||
			(passengerID > 0 && w.OwnsPassenger(passengerID))
	}
	if !owned {
		f.countEvent(env.Type, "not_owned")
		return
	}

	switch env.Type {
	case events.TypeDriverAssigned:
		p := payload.(*events.DriverAssigned)
		if !w.OwnsDriver(p.DriverID) {
			f.countEvent(env.Type, "not_owned")
			return
		}
		ride = f.ensureRide(env.RideID)
		f.checkConflict(p.DriverID, env.RideID, w)
		ride.DriverID, ride.DriverLocal = p.DriverID, true
		ride.Pickup, ride.Dest = p.Pickup, p.Dest
		ride.Phase = string(events.PhasePickup)
		ride.Terminal, ride.TerminalAt = false, time.Time{}
		w.DriveTo(p.DriverID, env.RideID, string(events.PhasePickup), p.Pickup)
		f.log.Info("ride assigned: driving to pickup", "ride_id", env.RideID,
			"driver_id", p.DriverID, "type", string(env.Type), "version", env.Version)
		f.countEvent(env.Type, "applied")

	case events.TypeDriverArrived:
		// The car is already parked at the pickup; only the version advances.
		f.log.Debug("ride event applied", "ride_id", env.RideID, "driver_id", driverID,
			"type", string(env.Type), "version", env.Version)
		f.countEvent(env.Type, "applied")

	case events.TypeTripStarted:
		p := payload.(*events.TripStarted)
		if !w.OwnsDriver(p.DriverID) && !w.OwnsPassenger(p.PassengerID) {
			f.countEvent(env.Type, "not_owned")
			return
		}
		ride = f.ensureRide(env.RideID)
		ride.DriverID, ride.DriverLocal = p.DriverID, w.OwnsDriver(p.DriverID)
		ride.PassengerID, ride.PassLocal = p.PassengerID, w.OwnsPassenger(p.PassengerID)
		ride.Dest = p.Dest
		ride.Phase = string(events.PhaseTrip)
		ride.Terminal, ride.TerminalAt = false, time.Time{}
		if ride.DriverLocal && ride.DriverID > 0 {
			w.DriveTo(ride.DriverID, env.RideID, string(events.PhaseTrip), p.Dest)
		}
		f.log.Info("ride trip started", "ride_id", env.RideID,
			"driver_id", p.DriverID, "passenger_id", p.PassengerID,
			"type", string(env.Type), "version", env.Version)
		f.countEvent(env.Type, "applied")

	case events.TypeTripCompleted, events.TypeRideCancelled, events.TypePassengerNoShow:
		if ride == nil {
			f.countEvent(env.Type, "ignored_type")
			return
		}
		f.releaseRide(ride, env.RideID, driverID, env.Type, w)
		f.countEvent(env.Type, "applied")

	default:
		// RideCreated, offers, mode changes, payment: only the version matters.
		f.log.Debug("ride event ignored", "ride_id", env.RideID, "driver_id", driverID,
			"type", string(env.Type), "version", env.Version)
		f.countEvent(env.Type, "ignored_type")
	}

	if ride != nil {
		ride.Version = env.Version
	}
}

// releaseRide frees the car and (on completion/cancellation) the passenger.
// A delayed event can never release a car that now belongs to another ride.
func (f *RideFollower) releaseRide(r *trackedRide, rideID string, eventDriverID int, t events.EventType, w WorldControl) {
	if r.DriverLocal && r.DriverID > 0 && eventDriverID == r.DriverID {
		if d, ok := w.Driver(r.DriverID); ok && d.RideID == rideID {
			w.ReleaseDriver(r.DriverID)
			f.log.Info("ride car released", "ride_id", rideID, "driver_id", r.DriverID,
				"type", string(t))
		}
	}
	if r.PassLocal && r.PassengerID > 0 && t != events.TypePassengerNoShow {
		at := r.Dest
		if d, ok := w.Driver(r.DriverID); ok && d.HasPos {
			at = d.Pos
		} else if p, ok := w.Passenger(r.PassengerID); ok && p.HasPos {
			at = p.Pos
		}
		w.ReleasePassenger(r.PassengerID, at)
		f.log.Info("ride passenger released", "ride_id", rideID,
			"passenger_id", r.PassengerID, "type", string(t))
	}
	r.Phase = ""
	r.Terminal = true
	r.TerminalAt = f.clock.Now()
}

// checkConflict records a DriverAssigned for a car already on another active
// ride: Postgres is the source of truth, but a double match must be visible.
func (f *RideFollower) checkConflict(driverID int, rideID string, w WorldControl) {
	d, ok := w.Driver(driverID)
	if !ok || d.RideID == "" || d.RideID == rideID {
		return
	}
	if other := f.rides[d.RideID]; other != nil && other.Terminal {
		return
	}
	f.metrics.Conflicts.Inc()
	f.log.Warn("driver assigned while still on another ride", "driver_id", driverID,
		"ride_id", rideID, "previous_ride_id", d.RideID)
}

// eventEntities extracts the ids carried by a payload for the ownership test.
func eventEntities(t events.EventType, p events.Payload) (driverID, passengerID int) {
	switch v := p.(type) {
	case *events.RideCreated:
		passengerID = v.PassengerID
	case *events.DriverOffered:
		driverID = v.DriverID
	case *events.OfferExpired:
		driverID = v.DriverID
	case *events.OfferRejected:
		driverID = v.DriverID
	case *events.DriverAssigned:
		driverID = v.DriverID
	case *events.DriverArrived:
		driverID = v.DriverID
	case *events.TripStarted:
		driverID, passengerID = v.DriverID, v.PassengerID
	case *events.TripCompleted:
		driverID = v.DriverID
	case *events.RideCancelled:
		if v.DriverID != nil {
			driverID = *v.DriverID
		}
	case *events.PassengerNoShow:
		driverID = v.DriverID
	}
	return
}

// ownedIDsFromWorld derives this pod's ids when no Config was supplied.
func ownedIDsFromWorld(w WorldControl, driver bool, max int) []int {
	ids := make([]int, 0, max/4)
	for id := 1; id <= max; id++ {
		if (driver && w.OwnsDriver(id)) || (!driver && w.OwnsPassenger(id)) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return ids
}
