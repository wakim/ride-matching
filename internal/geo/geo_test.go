package geo

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHaversine(t *testing.T) {
	centro := LatLng{Lat: -22.9035, Lng: -43.1780}
	copacabana := LatLng{Lat: -22.9711, Lng: -43.1822}
	d := Haversine(centro, copacabana)
	assert.InDelta(t, 7530, d, 75.3, "Centro -> Copacabana must be about 7.53 km")
	assert.Zero(t, Haversine(centro, centro))
	assert.Equal(t, d, Haversine(copacabana, centro))
}

func TestBearing(t *testing.T) {
	origin := LatLng{Lat: -22.9068, Lng: -43.1729}
	assert.InDelta(t, 0, Bearing(origin, Offset(origin, 1000, 0)), 0.001)
	assert.InDelta(t, 90, Bearing(origin, Offset(origin, 1000, 90)), 0.001)
	assert.InDelta(t, 180, Bearing(origin, Offset(origin, 1000, 180)), 0.001)
	assert.InDelta(t, 270, Bearing(origin, Offset(origin, 1000, 270)), 0.001)
	got := Bearing(origin, origin)
	assert.GreaterOrEqual(t, got, 0.0)
	assert.Less(t, got, 360.0)
}

func TestLerp(t *testing.T) {
	a := LatLng{Lat: -22.9, Lng: -43.1}
	b := LatLng{Lat: -23.0, Lng: -43.3}
	assert.Equal(t, a, Lerp(a, b, 0))
	assert.Equal(t, LatLng{Lat: -22.95, Lng: -43.2}, Lerp(a, b, 0.5))
	assert.Equal(t, b, Lerp(a, b, 1))
	assert.Equal(t, a, Lerp(a, b, -1))
	assert.Equal(t, b, Lerp(a, b, 2))
}

func TestInBBoxEdges(t *testing.T) {
	p := LatLng{Lat: -23.0, Lng: -43.5}
	assert.True(t, InBBox(p, RioBBox))
	assert.True(t, RioBBox.Contains(p))
	for _, edge := range []LatLng{
		{Lat: RioBBox.MinLat, Lng: RioBBox.MinLng},
		{Lat: RioBBox.MaxLat, Lng: RioBBox.MaxLng},
		{Lat: RioBBox.MinLat, Lng: RioBBox.MaxLng},
		{Lat: RioBBox.MaxLat, Lng: RioBBox.MinLng},
	} {
		assert.True(t, InBBox(edge, RioBBox), "edge %v must be inclusive", edge)
	}
	assert.False(t, InBBox(LatLng{Lat: -22, Lng: -43.5}, RioBBox))
	assert.False(t, InBBox(LatLng{Lat: -23, Lng: -42}, RioBBox))
}

func TestOffset(t *testing.T) {
	origin := LatLng{Lat: -22.9711, Lng: -43.1822}
	for _, dist := range []float64{0, 1, 50, 1500, 10000} {
		for _, bearing := range []float64{0, 45, 90, 174, 270} {
			p := Offset(origin, dist, bearing)
			assert.InDelta(t, dist, Haversine(origin, p), 0.5,
				"dist=%v bearing=%v", dist, bearing)
			if dist > 0 {
				assert.InDelta(t, bearing, Bearing(origin, p), 0.001)
			}
		}
	}
}

func TestWithinRadius(t *testing.T) {
	center := LatLng{Lat: -22.9711, Lng: -43.1822}
	assert.True(t, WithinRadius(Offset(center, 49, 30), center, 50))
	assert.False(t, WithinRadius(Offset(center, 51, 30), center, 50))
	assert.True(t, WithinRadius(center, center, 0))
}

func TestHotspotsAndMapConstants(t *testing.T) {
	require.Len(t, Hotspots, 5)
	for _, h := range Hotspots {
		assert.True(t, RioBBox.Contains(h.Center), "hotspot %s outside RioBBox", h.Name)
		assert.Greater(t, h.Weight, 0)
	}
	assert.True(t, RioBBox.Contains(MapCenter))
	assert.Equal(t, 12, MapZoom)
	assert.Equal(t, 6371000.0, EarthRadiusM)
	assert.False(t, math.IsNaN(Haversine(MapCenter, Hotspots[0].Center)))
}
