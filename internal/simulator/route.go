package simulator

import (
	"fmt"
	"sort"

	"ridematching/internal/geo"
)

// Route is a polyline with the accumulated distance at every point and the
// optional OSRM speeds (m/s) of each segment.
type Route struct {
	Points   []geo.LatLng // >= 2 points
	Cum      []float64    // Cum[0]=0; Cum[i]=Cum[i-1]+haversine(Points[i-1],Points[i])
	SpeedsMS []float64    // optional; len = len(Points)-1
	Total    float64      // = Cum[len-1]
}

// NewRoute builds a Route, removing consecutive duplicate points (zero-length
// segments) and their speeds. Speeds are kept only when they match the input
// segments one to one.
func NewRoute(points []geo.LatLng, speeds []float64) (*Route, error) {
	if len(points) < 2 {
		return nil, fmt.Errorf("simulator: route needs at least 2 points, got %d", len(points))
	}
	hasSpeeds := len(speeds) == len(points)-1
	pts := make([]geo.LatLng, 0, len(points))
	spd := make([]float64, 0, len(points)-1)
	pts = append(pts, points[0])
	for i := 1; i < len(points); i++ {
		if points[i] == points[i-1] {
			continue // duplicate point: discard the speed of the removed segment
		}
		pts = append(pts, points[i])
		if hasSpeeds {
			spd = append(spd, speeds[i-1])
		}
	}
	if len(pts) < 2 {
		return nil, fmt.Errorf("simulator: route has no length after removing duplicates")
	}
	cum := make([]float64, len(pts))
	for i := 1; i < len(pts); i++ {
		cum[i] = cum[i-1] + geo.Haversine(pts[i-1], pts[i])
	}
	r := &Route{Points: pts, Cum: cum, Total: cum[len(cum)-1]}
	if hasSpeeds && len(spd) == len(pts)-1 {
		r.SpeedsMS = spd
	}
	return r, nil
}

// NewRouteTo builds a route that ends exactly at target. OSRM snaps the last
// point to the road, and a ride target (or a cruise destination) may be tens
// of meters from the street, so when the last point is more than 1 m away the
// exact target is appended with a 10 km/h stretch.
func NewRouteTo(points []geo.LatLng, speeds []float64, target geo.LatLng) (*Route, error) {
	if len(points) == 0 {
		return nil, fmt.Errorf("simulator: route needs at least 1 point")
	}
	last := points[len(points)-1]
	if geo.Haversine(last, target) <= 1 {
		return NewRoute(points, speeds)
	}
	pts := make([]geo.LatLng, 0, len(points)+1)
	pts = append(pts, points...)
	pts = append(pts, target)
	var spd []float64
	if len(speeds) == len(points)-1 {
		spd = make([]float64, 0, len(speeds)+1)
		spd = append(spd, speeds...)
		spd = append(spd, 10.0/3.6)
	}
	return NewRoute(pts, spd)
}

// StraightRoute is the two-point fallback used when OSRM fails repeatedly for
// a ride target.
func StraightRoute(from, to geo.LatLng) *Route {
	d := geo.Haversine(from, to)
	return &Route{Points: []geo.LatLng{from, to}, Cum: []float64{0, d}, Total: d}
}

// At returns the position, heading (degrees, segment bearing) and segment
// index at distance d along the route. d < 0 is the start; d >= Total is the
// last point.
func (r *Route) At(d float64) (p geo.LatLng, heading float64, seg int) {
	last := len(r.Points) - 1
	if d <= 0 {
		return r.Points[0], geo.Bearing(r.Points[0], r.Points[1]), 0
	}
	if d >= r.Total {
		return r.Points[last], geo.Bearing(r.Points[last-1], r.Points[last]), last - 1
	}
	seg = sort.SearchFloat64s(r.Cum, d)
	if seg >= len(r.Cum) {
		seg = len(r.Cum) - 1
	}
	if seg > 0 && r.Cum[seg] > d {
		seg--
	}
	if seg > last-1 {
		seg = last - 1
	}
	frac := 0.0
	if span := r.Cum[seg+1] - r.Cum[seg]; span > 0 {
		frac = (d - r.Cum[seg]) / span
	}
	return geo.Lerp(r.Points[seg], r.Points[seg+1], frac), geo.Bearing(r.Points[seg], r.Points[seg+1]), seg
}

// SegmentAt returns the segment index containing distance d.
func (r *Route) SegmentAt(d float64) int {
	_, _, seg := r.At(d)
	return seg
}

// Length is Total as a method for readability at call sites.
func (r *Route) Length() float64 { return r.Total }
