package simulator

import (
	"ridematching/internal/geo"
)

// DriverState is the movement state of a simulated car.
type DriverState int

const (
	// Roaming: cruising to a random destination.
	Roaming DriverState = iota
	// WaitingRoute: stopped until the planner returns a route.
	WaitingRoute
	// Stopped: a simulated stop in progress (stops=true).
	Stopped
	// ToTarget: driving to a ride target (pickup or destination).
	ToTarget
	// Parked: arrived at a ride target, reporting 0 km/h.
	Parked
)

// String returns the metric label of the state.
func (s DriverState) String() string {
	switch s {
	case Roaming:
		return "roaming"
	case WaitingRoute:
		return "waiting_route"
	case Stopped:
		return "stopped"
	case ToTarget:
		return "to_target"
	case Parked:
		return "parked"
	default:
		return "unknown"
	}
}

// GoalKind distinguishes a cruise destination from a ride target.
type GoalKind int

const (
	// GoalRoam is a random cruise destination.
	GoalRoam GoalKind = iota
	// GoalTarget is a ride pickup or trip destination.
	GoalTarget
)

// Goal is where a car is heading.
type Goal struct {
	Kind   GoalKind
	Dest   geo.LatLng // GoalRoam
	Target geo.LatLng // GoalTarget
	RideID string
	Phase  string
}

// Driver is a simulated car. It is only touched by the engine goroutine.
type Driver struct {
	ID        int
	Active    bool
	HasPos    bool
	Pos       geo.LatLng // true position, no GPS noise
	Heading   float64
	SpeedKmh  float64 // effective speed of the last tick
	State     DriverState
	Route     *Route
	RouteD    float64 // distance already traveled on the route
	Goal      Goal
	Gen       uint64 // increments on each new goal; discards stale route responses
	SpeedFac  float64
	StopUntil int64 // simulated ms until which it is stopped
	RideID    string
	Phase     string // "", "pickup" or "trip"
	LastSeq   int64

	// Internal bookkeeping, not part of the B12 contract.
	SpeedFacAt    int64 // simulated ms of the next jitter redraw
	RouteAttempts int   // consecutive failed route requests for a ride target
	RouteRetryAt  int64 // real ms before which no new route is requested
	spawnPending  bool  // a Nearest request is in flight
}

// Passenger is a simulated passenger. It is static unless the tracker makes
// it follow a car during the trip phase.
type Passenger struct {
	ID      int
	Active  bool
	HasPos  bool
	Pos     geo.LatLng
	RideID  string
	Phase   string      // "" or "trip"
	Follow  *geo.LatLng // position to copy on this tick (set by the tracker)
	LastSeq int64

	spawnPending bool
}

// World is the in-memory set of cars and passengers. Indexes are entity ids
// (1-based); index 0 is unused.
type World struct {
	Drivers    []Driver
	Passengers []Passenger
}

// NewWorld creates a world with ids 1..drivers and 1..passengers.
func NewWorld(drivers, passengers int) *World {
	if drivers < 0 {
		drivers = 0
	}
	if passengers < 0 {
		passengers = 0
	}
	w := &World{
		Drivers:    make([]Driver, drivers+1),
		Passengers: make([]Passenger, passengers+1),
	}
	for id := 1; id <= drivers; id++ {
		w.Drivers[id].ID = id
	}
	for id := 1; id <= passengers; id++ {
		w.Passengers[id].ID = id
	}
	return w
}

// Driver returns the car with this id.
func (w *World) Driver(id int) (*Driver, bool) {
	if id < 1 || id >= len(w.Drivers) {
		return nil, false
	}
	return &w.Drivers[id], true
}

// Passenger returns the passenger with this id.
func (w *World) Passenger(id int) (*Passenger, bool) {
	if id < 1 || id >= len(w.Passengers) {
		return nil, false
	}
	return &w.Passengers[id], true
}

// DriverView is a copy of the fields a RideTracker may read.
type DriverView struct {
	ID     int
	Pos    geo.LatLng
	HasPos bool
	Active bool
	RideID string
	Phase  string
	State  DriverState
}

// PassengerView is a copy of the fields a RideTracker may read.
type PassengerView struct {
	ID     int
	Pos    geo.LatLng
	HasPos bool
	Active bool
	RideID string
	Phase  string
}
