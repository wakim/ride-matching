package events

// Kafka names from docs/contracts/kafka.md.
const (
	TopicLocations     = "locations"
	TopicRideEvents    = "ride-events"
	TopicRideEventsDLQ = "ride-events.dlq"

	PartitionsLocations  = 12
	PartitionsRideEvents = 12

	HeaderEventID     = "event_id"
	HeaderType        = "type"
	HeaderTraceparent = "traceparent"
	HeaderError       = "error"

	GroupProcessor = "processor"
)

// GatewayGroup is the per-pod consumer group of a StatefulSet Gateway (C20).
func GatewayGroup(podName string) string { return "gateway-" + podName }

// Subject is the Schema Registry subject of a topic value: "<topic>-value"
// (kafka.md).
func Subject(topic string) string { return topic + "-value" }

// Schema Registry subjects of the domain topics (kafka.md).
var (
	SubjectLocationsValue  = Subject(TopicLocations)
	SubjectRideEventsValue = Subject(TopicRideEvents)
)
