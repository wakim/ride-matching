package events

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validItem() LocationItem {
	return LocationItem{
		EntityID: "driver:42", Kind: KindDriver, Seq: 1832,
		Lat: -22.97112, Lng: -43.18221, SpeedKmh: 38.5, Heading: 174,
		SimTsMs: 1765400000000, SentAtMs: 1765399990000,
		RideID: "ride-1", Phase: PhaseTrip,
	}
}

func TestValidate(t *testing.T) {
	require.NoError(t, validItem().Validate())

	tests := []struct {
		name   string
		mutate func(*LocationItem)
		want   string
	}{
		{"invalid entity id", func(it *LocationItem) { it.EntityID = "taxi:42" }, RejectInvalidEntityID},
		{"entity id zero", func(it *LocationItem) { it.EntityID = "driver:0" }, RejectInvalidEntityID},
		{"kind mismatch", func(it *LocationItem) { it.Kind = KindPassenger }, RejectKindMismatch},
		{"seq zero", func(it *LocationItem) { it.Seq = 0 }, RejectInvalidSeq},
		{"seq negative", func(it *LocationItem) { it.Seq = -1 }, RejectInvalidSeq},
		{"outside area", func(it *LocationItem) { it.Lat = -20 }, RejectOutsideArea},
		{"nan lat", func(it *LocationItem) { it.Lat = math.NaN() }, RejectOutsideArea},
		{"inf lng", func(it *LocationItem) { it.Lng = math.Inf(1) }, RejectOutsideArea},
		{"negative speed", func(it *LocationItem) { it.SpeedKmh = -1 }, RejectInvalidSpeed},
		{"nan speed", func(it *LocationItem) { it.SpeedKmh = math.NaN() }, RejectInvalidSpeed},
		{"heading too high", func(it *LocationItem) { it.Heading = 361 }, RejectInvalidHeading},
		{"negative heading", func(it *LocationItem) { it.Heading = -0.1 }, RejectInvalidHeading},
		{"nan heading", func(it *LocationItem) { it.Heading = math.NaN() }, RejectInvalidHeading},
		{"invalid phase", func(it *LocationItem) { it.Phase = "cruising" }, RejectInvalidPhase},
		{"phase without ride", func(it *LocationItem) { it.RideID = "" }, RejectInvalidPhase},
		{"ride without phase", func(it *LocationItem) { it.Phase = "" }, RejectRideIDWithoutPhase},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			it := validItem()
			tt.mutate(&it)
			err := it.Validate()
			require.Error(t, err)
			assert.Equal(t, tt.want, err.Error())
			var ve ValidationError
			require.ErrorAs(t, err, &ve)
			assert.Equal(t, tt.want, ve.Reason)
		})
	}

	// Boundary values are accepted.
	it := validItem()
	it.Heading, it.SpeedKmh, it.Lat, it.Lng = 360, 0, -23.08, -43.80
	require.NoError(t, it.Validate())
}

func TestParseEntityIDAndEntityID(t *testing.T) {
	assert.Equal(t, "driver:42", EntityID(KindDriver, 42))
	assert.Equal(t, "passenger:7", EntityID(KindPassenger, 7))
	for _, s := range []string{"driver:42", "passenger:7"} {
		kind, id, err := ParseEntityID(s)
		require.NoError(t, err)
		assert.Equal(t, EntityID(kind, id), s)
	}
	for _, bad := range []string{"", "driver", ":42", "driver:", "driver:0", "driver:-1", "driver:abc", "taxi:42", "driver:1:2"} {
		_, _, err := ParseEntityID(bad)
		require.Error(t, err, "ParseEntityID(%q)", bad)
	}
}

func TestKafkaNames(t *testing.T) {
	assert.Equal(t, "locations", TopicLocations)
	assert.Equal(t, "ride-events", TopicRideEvents)
	assert.Equal(t, "ride-events.dlq", TopicRideEventsDLQ)
	assert.Equal(t, 12, PartitionsLocations)
	assert.Equal(t, 12, PartitionsRideEvents)
	assert.Equal(t, "processor", GroupProcessor)
	assert.Equal(t, "gateway-gateway-0", GatewayGroup("gateway-0"))
}
