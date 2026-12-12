package ingest

import (
	"errors"

	"ridematching/internal/contracts/events"
)

// Validate wraps events.LocationItem.Validate (F02) and converts the
// ValidationError into one of the eight rejection codes of events.md (C18).
// ok is true when the item is valid; reason is empty in that case.
func Validate(it events.LocationItem) (reason string, ok bool) {
	err := it.Validate()
	if err == nil {
		return "", true
	}
	var verr events.ValidationError
	if errors.As(err, &verr) {
		return verr.Reason, false
	}
	// LocationItem.Validate only returns ValidationError. Keep the rejection
	// list closed even if that ever changes.
	return events.RejectInvalidEntityID, false
}
