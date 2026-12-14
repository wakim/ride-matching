package location

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"ridematching/internal/contracts/events"
)

// decodedItem is a validated locations record plus its GEO member (the part
// of entity_id after "driver:"/"passenger:") and the trace context extracted
// from its Kafka record.
type decodedItem struct {
	events.LocationItem
	member   string
	traceCtx context.Context
}

// decode parses a locations value and applies the minimal validation the
// Processor needs: entity_id must be driver:<int> or passenger:<int> and kind
// must match its prefix (events.md). Ingest validates everything else.
func decode(value []byte) (decodedItem, error) {
	var it events.LocationItem
	if err := json.Unmarshal(value, &it); err != nil {
		return decodedItem{}, fmt.Errorf("locations: decode JSON: %w", err)
	}
	kind, _, err := events.ParseEntityID(it.EntityID)
	if err != nil {
		return decodedItem{}, err
	}
	if kind != it.Kind {
		return decodedItem{}, fmt.Errorf("locations: kind %q does not match entity_id %q", it.Kind, it.EntityID)
	}
	member, ok := strings.CutPrefix(it.EntityID, string(it.Kind)+":")
	if !ok {
		return decodedItem{}, fmt.Errorf("locations: entity_id %q without %q prefix", it.EntityID, it.Kind)
	}
	return decodedItem{LocationItem: it, member: member}, nil
}
