// Package faults implements the runtime fault registry behind the Ride API
// dev endpoints. It is safe for concurrent use and a no-op while empty: the
// hot path only loads an immutable snapshot and checks its length, so a
// service with no faults pays no allocation and no lock.
package faults
