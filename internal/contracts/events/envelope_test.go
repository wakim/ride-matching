package events

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loadTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return b
}

func TestEnvelopeTestdataRoundTrip(t *testing.T) {
	require.Len(t, AllTypes, 13)
	for _, eventType := range AllTypes {
		t.Run(string(eventType), func(t *testing.T) {
			original := loadTestdata(t, string(eventType)+".json")
			var env Envelope
			require.NoError(t, json.Unmarshal(original, &env))
			assert.Equal(t, eventType, env.Type)
			assert.NotEmpty(t, env.EventID)
			assert.NotEmpty(t, env.RideID)
			assert.Positive(t, env.Version)

			payload, err := DecodePayload(env)
			require.NoError(t, err)
			assert.Equal(t, eventType, payload.EventType())

			got, err := json.Marshal(env)
			require.NoError(t, err)
			assert.JSONEq(t, string(original), string(got))
			assert.NotContains(t, string(got), "null")
		})
	}
}

func TestAllTypesOrder(t *testing.T) {
	assert.Equal(t, []EventType{
		TypeRideCreated, TypeDriverOffered, TypeOfferExpired, TypeOfferRejected,
		TypeDriverAssigned, TypeDriverArrived, TypeTripStarted, TypeTripCompleted,
		TypeRideCancelled, TypeRideModeChanged, TypePassengerNoShow,
		TypeNoDriverFound, TypePaymentCaptured,
	}, AllTypes)
}

func TestNewEnvelopeAndDecode(t *testing.T) {
	occurred := time.Date(2026, 12, 10, 21, 0, 0, 123456789, time.FixedZone("x", 3*3600))
	env, err := NewEnvelope("evt-1", "ride-1", 3, occurred,
		DriverOffered{OfferID: "ride-1:3", DriverID: 42, Seq: 3, Round: 2,
			ExpiresAt: time.Date(2026, 12, 10, 21, 0, 10, 0, time.UTC), DistanceM: 842.5})
	require.NoError(t, err)
	assert.Equal(t, TypeDriverOffered, env.Type)
	assert.Equal(t, occurred.UTC().Truncate(time.Millisecond), env.OccurredAt)

	var p DriverOffered
	require.NoError(t, Decode(env, &p))
	assert.Equal(t, 3, p.Seq)
	assert.Equal(t, 842.5, p.DistanceM)
	assert.Equal(t, "ride-1:3", p.OfferID)

	var wrong RideCreated
	err = Decode(env, &wrong)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expected RideCreated, got DriverOffered")

	_, err = NewEnvelope("e", "r", 1, occurred, nil)
	require.Error(t, err)
}

func TestDecodePayloadUnknownAndBadJSON(t *testing.T) {
	_, err := DecodePayload(Envelope{Type: "Bogus", Payload: json.RawMessage(`{}`)})
	require.Error(t, err)

	_, err = DecodePayload(Envelope{Type: TypeRideCreated, Payload: json.RawMessage(`{`)})
	require.Error(t, err)
}

func TestOptionalFieldsOmitted(t *testing.T) {
	var env Envelope
	require.NoError(t, json.Unmarshal(loadTestdata(t, "RideCancelled.json"), &env))
	canceled, err := DecodePayload(env)
	require.NoError(t, err)
	c := canceled.(*RideCancelled)
	require.NotNil(t, c.DriverID)

	c.DriverID = nil
	env.Payload, err = json.Marshal(c)
	require.NoError(t, err)
	got, err := json.Marshal(env)
	require.NoError(t, err)
	assert.NotContains(t, string(got), `"driver_id"`)
	assert.NotContains(t, string(got), "null")

	// Every serialized testdata envelope is free of nulls.
	for _, eventType := range AllTypes {
		var e Envelope
		require.NoError(t, json.Unmarshal(loadTestdata(t, string(eventType)+".json"), &e))
		b, err := json.Marshal(e)
		require.NoError(t, err)
		assert.False(t, strings.Contains(string(b), "null"), "%s contains null", eventType)
	}
}

func TestLocationItemTestdata(t *testing.T) {
	for _, name := range []string{"LocationItem.json", "LocationItem_no_ride.json"} {
		t.Run(name, func(t *testing.T) {
			original := loadTestdata(t, name)
			var it LocationItem
			require.NoError(t, json.Unmarshal(original, &it))
			require.NoError(t, it.Validate())
			got, err := json.Marshal(it)
			require.NoError(t, err)
			assert.JSONEq(t, string(original), string(got))
			assert.NotContains(t, string(got), "null")
		})
	}

	original := string(loadTestdata(t, "LocationItem_no_ride.json"))
	assert.NotContains(t, original, "ride_id")
	assert.NotContains(t, original, "phase")

	var it LocationItem
	require.NoError(t, json.Unmarshal(loadTestdata(t, "LocationItem.json"), &it))
	assert.Equal(t, PhaseTrip, it.Phase)
	assert.NotEmpty(t, it.RideID)
}

func TestOfferIDHelpers(t *testing.T) {
	assert.Equal(t, "r:3", OfferID("r", 3))
	rideID, seq, err := ParseOfferID("0b7c:3")
	require.NoError(t, err)
	assert.Equal(t, "0b7c", rideID)
	assert.Equal(t, 3, seq)
	for _, bad := range []string{"", "r", "r:0", "r:-1", "r:x", "r:1:2"} {
		_, _, err := ParseOfferID(bad)
		require.Error(t, err, "ParseOfferID(%q)", bad)
	}
}
