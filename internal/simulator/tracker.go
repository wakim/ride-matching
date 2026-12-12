package simulator

import (
	"context"

	"ridematching/internal/geo"
)

// WorldControl is the window a RideTracker has into the simulated world. It
// may only be used inside RideTracker.Start or RideTracker.BeforeTick, which
// run in the engine goroutine; the world is not thread safe.
type WorldControl interface {
	OwnsDriver(id int) bool
	OwnsPassenger(id int) bool
	Driver(id int) (DriverView, bool)
	Passenger(id int) (PassengerView, bool)
	PlaceDriver(id int, p geo.LatLng)
	PlacePassenger(id int, p geo.LatLng)
	// DriveTo takes the car to target stamped with rideID/phase ("pickup" or
	// "trip"); it increments Gen, discards the current route and requests a
	// new one from the planner. On arrival the car stays Parked at 0 km/h.
	DriveTo(driverID int, rideID, phase string, target geo.LatLng)
	// ReleaseDriver clears the stamp and goes back to roaming.
	ReleaseDriver(driverID int)
	// FollowPassenger stamps the passenger (trip phase) and makes it copy pos
	// on this tick.
	FollowPassenger(passengerID int, rideID string, pos geo.LatLng)
	// ReleasePassenger clears the stamp; the passenger stays at 'at'.
	ReleasePassenger(passengerID int, at geo.LatLng)
}

// RideTracker follows ride events (B12). The engine calls it once at boot and
// at the start of every tick.
type RideTracker interface {
	// Start is called once, before the default spawn and the first tick. It
	// may block (recovery). Entities placed here are not randomly placed.
	Start(ctx context.Context, w WorldControl) error
	// BeforeTick is called at the start of each tick, before movement.
	BeforeTick(simNowMs int64, w WorldControl)
	// AfterMove is called after car movement and before the batch is
	// assembled, so the passenger can follow the car on the same tick.
	AfterMove(simNowMs int64, w WorldControl)
}

// NoopTracker is the RideTracker used until B12 implements ride following:
// cars only cruise around.
type NoopTracker struct{}

// Start does nothing.
func (NoopTracker) Start(context.Context, WorldControl) error { return nil }

// BeforeTick does nothing.
func (NoopTracker) BeforeTick(int64, WorldControl) {}

// AfterMove does nothing.
func (NoopTracker) AfterMove(int64, WorldControl) {}

var _ WorldControl = (*Engine)(nil)
