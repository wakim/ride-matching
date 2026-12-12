package gateway

import "bytes"

const (
	kindPrefix  = `{"t":"`
	pongMessage = `{"t":"pong"}`
)

// rideEventMessage builds {"t":"ride_event","event":<raw envelope>} without
// re-encoding the envelope, so every client receives exactly the bytes that
// came from Kafka.
func rideEventMessage(raw []byte) []byte {
	head := `{"t":"ride_event","event":`
	msg := make([]byte, 0, len(head)+len(raw)+1)
	msg = append(msg, head...)
	msg = append(msg, raw...)
	msg = append(msg, '}')
	return msg
}

// messageKind extracts the "t" discriminator of an already marshaled server
// message for the messages_sent metric. Every server message starts with
// {"t":"<kind>" because the structs declare T first.
func messageKind(raw []byte) string {
	if !bytes.HasPrefix(raw, []byte(kindPrefix)) {
		return "unknown"
	}
	rest := raw[len(kindPrefix):]
	end := bytes.IndexByte(rest, '"')
	if end < 0 {
		return "unknown"
	}
	return string(rest[:end])
}
