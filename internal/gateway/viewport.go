package gateway

import "math"

// BBox is a viewport in [minLng, minLat, maxLng, maxLat] order, the same order
// MapLibre uses (http-api.md).
type BBox struct {
	MinLng float64
	MinLat float64
	MaxLng float64
	MaxLat float64
}

// ParseBBox validates a bbox received from a client. It requires four finite
// numbers, min < max on both axes and coordinates inside the WGS84 ranges.
func ParseBBox(v *[4]float64) (BBox, bool) {
	if v == nil {
		return BBox{}, false
	}
	b := BBox{MinLng: v[0], MinLat: v[1], MaxLng: v[2], MaxLat: v[3]}
	if !b.Valid() {
		return BBox{}, false
	}
	return b, true
}

// Valid reports whether b has finite coordinates in range and a positive area.
func (b BBox) Valid() bool {
	for _, v := range [...]float64{b.MinLng, b.MinLat, b.MaxLng, b.MaxLat} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return b.MinLng >= -180 && b.MaxLng <= 180 &&
		b.MinLat >= -90 && b.MaxLat <= 90 &&
		b.MinLng < b.MaxLng && b.MinLat < b.MaxLat
}

// Contains reports whether the point is inside the box. Edges are inclusive.
// The antimeridian is not handled (http-api.md).
func (b BBox) Contains(lat, lng float64) bool {
	return lat >= b.MinLat && lat <= b.MaxLat && lng >= b.MinLng && lng <= b.MaxLng
}
