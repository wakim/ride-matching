// Package simulator is the GPS simulator (task B11): it moves cars and
// passengers through the streets of Rio, sends one batch of positions per
// tick to Location Ingest and serves the control API under /v1/sim.
//
// Sharding is id % SIM_REPLICAS == ordinal (CHANGES.md C22), so every entity
// belongs to exactly one pod and its positions stay ordered all the way to
// Kafka. The simulated clock is a monotonic segment clock (C34): between
// TIME_WARP changes it follows SIM_EPOCH_MS + (now_ms-SIM_EPOCH_MS)*TIME_WARP
// (C23), and a runtime change re-anchors it at the current sim_ts_ms before
// switching the slope. Ride following lives in rides*.go (B12) behind the RideTracker
// interface of tracker.go; until then NoopTracker only cruises around.
package simulator
