package simulator

import (
	"math"
	"math/rand/v2"

	"ridematching/internal/contracts/api"
	"ridematching/internal/geo"
)

const (
	minSpeedKmh  = 5.0
	maxSpeedKmh  = 110.0
	jitterEvery  = int64(30_000) // simulated ms between jitter redraws
	stopMinMs    = int64(10_000)
	stopMaxMs    = int64(40_000)
	stopNearM    = 150.0
	stopBaseProb = 0.03
)

// MoveDriver advances one car by dt simulated seconds: stops, speed jitter,
// segment speeds and the integration across route segments. On reaching a
// ride target the car parks exactly at the target and reports 0 km/h; on
// reaching a cruise destination it draws a new one and waits for a route.
func MoveDriver(d *Driver, dt float64, cfg api.SimConfig, rng *rand.Rand, simNowMs int64) {
	if d == nil || dt <= 0 {
		return
	}
	if d.State == Parked || d.State == WaitingRoute || d.Route == nil {
		d.SpeedKmh = 0
		return
	}
	if d.State == Stopped {
		if simNowMs < d.StopUntil {
			d.SpeedKmh = 0
			return
		}
		if d.Goal.Kind == GoalTarget {
			d.State = ToTarget
		} else {
			d.State = Roaming
		}
	}
	if d.RouteD >= d.Route.Total {
		d.arrive(rng)
		return
	}
	if cfg.Stops && !nearTarget(d, stopNearM) && rng.Float64() < math.Min(0.5, stopBaseProb*dt/2) {
		d.State = Stopped
		d.StopUntil = simNowMs + stopMinMs + rng.Int64N(stopMaxMs-stopMinMs+1)
		d.SpeedKmh = 0
		return
	}
	if d.SpeedFacAt == 0 || simNowMs >= d.SpeedFacAt {
		d.SpeedFac = 1 - cfg.SpeedJitter + 2*cfg.SpeedJitter*rng.Float64()
		d.SpeedFacAt = simNowMs + jitterEvery
	}
	if d.SpeedFac <= 0 {
		d.SpeedFac = 1
	}

	baseMS := cfg.SpeedKmh / 3.6
	startD := d.RouteD
	remainingT := dt
	for remainingT > 0 {
		seg := d.Route.SegmentAt(d.RouteD)
		v := baseMS
		if cfg.SpeedMode == "osrm" && seg < len(d.Route.SpeedsMS) && d.Route.SpeedsMS[seg] > 0 {
			v = d.Route.SpeedsMS[seg]
		}
		v *= d.SpeedFac
		v = math.Min(maxSpeedKmh, math.Max(minSpeedKmh, v*3.6)) / 3.6

		segEnd := d.Route.Cum[seg+1]
		dist := segEnd - d.RouteD
		if dist <= 1e-9 {
			d.RouteD = segEnd
			if d.RouteD >= d.Route.Total {
				break
			}
			continue
		}
		if step := v * remainingT; step < dist {
			d.RouteD += step
			remainingT = 0
		} else {
			d.RouteD = segEnd
			remainingT -= dist / v
		}
		if d.RouteD >= d.Route.Total {
			break
		}
	}

	d.Pos, d.Heading, _ = d.Route.At(d.RouteD)
	d.SpeedKmh = math.Max(0, (d.RouteD-startD)/dt*3.6)
	if d.RouteD >= d.Route.Total {
		d.arrive(rng)
	}
}

// arrive finishes the current route: a ride target parks the car, a cruise
// destination draws a new one and waits for the planner.
func (d *Driver) arrive(rng *rand.Rand) {
	d.RouteD = d.Route.Total
	if d.Goal.Kind == GoalTarget {
		d.State = Parked
		d.Pos = d.Goal.Target
		d.SpeedKmh = 0
		return
	}
	d.Goal = Goal{Kind: GoalRoam, Dest: RandomRoamDest(rng, d.Pos)}
	d.Route = nil
	d.RouteD = 0
	d.State = WaitingRoute
	d.SpeedKmh = 0
}

// nearTarget reports whether a car heading to a ride target is within limit
// meters of it (used to avoid starting stops near the geofence).
func nearTarget(d *Driver, limit float64) bool {
	if d.Goal.Kind != GoalTarget {
		return false
	}
	if d.Route != nil {
		return d.Route.Total-d.RouteD <= limit
	}
	return geo.Haversine(d.Pos, d.Goal.Target) <= limit
}
