// Package relay publishes pending outbox rows to the ride-events topic.
// A single publisher is elected with a session-level Postgres advisory lock
// held on a dedicated connection; every replica still reports the backlog.
package relay
