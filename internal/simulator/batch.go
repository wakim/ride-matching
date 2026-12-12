package simulator

import (
	"math"
	"math/rand/v2"

	"ridematching/internal/contracts/events"
	"ridematching/internal/geo"
)

// Sequencer assigns strictly increasing seq values per entity for the
// lifetime of the process. The base is the real clock at startup, so a
// restart always starts above the previous process's last seq (events.md).
type Sequencer struct {
	base int64
	last map[string]int64
}

// NewSequencer creates a Sequencer whose first value per entity is base+1.
func NewSequencer(baseMs int64) *Sequencer {
	return &Sequencer{base: baseMs, last: make(map[string]int64)}
}

// Next returns the next seq for entityID.
func (s *Sequencer) Next(entityID string) int64 {
	v, ok := s.last[entityID]
	if !ok {
		v = s.base
	}
	v++
	s.last[entityID] = v
	return v
}

// Last returns the last seq handed out for entityID (0 before the first).
func (s *Sequencer) Last(entityID string) int64 { return s.last[entityID] }

// addGPSNoise displaces p by a Gaussian offset with sigma meters.
func addGPSNoise(rng *rand.Rand, p geo.LatLng, sigmaM float64) geo.LatLng {
	if sigmaM <= 0 {
		return p
	}
	cosLat := math.Cos(p.Lat * math.Pi / 180)
	if math.Abs(cosLat) < 1e-6 {
		cosLat = 1e-6
	}
	return geo.LatLng{
		Lat: p.Lat + rng.NormFloat64()*sigmaM/metersPerDegreeLat,
		Lng: p.Lng + rng.NormFloat64()*sigmaM/(metersPerDegreeLat*cosLat),
	}
}

// normalizeHeading wraps h into [0, 360).
func normalizeHeading(h float64) float64 {
	h = math.Mod(h, 360)
	if h < 0 {
		h += 360
	}
	return h
}

// assembleDriverItem builds the LocationItem of one car, with GPS noise.
func assembleDriverItem(d *Driver, seq, simNowMs, realNowMs int64, noiseM float64, rng *rand.Rand) events.LocationItem {
	p := ClampToBBox(addGPSNoise(rng, d.Pos, noiseM), geo.RioBBox, 0)
	item := events.LocationItem{
		EntityID: events.EntityID(events.KindDriver, d.ID),
		Kind:     events.KindDriver,
		Seq:      seq,
		Lat:      p.Lat,
		Lng:      p.Lng,
		SpeedKmh: math.Max(0, d.SpeedKmh),
		Heading:  normalizeHeading(d.Heading),
		SimTsMs:  simNowMs,
		SentAtMs: realNowMs,
	}
	if d.RideID != "" && (d.Phase == string(events.PhasePickup) || d.Phase == string(events.PhaseTrip)) {
		item.RideID = d.RideID
		item.Phase = events.Phase(d.Phase)
	}
	return item
}

// assemblePassengerItem builds the LocationItem of one passenger. Passengers
// are never noised, and they are stamped only in the trip phase.
func assemblePassengerItem(p *Passenger, seq, simNowMs, realNowMs int64) events.LocationItem {
	pos := ClampToBBox(p.Pos, geo.RioBBox, 0)
	item := events.LocationItem{
		EntityID: events.EntityID(events.KindPassenger, p.ID),
		Kind:     events.KindPassenger,
		Seq:      seq,
		Lat:      pos.Lat,
		Lng:      pos.Lng,
		SpeedKmh: 0,
		Heading:  0,
		SimTsMs:  simNowMs,
		SentAtMs: realNowMs,
	}
	if p.RideID != "" && p.Phase == string(events.PhaseTrip) {
		item.RideID = p.RideID
		item.Phase = events.PhaseTrip
	}
	return item
}
