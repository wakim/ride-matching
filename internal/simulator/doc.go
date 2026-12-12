// Package simulator is the GPS simulator (task B11): it moves cars and
// passengers through the streets of Rio, sends one batch of positions per
// tick to Location Ingest and serves the control API under /v1/sim.
//
// Sharding is id % SIM_REPLICAS == ordinal (CHANGES.md C22), so every entity
// belongs to exactly one pod and its positions stay ordered all the way to
// Kafka. The simulated clock is SIM_EPOCH_MS + (now_ms-SIM_EPOCH_MS)*TIME_WARP
// (C23). Ride following lives in rides*.go (B12) behind the RideTracker
// interface of tracker.go; until then NoopTracker only cruises around.
package simulator
