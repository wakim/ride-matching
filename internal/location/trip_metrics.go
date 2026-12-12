package location

import "github.com/prometheus/client_golang/prometheus"

// tripMetrics holds the trip/Update metrics of the Location Processor. The
// service label is added by the admin's Registerer wrapper.
type tripMetrics struct {
	Items          *prometheus.CounterVec
	Results        *prometheus.CounterVec
	Init           *prometheus.CounterVec
	StateLost      prometheus.Counter
	Updates        *prometheus.CounterVec
	UpdateRetries  *prometheus.CounterVec
	UpdateDuration *prometheus.HistogramVec
	ScriptDuration prometheus.Histogram
}

func newTripMetrics(reg prometheus.Registerer) *tripMetrics {
	if reg == nil {
		reg = prometheus.NewRegistry()
	}
	return &tripMetrics{
		Items: registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_processor_trip_items_total",
			Help: "Location items received by the trip handler (applied or ignored).",
		}, []string{"result"})),
		Results: registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_processor_trip_results_total",
			Help: "Results returned by apply_trip_position.lua, by code.",
		}, []string{"code"})),
		Init: registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_processor_trip_init_total",
			Help: "Trip hash initializations, by result and phase.",
		}, []string{"result", "phase"})),
		StateLost: registerOrReuse(reg, prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_processor_trip_state_lost_total",
			Help: "Hash missing with phase=trip: partial distance was lost.",
		})),
		Updates: registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_processor_updates_total",
			Help: "arrived/complete Updates, by update and result.",
		}, []string{"update", "result"})),
		UpdateRetries: registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_processor_update_retries_total",
			Help: "Transient retries of an Update call, by update.",
		}, []string{"update"})),
		UpdateDuration: registerOrReuse(reg, prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "rm_processor_update_duration_seconds",
			Help:    "Latency of each Update call.",
			Buckets: durationBuckets,
		}, []string{"update"})),
		ScriptDuration: registerOrReuse(reg, prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "rm_processor_trip_script_duration_seconds",
			Help:    "Latency of apply_trip_position.lua (EVALSHA).",
			Buckets: durationBuckets,
		})),
	}
}
