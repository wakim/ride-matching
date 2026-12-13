package rideapi

import (
	"context"
	"fmt"
	"strconv"

	"github.com/valkey-io/valkey-go"

	"ridematching/internal/contracts/events"
	"ridematching/internal/contracts/ride"
	"ridematching/internal/platform/faults"
	"ridematching/internal/platform/valkeyx"
)

// TripProgress is the useful part of trip:{ride_id} for a manual completion.
type TripProgress struct {
	Phase string
	DistM float64
	DurS  float64
}

// Positions reads driver coordinates and accumulated trip distance. Valkey is
// never a source of truth: a missing trip hash is handled by the caller with
// the haversine/updated_at fallback (C17).
type Positions interface {
	// DriverPos performs GEOPOS drivers:all <driver_id>; the RESP reply is
	// [lng, lat] and is returned here already in (lat, lng) order.
	DriverPos(ctx context.Context, driverID int) (ride.LatLng, bool, error)
	// TripProgress performs HGETALL trip:{ride_id}. ok is true only when the
	// hash exists and is in the "trip" phase.
	TripProgress(ctx context.Context, rideID string) (TripProgress, bool, error)
}

type valkeyPositions struct {
	c      valkey.Client
	faults *faults.Registry
}

// NewPositions returns the Valkey-backed Positions implementation. Every call
// waits for any injected valkey_latency first (see faults).
func NewPositions(c valkey.Client, f *faults.Registry) Positions {
	return &valkeyPositions{c: c, faults: f}
}

func (p *valkeyPositions) DriverPos(ctx context.Context, driverID int) (ride.LatLng, bool, error) {
	if err := p.faults.Wait(ctx, faults.ValkeyLatency); err != nil {
		return ride.LatLng{}, false, fmt.Errorf("rideapi: GEOPOS: %w", err)
	}
	arr, err := p.c.Do(ctx, p.c.B().Geopos().
		Key(valkeyx.KeyDriversAll).
		Member(strconv.Itoa(driverID)).
		Build()).ToArray()
	if err != nil {
		return ride.LatLng{}, false, fmt.Errorf("rideapi: GEOPOS: %w", err)
	}
	if len(arr) == 0 || arr[0].IsNil() {
		return ride.LatLng{}, false, nil
	}
	coords, err := arr[0].ToArray()
	if err != nil || len(coords) < 2 {
		return ride.LatLng{}, false, fmt.Errorf("rideapi: GEOPOS reply: %w", err)
	}
	// GEOPOS returns [longitude, latitude]; reversing them sends the car to
	// the ocean and the workflow validator rejects the Update as too_far.
	lng, err := coords[0].AsFloat64()
	if err != nil {
		return ride.LatLng{}, false, fmt.Errorf("rideapi: GEOPOS longitude: %w", err)
	}
	lat, err := coords[1].AsFloat64()
	if err != nil {
		return ride.LatLng{}, false, fmt.Errorf("rideapi: GEOPOS latitude: %w", err)
	}
	return ride.LatLng{Lat: lat, Lng: lng}, true, nil
}

func (p *valkeyPositions) TripProgress(ctx context.Context, rideID string) (TripProgress, bool, error) {
	if err := p.faults.Wait(ctx, faults.ValkeyLatency); err != nil {
		return TripProgress{}, false, fmt.Errorf("rideapi: HGETALL trip: %w", err)
	}
	fields, err := p.c.Do(ctx, p.c.B().Hgetall().Key(valkeyx.KeyTrip(rideID)).Build()).AsStrMap()
	if err != nil {
		return TripProgress{}, false, fmt.Errorf("rideapi: HGETALL trip: %w", err)
	}
	if len(fields) == 0 || fields[valkeyx.TripPhase] != string(events.PhaseTrip) {
		return TripProgress{}, false, nil
	}

	dist, err := strconv.ParseFloat(fields[valkeyx.TripDistM], 64)
	if err != nil || dist < 0 {
		dist = 0
	}
	start, err1 := strconv.ParseInt(fields[valkeyx.TripStartSimTsMs], 10, 64)
	last, err2 := strconv.ParseInt(fields[valkeyx.TripLastSimTsMs], 10, 64)
	var dur float64
	if err1 == nil && err2 == nil && last >= start {
		dur = float64(last-start) / 1000
	}
	return TripProgress{Phase: fields[valkeyx.TripPhase], DistM: dist, DurS: dur}, true, nil
}
