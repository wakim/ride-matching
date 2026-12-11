package api

import (
	"encoding/json"

	"ridematching/internal/contracts/events"
)

// WebSocket message discriminators (field "t").
const (
	MsgViewport  = "viewport"
	MsgPing      = "ping"
	MsgHello     = "hello"
	MsgPositions = "positions"
	MsgRideEvent = "ride_event"
	MsgPong      = "pong"
)

type ClientMessage struct {
	T    string      `json:"t"`
	BBox *[4]float64 `json:"bbox,omitempty"` // [minLng, minLat, maxLng, maxLat]
}

type HelloMessage struct {
	T            string `json:"t"`
	Pod          string `json:"pod"`
	ServerTimeMs int64  `json:"server_time_ms"`
}

// PositionItem uses the full entity_id as ID (C21).
type PositionItem struct {
	ID       string  `json:"id"`
	Lat      float64 `json:"lat"`
	Lng      float64 `json:"lng"`
	Heading  float64 `json:"heading"`
	SpeedKmh float64 `json:"speed_kmh"`
	RideID   string  `json:"ride_id,omitempty"`
	Phase    string  `json:"phase,omitempty"`
}

type PositionsMessage struct {
	T       string         `json:"t"`
	TsMs    int64          `json:"ts_ms"`
	Items   []PositionItem `json:"items"`
	Removed []string       `json:"removed"`
	Full    bool           `json:"full"`
}

// MarshalJSON guarantees items and removed are [] rather than null.
func (m PositionsMessage) MarshalJSON() ([]byte, error) {
	type alias PositionsMessage
	if m.Items == nil {
		m.Items = []PositionItem{}
	}
	if m.Removed == nil {
		m.Removed = []string{}
	}
	return json.Marshal(alias(m))
}

type RideEventMessage struct {
	T     string          `json:"t"`
	Event events.Envelope `json:"event"`
}

type PongMessage struct {
	T string `json:"t"`
}
