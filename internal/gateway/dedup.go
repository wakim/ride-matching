package gateway

import (
	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/kafkax"
)

// Dedup filters repeated ride-events by event_id and by the last version seen
// per ride (kafka.md). It wraps kafkax.Deduper, which does not expose which of
// the two rules rejected an envelope, so both are counted as duplicates.
type Dedup struct {
	d *kafkax.Deduper
}

// NewDedup creates a deduper bounded to size entries.
func NewDedup(size int) *Dedup {
	return &Dedup{d: kafkax.NewDeduper(size)}
}

// Seen reports whether env must be ignored; otherwise it records it.
func (d *Dedup) Seen(env events.Envelope) bool {
	return d.d.Seen(env)
}
