package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRideViewJSONOmitsOptionalFields(t *testing.T) {
	created := time.Date(2026, 12, 10, 21, 0, 0, 0, time.UTC)
	v := RideView{
		ID: "ride-1", PassengerID: 7, Status: "MATCHING", Mode: "auto",
		Pickup:  LatLng{Lat: -22.9711, Lng: -43.1822},
		Dest:    LatLng{Lat: -22.9035, Lng: -43.178},
		Version: 4, CreatedAt: created, UpdatedAt: created,
	}
	b, err := json.Marshal(v)
	require.NoError(t, err)
	for _, key := range []string{`"driver_id"`, `"dist_m"`, `"fare_cents"`, "null"} {
		assert.NotContains(t, string(b), key)
	}
	var decoded RideView
	require.NoError(t, json.Unmarshal(b, &decoded))
	assert.Equal(t, v, decoded)

	driver, dist, fare := 42, 5230.5, 2150
	v.DriverID, v.DistM, v.FareCents = &driver, &dist, &fare
	b, err = json.Marshal(v)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"driver_id":42`)
	assert.Contains(t, string(b), `"fare_cents":2150`)
}

func TestSnapshotJSON(t *testing.T) {
	s := Snapshot{AsOfMs: 1765400000000}
	b, err := json.Marshal(s)
	require.NoError(t, err)
	assert.JSONEq(t, `{"as_of_ms":1765400000000,"rides":[],"offers":[],"drivers":[]}`, string(b))
	assert.NotContains(t, string(b), "null")

	s.Rides = []RideView{{ID: "r", Pickup: LatLng{Lat: -22.9, Lng: -43.1}}}
	s.Offers = []OfferView{{ID: "r:1", Seq: 1, ExpiresAt: time.Date(2026, 12, 10, 21, 0, 10, 0, time.UTC)}}
	s.Drivers = []DriverStatus{{ID: 42, Status: "ON_TRIP"}}
	b, err = json.Marshal(s)
	require.NoError(t, err)
	var decoded Snapshot
	require.NoError(t, json.Unmarshal(b, &decoded))
	assert.Equal(t, s, decoded)
}

func TestLocationBatchResponseJSON(t *testing.T) {
	r := LocationBatchResponse{Accepted: 2}
	b, err := json.Marshal(r)
	require.NoError(t, err)
	assert.JSONEq(t, `{"accepted":2,"rejected":[]}`, string(b))

	r.Rejected = []ItemRejection{{Index: 3, Reason: "outside_area"}}
	b, err = json.Marshal(r)
	require.NoError(t, err)
	assert.JSONEq(t, `{"accepted":2,"rejected":[{"index":3,"reason":"outside_area"}]}`, string(b))
}

func TestPositionsMessageJSON(t *testing.T) {
	m := PositionsMessage{T: MsgPositions, TsMs: 1765400000000}
	b, err := json.Marshal(m)
	require.NoError(t, err)
	assert.JSONEq(t, `{"t":"positions","ts_ms":1765400000000,"items":[],"removed":[],"full":false}`, string(b))

	m.Items = []PositionItem{{ID: "driver:42", Lat: -22.97, Lng: -43.18, Heading: 174, SpeedKmh: 38.5, RideID: "r", Phase: "trip"}}
	m.Removed = []string{"passenger:7"}
	m.Full = true
	b, err = json.Marshal(m)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "null")
	var decoded PositionsMessage
	require.NoError(t, json.Unmarshal(b, &decoded))
	assert.Equal(t, m, decoded)
}

func TestSimConfigJSONAndApply(t *testing.T) {
	c := DefaultSimConfig()
	assert.Equal(t, SimConfig{false, 40, "fixed", 0.15, false, 4, 500, 200}, c)
	b, err := json.Marshal(c)
	require.NoError(t, err)
	assert.JSONEq(t, `{"paused":false,"speed_kmh":40,"speed_mode":"fixed","speed_jitter":0.15,"stops":false,"gps_noise_m":4,"active_drivers":500,"active_passengers":200}`, string(b))

	paused, speed, drivers := true, 55.5, 300
	patched := c.Apply(SimConfigPatch{Paused: &paused, SpeedKmh: &speed, ActiveDrivers: &drivers})
	assert.Equal(t, SimConfig{true, 55.5, "fixed", 0.15, false, 4, 300, 200}, patched)
	assert.Equal(t, c, DefaultSimConfig(), "Apply must not mutate the receiver")
	assert.Equal(t, c, c.Apply(SimConfigPatch{}))

	patchJSON, err := json.Marshal(SimConfigPatch{Paused: &paused})
	require.NoError(t, err)
	assert.JSONEq(t, `{"paused":true}`, string(patchJSON))
}

func TestConstants(t *testing.T) {
	assert.Equal(t, "batch_too_large", ErrBatchTooLarge)
	assert.Equal(t, "body_too_large", ErrBodyTooLarge)
	assert.Equal(t, "invalid_query", ErrInvalidQuery)
	assert.Equal(t, "dependency_unavailable", ErrDependencyUnavailable)
	assert.Equal(t, 8<<20, IngestMaxBodyBytes)
	assert.Equal(t, "Idempotency-Key", HeaderIdempotencyKey)
	assert.Equal(t, "seq", reflectFieldJSON(t, OfferView{}, "Seq"))
	assert.Equal(t, "viewport", MsgViewport)
	assert.Equal(t, "positions", MsgPositions)
	assert.Equal(t, "ride_event", MsgRideEvent)
	assert.Equal(t, 35, PauseDefaultSeconds)
	assert.Equal(t, 60, PauseMaxSeconds)
}

func TestErrorResponseJSON(t *testing.T) {
	b, err := json.Marshal(ErrorResponse{Error: ErrUnauthorized, Message: "no token"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"error":"unauthorized","message":"no token"}`, string(b))
}

func reflectFieldJSON(t *testing.T, v any, field string) string {
	t.Helper()
	f, ok := reflect.TypeOf(v).FieldByName(field)
	require.True(t, ok)
	return strings.Split(f.Tag.Get("json"), ",")[0]
}
