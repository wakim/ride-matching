// Package outbox implements the transactional outbox of database.md. Every
// activity that changes a ride bumps rides.version and inserts a row with the
// same version in one transaction; the Relay publishes rows with
// published_at IS NULL afterwards.
//
// CreateRide is the one exception: it inserts the ride with version=1 and
// emits RideCreated directly with NewEnvelope(..., version=1, ...), because
// BumpVersion would find no pre-existing ride.
package outbox
