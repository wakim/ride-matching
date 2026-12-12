package gateway

import "github.com/prometheus/client_golang/prometheus"

// Metrics holds the rm_gateway_* collectors. The service label is added by the
// httpx Registerer.
type Metrics struct {
	Connections      prometheus.Gauge
	ConnectionsTotal prometheus.Counter
	MessagesSent     *prometheus.CounterVec
	ClientMessages   *prometheus.CounterVec
	Dropped          *prometheus.CounterVec
	SlowClientCloses *prometheus.CounterVec
	RideEvents       *prometheus.CounterVec
	LocationRecords  prometheus.Counter
	BadMessages      *prometheus.CounterVec
	Entities         prometheus.Gauge
	PushDuration     prometheus.Histogram
	PushItems        prometheus.Histogram
}

// NewMetrics creates and registers the Gateway metrics on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		Connections: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "rm_gateway_connections",
			Help: "Open WebSockets.",
		}),
		ConnectionsTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_gateway_connections_total",
			Help: "Accepted WebSocket connections.",
		}),
		MessagesSent: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_gateway_messages_sent_total",
			Help: "Messages written to clients.",
		}, []string{"t"}),
		ClientMessages: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_gateway_client_messages_total",
			Help: "Messages received from clients.",
		}, []string{"t", "result"}),
		Dropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_gateway_dropped_total",
			Help: "Sends dropped because the client is slow.",
		}, []string{"kind"}),
		SlowClientCloses: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_gateway_slow_client_closes_total",
			Help: "Connections closed because the client is slow.",
		}, []string{"reason"}),
		RideEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_gateway_ride_events_total",
			Help: "Ride events consumed.",
		}, []string{"result"}),
		LocationRecords: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_gateway_location_records_total",
			Help: "Location records consumed.",
		}),
		BadMessages: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_gateway_bad_messages_total",
			Help: "Messages that do not decode.",
		}, []string{"topic"}),
		Entities: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "rm_gateway_entities",
			Help: "Entities in the position Store.",
		}),
		PushDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "rm_gateway_push_duration_seconds",
			Help:    "Duration of one positions push tick.",
			Buckets: prometheus.DefBuckets,
		}),
		PushItems: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "rm_gateway_push_items",
			Help:    "Items per positions message.",
			Buckets: []float64{0, 1, 5, 10, 50, 100, 200, 500, 1000},
		}),
	}
	reg.MustRegister(
		m.Connections,
		m.ConnectionsTotal,
		m.MessagesSent,
		m.ClientMessages,
		m.Dropped,
		m.SlowClientCloses,
		m.RideEvents,
		m.LocationRecords,
		m.BadMessages,
		m.Entities,
		m.PushDuration,
		m.PushItems,
	)
	return m
}
