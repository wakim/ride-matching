// Package kafkax wraps franz-go with the conventions of docs/contracts/kafka.md:
// acks=all, idempotent producer, 5 ms linger, Snappy, synchronous production,
// W3C trace headers, record constructors and a ride-event deduper.
package kafkax
