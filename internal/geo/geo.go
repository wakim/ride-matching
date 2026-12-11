// Package geo contains the pure geographic helpers shared by the simulator,
// the processor and the contract types. It has no dependencies inside the
// project so it sits at the bottom of the package graph.
package geo

import "math"

// EarthRadiusM is the radius used by every haversine implementation, including
// the Lua script in valkey.md. Keep the two formulas identical.
const EarthRadiusM = 6371000.0

// LatLng is a WGS84 coordinate in decimal degrees. It is defined once here and
// re-exported by alias in internal/contracts/{events,api,ride}.
type LatLng struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

// BBox is a bounding box in decimal degrees.
type BBox struct {
	MinLng float64
	MinLat float64
	MaxLng float64
	MaxLat float64
}

// RioBBox is the region where simulated entities may be (config.md).
var RioBBox = BBox{MinLng: -43.80, MinLat: -23.08, MaxLng: -43.09, MaxLat: -22.74}

// MapCenter and MapZoom are the panel's initial view (config.md).
var MapCenter = LatLng{Lat: -22.9068, Lng: -43.1729}

// MapZoom is the panel's initial zoom level.
const MapZoom = 12

// Hotspot is a region where entities are preferentially spawned.
type Hotspot struct {
	Name   string
	Center LatLng
	Weight int
}

// Hotspots are the spawn hotspots of config.md, with relative weights.
var Hotspots = []Hotspot{
	{"Centro", LatLng{Lat: -22.9035, Lng: -43.1780}, 5},
	{"Copacabana", LatLng{Lat: -22.9711, Lng: -43.1822}, 4},
	{"Barra", LatLng{Lat: -23.0004, Lng: -43.3659}, 3},
	{"Galeão", LatLng{Lat: -22.8100, Lng: -43.2506}, 2},
	{"Maracanã", LatLng{Lat: -22.9122, Lng: -43.2302}, 2},
}

// HotspotSpreadM is the dispersion radius around a hotspot.
const HotspotSpreadM = 1500.0

func rad(deg float64) float64 { return deg * math.Pi / 180 }
func deg(rad float64) float64 { return rad * 180 / math.Pi }

// Haversine returns the great-circle distance between a and b in meters.
// The formula matches apply_trip_position.lua exactly.
func Haversine(a, b LatLng) float64 {
	dLat := rad(b.Lat - a.Lat)
	dLng := rad(b.Lng - a.Lng)
	h := math.Pow(math.Sin(dLat/2), 2) +
		math.Cos(rad(a.Lat))*math.Cos(rad(b.Lat))*math.Pow(math.Sin(dLng/2), 2)
	// Floating point round-off can push h slightly above 1 for antipodal points.
	h = math.Min(1, math.Max(0, h))
	return EarthRadiusM * 2 * math.Atan2(math.Sqrt(h), math.Sqrt(1-h))
}

// Bearing returns the initial bearing from a to b in degrees [0,360), with 0
// = north and increasing clockwise.
func Bearing(a, b LatLng) float64 {
	lat1, lat2 := rad(a.Lat), rad(b.Lat)
	dLng := rad(b.Lng - a.Lng)
	y := math.Sin(dLng) * math.Cos(lat2)
	x := math.Cos(lat1)*math.Sin(lat2) - math.Sin(lat1)*math.Cos(lat2)*math.Cos(dLng)
	bearing := math.Mod(deg(math.Atan2(y, x))+360, 360)
	if bearing > 360-1e-6 {
		bearing = 0 // avoid 359.999... for due north
	}
	return bearing
}

// Lerp linearly interpolates latitude and longitude, clamping t to [0,1].
func Lerp(a, b LatLng, t float64) LatLng {
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	return LatLng{
		Lat: a.Lat + (b.Lat-a.Lat)*t,
		Lng: a.Lng + (b.Lng-a.Lng)*t,
	}
}

// InBBox reports whether p is inside b, including the edges.
func InBBox(p LatLng, b BBox) bool {
	return p.Lng >= b.MinLng && p.Lng <= b.MaxLng &&
		p.Lat >= b.MinLat && p.Lat <= b.MaxLat
}

// Contains is InBBox as a method.
func (b BBox) Contains(p LatLng) bool { return InBBox(p, b) }

// Offset returns the point reached from p after traveling distM meters on
// the given bearing (degrees clockwise from north). It uses the spherical
// direct formula: Haversine(p, Offset(p, d, br)) == d on a sphere.
func Offset(p LatLng, distM, bearingDeg float64) LatLng {
	lat1, theta := rad(p.Lat), rad(bearingDeg)
	delta := distM / EarthRadiusM
	sinLat1, cosLat1 := math.Sin(lat1), math.Cos(lat1)
	sinDelta, cosDelta := math.Sin(delta), math.Cos(delta)

	lat2 := math.Asin(sinLat1*cosDelta + cosLat1*sinDelta*math.Cos(theta))
	lng2 := rad(p.Lng) + math.Atan2(
		math.Sin(theta)*sinDelta*cosLat1,
		cosDelta-sinLat1*math.Sin(lat2),
	)
	return LatLng{Lat: deg(lat2), Lng: math.Mod(deg(lng2)+540, 360) - 180}
}

// WithinRadius reports whether p is at most radiusM meters from center.
func WithinRadius(p, center LatLng, radiusM float64) bool {
	return Haversine(p, center) <= radiusM
}
