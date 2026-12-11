package api

import (
	"encoding/json"

	"ridematching/internal/contracts/events"
)

// LocationBatch is POST /v1/locations.
type LocationBatch struct {
	Items []events.LocationItem `json:"items"`
}

type ItemRejection struct {
	Index  int    `json:"index"`
	Reason string `json:"reason"`
}

type LocationBatchResponse struct {
	Accepted int             `json:"accepted"`
	Rejected []ItemRejection `json:"rejected"`
}

// MarshalJSON guarantees rejected is [] rather than null when nothing failed.
func (r LocationBatchResponse) MarshalJSON() ([]byte, error) {
	type alias LocationBatchResponse
	if r.Rejected == nil {
		r.Rejected = []ItemRejection{}
	}
	return json.Marshal(alias(r))
}
