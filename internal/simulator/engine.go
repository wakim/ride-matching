package simulator

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync/atomic"
	"time"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/events"
	"ridematching/internal/geo"
)

// Deps are the collaborators of the engine.
type Deps struct {
	Router  Router
	Planner *Planner
	Ingest  *IngestClient
	Metrics *Metrics
	Log     *slog.Logger
	Clock   Clock
	Rand    *rand.Rand
}

// Engine owns the simulated world and runs the tick loop. The world is only
// touched by the engine goroutine: other goroutines communicate through the
// planner/spawner channels or through atomics.
type Engine struct {
	cfg     Config
	deps    Deps
	tracker RideTracker
	world   *World
	seq     *Sequencer
	spawner *Spawner

	current    atomic.Pointer[api.SimConfig]
	ticks      atomic.Int64
	lastTickMs atomic.Int64
	drivers    atomic.Int64
	passengers atomic.Int64
	onTrip     atomic.Int64

	lastSimNow int64
	simClock   *SegmentClock
}

// NewEngine creates an engine with an empty world and the default SimConfig.
// tracker may be nil (NoopTracker).
func NewEngine(cfg Config, deps Deps, tracker RideTracker) *Engine {
	if deps.Clock == nil {
		deps.Clock = RealClock{}
	}
	if deps.Rand == nil {
		deps.Rand = rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 0x9e3779b97f4a7c15))
	}
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	if tracker == nil {
		tracker = NoopTracker{}
	}
	e := &Engine{
		cfg:      cfg,
		deps:     deps,
		tracker:  tracker,
		world:    NewWorld(cfg.Drivers, cfg.Passengers),
		seq:      NewSequencer(deps.Clock.Now().UnixMilli()),
		spawner:  NewSpawner(deps.Router, osrmMaxConcurrent, 2*(cfg.Drivers+cfg.Passengers)+1),
		simClock: NewSegmentClock(cfg.SimEpochMS, cfg.TimeWarp),
	}
	def := DefaultSimConfig(cfg)
	e.current.Store(&def)
	return e
}

// Start starts the planner and spawner, calls tracker.Start (a failure is
// logged but never stops the simulator) and performs the initial spawn.
func (e *Engine) Start(ctx context.Context) error {
	e.spawner.Start(ctx)
	if e.deps.Planner != nil {
		e.deps.Planner.Start(ctx)
	}
	if err := e.tracker.Start(ctx, e); err != nil {
		e.deps.Log.Warn("ride tracker start failed, using the default spawn", "err", err)
	}
	e.applyLimits(e.Config())
	return e.spawnAll(ctx)
}

// Run executes one tick every SIM_TICK_MS until ctx is canceled. A tick that
// overruns the interval increments rm_sim_tick_overruns_total.
func (e *Engine) Run(ctx context.Context) error {
	interval := time.Duration(e.cfg.TickMS) * time.Millisecond
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		start := time.Now()
		e.tick(ctx)
		if time.Since(start) > interval && e.deps.Metrics != nil {
			e.deps.Metrics.TickOverruns.Inc()
		}
		if ctx.Err() != nil {
			return nil
		}
	}
}

// tick is one iteration of the loop, in the order of task B11 §11.
func (e *Engine) tick(ctx context.Context) {
	start := time.Now()
	realNowMs := e.deps.Clock.Now().UnixMilli()
	cfg := *e.current.Load()
	// Re-anchor with the old warp before switching (C34): sim_ts_ms must
	// never go backwards, or the Processor discards every reading until
	// the clock catches up.
	e.simClock.SetWarp(realNowMs, cfg.TimeWarp)
	simNow := e.simClock.Now(realNowMs)

	e.applySpawnResults()
	e.applyLimits(cfg)
	e.drainRoutes(realNowMs)

	if cfg.Paused {
		e.lastSimNow = simNow
		if e.deps.Metrics != nil {
			e.deps.Metrics.Paused.Set(1)
		}
		e.finishTick(start)
		return
	}
	if e.deps.Metrics != nil {
		e.deps.Metrics.Paused.Set(0)
	}

	dt := e.simDt(simNow)
	e.lastSimNow = simNow

	e.tracker.BeforeTick(simNow, e)
	e.moveDrivers(dt, cfg, simNow)
	e.tracker.AfterMove(simNow, e)
	e.applyFollows()
	e.ensureRoutes(realNowMs)

	items := e.assembleBatch(cfg, simNow, realNowMs)
	if len(items) > 0 && e.deps.Ingest != nil {
		sendCtx, cancel := withShutdownGrace(ctx, 5*time.Second)
		err := e.deps.Ingest.Send(sendCtx, items)
		cancel()
		if err != nil && !errors.Is(err, context.Canceled) {
			e.deps.Log.Warn("ingest send failed", "err", err)
		}
	}
	e.finishTick(start)
}

// simDt returns the simulated seconds since the previous tick, capped at
// 3 x SIM_TICK_MS x warp (the current TIME_WARP) to avoid teleporting after an
// outage. The first tick after boot or after unpausing uses the nominal value.
func (e *Engine) simDt(simNow int64) float64 {
	nominal := float64(e.cfg.TickMS) * float64(e.simClock.Warp()) / 1000
	if e.lastSimNow == 0 {
		return nominal
	}
	dt := float64(simNow-e.lastSimNow) / 1000
	if dt <= 0 || dt > 3*nominal {
		return nominal
	}
	return dt
}

func (e *Engine) moveDrivers(dt float64, cfg api.SimConfig, simNowMs int64) {
	if dt <= 0 {
		return
	}
	for id := 1; id <= e.cfg.Drivers; id++ {
		d := &e.world.Drivers[id]
		if !d.Active || !d.HasPos {
			continue
		}
		MoveDriver(d, dt, cfg, e.deps.Rand, simNowMs)
	}
}

func (e *Engine) applyFollows() {
	for id := 1; id <= e.cfg.Passengers; id++ {
		p := &e.world.Passengers[id]
		if p.Follow != nil {
			p.Pos = *p.Follow
			p.HasPos = true
			p.Follow = nil
		}
	}
}

func (e *Engine) drainRoutes(realNowMs int64) {
	if e.deps.Planner == nil {
		return
	}
	for _, res := range e.deps.Planner.Drain() {
		d, ok := e.world.Driver(res.DriverID)
		if !ok || res.Gen != d.Gen {
			continue
		}
		if res.Err != nil {
			e.handleRouteError(d, res.Err, realNowMs)
			continue
		}
		d.Route = res.Route
		d.RouteD = 0
		d.SpeedFacAt = 0
		d.RouteAttempts = 0
		d.RouteRetryAt = 0
		if d.Goal.Kind == GoalTarget {
			d.State = ToTarget
		} else {
			d.State = Roaming
		}
	}
}

func (e *Engine) handleRouteError(d *Driver, err error, realNowMs int64) {
	if d.Goal.Kind == GoalTarget {
		d.RouteAttempts++
		e.deps.Log.Warn("route to ride target failed", "driver_id", d.ID, "ride_id", d.RideID,
			"attempt", d.RouteAttempts, "err", err)
		if d.RouteAttempts >= 3 {
			d.Route = StraightRoute(d.Pos, d.Goal.Target)
			d.RouteD = 0
			d.State = ToTarget
			return
		}
		d.RouteRetryAt = realNowMs + int64(2000<<(d.RouteAttempts-1)) // 2, 4, 8 s
		return
	}
	// Roaming: draw another destination on the next tick.
	d.Goal = Goal{Kind: GoalRoam, Dest: RandomRoamDest(e.deps.Rand, d.Pos)}
	d.RouteRetryAt = realNowMs + int64(e.cfg.TickMS)
}

// ensureRoutes requests a route for every active car waiting for one.
func (e *Engine) ensureRoutes(realNowMs int64) {
	for id := 1; id <= e.cfg.Drivers; id++ {
		d := &e.world.Drivers[id]
		if !d.Active || !d.HasPos || d.Route != nil {
			continue
		}
		if d.State == Parked || d.State == Stopped {
			continue
		}
		if d.RouteRetryAt > realNowMs {
			continue
		}
		d.State = WaitingRoute
		e.requestRoute(d)
	}
}

func (e *Engine) requestRoute(d *Driver) {
	if e.deps.Planner == nil {
		return
	}
	to := d.Goal.Target
	if d.Goal.Kind == GoalRoam {
		if d.Goal.Dest == (geo.LatLng{}) {
			d.Goal.Dest = RandomRoamDest(e.deps.Rand, d.Pos)
		}
		to = d.Goal.Dest
	}
	e.deps.Planner.Request(routeReq{DriverID: d.ID, Gen: d.Gen, From: d.Pos, To: to, Kind: d.Goal.Kind})
}

func (e *Engine) assembleBatch(cfg api.SimConfig, simNowMs, realNowMs int64) []events.LocationItem {
	items := make([]events.LocationItem, 0, e.cfg.Drivers+e.cfg.Passengers)
	for id := 1; id <= e.cfg.Drivers; id++ {
		d := &e.world.Drivers[id]
		if !d.Active || !d.HasPos {
			continue
		}
		seq := e.seq.Next(events.EntityID(events.KindDriver, id))
		d.LastSeq = seq
		items = append(items, assembleDriverItem(d, seq, simNowMs, realNowMs, cfg.GPSNoiseM, e.deps.Rand))
	}
	for id := 1; id <= e.cfg.Passengers; id++ {
		p := &e.world.Passengers[id]
		if !p.Active || !p.HasPos {
			continue
		}
		seq := e.seq.Next(events.EntityID(events.KindPassenger, id))
		p.LastSeq = seq
		items = append(items, assemblePassengerItem(p, seq, simNowMs, realNowMs))
	}
	return items
}

// applyLimits activates and deactivates entities when active_drivers or
// active_passengers change. Cars and passengers on a ride are kept until the
// tracker releases them.
func (e *Engine) applyLimits(cfg api.SimConfig) {
	for id := 1; id <= e.cfg.Drivers; id++ {
		d := &e.world.Drivers[id]
		if !Owns(id, e.cfg.Replicas, e.cfg.Ordinal) {
			d.Active = false
			continue
		}
		want := id <= cfg.ActiveDrivers
		switch {
		case want && !d.Active:
			d.Active = true
			if !d.HasPos {
				e.requestSpawn(events.KindDriver, id)
			}
		case want && !d.HasPos && !d.spawnPending:
			// A previous spawn was dropped (OSRM unavailable or the drawn
			// point was off-road): draw another point and try again.
			e.requestSpawn(events.KindDriver, id)
		case !want && d.Active:
			if d.RideID != "" {
				continue // stays active until ReleaseDriver
			}
			d.Active = false
			d.Route = nil
			d.RouteD = 0
			d.State = Roaming
			d.SpeedKmh = 0
		}
	}
	for id := 1; id <= e.cfg.Passengers; id++ {
		p := &e.world.Passengers[id]
		if !Owns(id, e.cfg.Replicas, e.cfg.Ordinal) {
			p.Active = false
			continue
		}
		want := id <= cfg.ActivePassengers
		switch {
		case want && !p.Active:
			p.Active = true
			if !p.HasPos {
				e.requestSpawn(events.KindPassenger, id)
			}
		case want && !p.HasPos && !p.spawnPending:
			// A previous spawn was dropped (OSRM unavailable or the drawn
			// point was off-road): draw another point and try again.
			e.requestSpawn(events.KindPassenger, id)
		case !want && p.Active:
			if p.RideID != "" {
				continue // a passenger in trip is not deactivated
			}
			p.Active = false
		}
	}
}

func (e *Engine) requestSpawn(kind events.EntityKind, id int) {
	p := RandomPointNearHotspot(e.deps.Rand)
	switch kind {
	case events.KindDriver:
		d := &e.world.Drivers[id]
		if d.spawnPending {
			return
		}
		if e.spawner.Request(kind, id, p) {
			d.spawnPending = true
		}
	case events.KindPassenger:
		pass := &e.world.Passengers[id]
		if pass.spawnPending {
			return
		}
		if e.spawner.Request(kind, id, p) {
			pass.spawnPending = true
		}
	}
}

func (e *Engine) applySpawnResults() {
	for _, res := range e.spawner.Drain() {
		e.applySpawn(res)
	}
}

func (e *Engine) applySpawn(res spawnRes) {
	switch res.Kind {
	case events.KindDriver:
		if d, ok := e.world.Driver(res.ID); ok {
			d.spawnPending = false
			if !res.OK {
				return
			}
			d.Pos = res.Pos
			d.HasPos = true
		}
	case events.KindPassenger:
		if p, ok := e.world.Passenger(res.ID); ok {
			p.spawnPending = false
			if !res.OK {
				return
			}
			p.Pos = res.Pos
			p.HasPos = true
		}
	}
}

func (e *Engine) spawnAll(ctx context.Context) error {
	pending := 0
	for id := 1; id <= e.cfg.Drivers; id++ {
		d := &e.world.Drivers[id]
		if d.spawnPending {
			pending++
		}
		if d.Active && !d.HasPos && !d.spawnPending &&
			e.spawner.Request(events.KindDriver, id, RandomPointNearHotspot(e.deps.Rand)) {
			d.spawnPending = true
			pending++
		}
	}
	for id := 1; id <= e.cfg.Passengers; id++ {
		p := &e.world.Passengers[id]
		if p.spawnPending {
			pending++
		}
		if p.Active && !p.HasPos && !p.spawnPending &&
			e.spawner.Request(events.KindPassenger, id, RandomPointNearHotspot(e.deps.Rand)) {
			p.spawnPending = true
			pending++
		}
	}
	for pending > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case res := <-e.spawner.Results():
			e.applySpawn(res)
			pending--
		}
	}
	return nil
}

func (e *Engine) finishTick(start time.Time) {
	e.ticks.Add(1)
	e.lastTickMs.Store(e.deps.Clock.Now().UnixMilli())
	var drivers, passengers, onTrip int
	for id := 1; id <= e.cfg.Drivers; id++ {
		d := &e.world.Drivers[id]
		if d.Active {
			drivers++
		}
		if d.RideID != "" {
			onTrip++
		}
	}
	for id := 1; id <= e.cfg.Passengers; id++ {
		if e.world.Passengers[id].Active {
			passengers++
		}
	}
	e.drivers.Store(int64(drivers))
	e.passengers.Store(int64(passengers))
	e.onTrip.Store(int64(onTrip))
	e.observeEntities()
	if e.deps.Metrics != nil {
		e.deps.Metrics.TickSeconds.Observe(time.Since(start).Seconds())
	}
}

func (e *Engine) observeEntities() {
	m := e.deps.Metrics
	if m == nil {
		return
	}
	driverStates := []string{"roaming", "waiting_route", "stopped", "pickup", "parked", "trip"}
	counts := make(map[string]int, len(driverStates))
	for id := 1; id <= e.cfg.Drivers; id++ {
		d := &e.world.Drivers[id]
		if !d.Active {
			continue
		}
		counts[driverStateLabel(d)]++
	}
	for _, s := range driverStates {
		m.Entities.WithLabelValues("driver", s).Set(float64(counts[s]))
	}
	passengerStates := []string{"idle", "trip"}
	counts = make(map[string]int, len(passengerStates))
	for id := 1; id <= e.cfg.Passengers; id++ {
		p := &e.world.Passengers[id]
		if !p.Active {
			continue
		}
		if p.Phase == string(events.PhaseTrip) {
			counts["trip"]++
		} else {
			counts["idle"]++
		}
	}
	for _, s := range passengerStates {
		m.Entities.WithLabelValues("passenger", s).Set(float64(counts[s]))
	}
}

func driverStateLabel(d *Driver) string {
	switch d.State {
	case Parked:
		return "parked"
	case WaitingRoute:
		return "waiting_route"
	case Stopped:
		return "stopped"
	case ToTarget:
		if d.Phase == string(events.PhaseTrip) {
			return "trip"
		}
		return "pickup"
	default:
		return "roaming"
	}
}

// Config returns the SimConfig in effect.
func (e *Engine) Config() api.SimConfig { return *e.current.Load() }

// ApplyConfig publishes a new SimConfig to the engine (from the poller or
// the control API).
func (e *Engine) ApplyConfig(cfg api.SimConfig) { e.current.Store(&cfg) }

// Stats returns the counters of this pod (http-api.md).
func (e *Engine) Stats() api.SimStats {
	pod := e.cfg.PodName
	if pod == "" {
		pod = "local"
	}
	return api.SimStats{
		Pod:        pod,
		Drivers:    int(e.drivers.Load()),
		Passengers: int(e.passengers.Load()),
		OnTrip:     int(e.onTrip.Load()),
		Ticks:      e.ticks.Load(),
		LastTickMs: e.lastTickMs.Load(),
	}
}

// OwnsDriver reports whether this pod owns the car id.
func (e *Engine) OwnsDriver(id int) bool {
	return id >= 1 && id <= e.cfg.Drivers && Owns(id, e.cfg.Replicas, e.cfg.Ordinal)
}

// OwnsPassenger reports whether this pod owns the passenger id.
func (e *Engine) OwnsPassenger(id int) bool {
	return id >= 1 && id <= e.cfg.Passengers && Owns(id, e.cfg.Replicas, e.cfg.Ordinal)
}

// Driver returns a copy of the readable fields of a car.
func (e *Engine) Driver(id int) (DriverView, bool) {
	d, ok := e.world.Driver(id)
	if !ok {
		return DriverView{}, false
	}
	return DriverView{
		ID: d.ID, Pos: d.Pos, HasPos: d.HasPos, Active: d.Active,
		RideID: d.RideID, Phase: d.Phase, State: d.State,
	}, true
}

// Passenger returns a copy of the readable fields of a passenger.
func (e *Engine) Passenger(id int) (PassengerView, bool) {
	p, ok := e.world.Passenger(id)
	if !ok {
		return PassengerView{}, false
	}
	return PassengerView{
		ID: p.ID, Pos: p.Pos, HasPos: p.HasPos, Active: p.Active,
		RideID: p.RideID, Phase: p.Phase,
	}, true
}

// PlaceDriver sets the position of a car without a route (recovery).
func (e *Engine) PlaceDriver(id int, p geo.LatLng) {
	d, ok := e.world.Driver(id)
	if !ok {
		return
	}
	d.Pos = p
	d.HasPos = true
	d.Route = nil
	d.RouteD = 0
	d.State = WaitingRoute
}

// PlacePassenger sets the position of a passenger (recovery).
func (e *Engine) PlacePassenger(id int, p geo.LatLng) {
	pass, ok := e.world.Passenger(id)
	if !ok {
		return
	}
	pass.Pos = p
	pass.HasPos = true
}

// DriveTo takes the car to a ride target (pickup or trip destination).
func (e *Engine) DriveTo(driverID int, rideID, phase string, target geo.LatLng) {
	d, ok := e.world.Driver(driverID)
	if !ok {
		return
	}
	d.RideID = rideID
	d.Phase = phase
	d.Goal = Goal{Kind: GoalTarget, Target: target, RideID: rideID, Phase: phase}
	d.Gen++
	d.Route = nil
	d.RouteD = 0
	d.RouteAttempts = 0
	d.RouteRetryAt = 0
	d.State = WaitingRoute
	d.SpeedKmh = 0
	if d.HasPos {
		e.requestRoute(d)
	}
}

// ReleaseDriver clears the ride stamp and resumes cruising.
func (e *Engine) ReleaseDriver(driverID int) {
	d, ok := e.world.Driver(driverID)
	if !ok {
		return
	}
	d.RideID = ""
	d.Phase = ""
	d.Gen++
	d.Route = nil
	d.RouteD = 0
	d.RouteAttempts = 0
	d.RouteRetryAt = 0
	d.Goal = Goal{Kind: GoalRoam}
	d.State = WaitingRoute
	d.SpeedKmh = 0
	if cfg := e.Config(); driverID > cfg.ActiveDrivers {
		d.Active = false
	}
}

// FollowPassenger stamps the passenger and makes it copy pos on this tick.
func (e *Engine) FollowPassenger(passengerID int, rideID string, pos geo.LatLng) {
	p, ok := e.world.Passenger(passengerID)
	if !ok {
		return
	}
	p.RideID = rideID
	p.Phase = string(events.PhaseTrip)
	follow := pos
	p.Follow = &follow
}

// ReleasePassenger clears the stamp and leaves the passenger at 'at'.
func (e *Engine) ReleasePassenger(passengerID int, at geo.LatLng) {
	p, ok := e.world.Passenger(passengerID)
	if !ok {
		return
	}
	p.RideID = ""
	p.Phase = ""
	p.Follow = nil
	p.Pos = at
	p.HasPos = true
	if cfg := e.Config(); passengerID > cfg.ActivePassengers {
		p.Active = false
	}
}

// withShutdownGrace returns a context for an in-flight send: it is not
// canceled by ctx directly, but 5 s after ctx is canceled it is. This lets a
// send finish during a graceful shutdown without blocking it forever.
func withShutdownGrace(ctx context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	sendCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	go func() {
		select {
		case <-ctx.Done():
			timer := time.NewTimer(grace)
			defer timer.Stop()
			select {
			case <-timer.C:
				cancel()
			case <-sendCtx.Done():
			}
		case <-sendCtx.Done():
		}
	}()
	return sendCtx, cancel
}
