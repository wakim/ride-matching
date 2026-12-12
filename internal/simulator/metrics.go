package simulator

import (
	"errors"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics holds the rm_sim_* series of the simulator (task B11 metrics table).
type Metrics struct {
	TickSeconds  prometheus.Histogram
	Entities     *prometheus.GaugeVec
	IngestErrors *prometheus.CounterVec
	OSRMSeconds  *prometheus.HistogramVec
	IngestItems  *prometheus.CounterVec
	TickOverruns prometheus.Counter
	Paused       prometheus.Gauge
}

// NewMetrics registers the simulator series on reg (the admin registry, which
// already carries the service label).
func NewMetrics(reg prometheus.Registerer) *Metrics {
	return &Metrics{
		TickSeconds: registerOrReuse(reg, prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "rm_sim_tick_seconds",
			Help:    "Duration of a full simulator tick (movement, batch and send, including retries).",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10},
		})),
		Entities: registerOrReuse(reg, prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "rm_sim_entities",
			Help: "Active entities of this pod by kind and state.",
		}, []string{"kind", "state"})),
		IngestErrors: registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_sim_ingest_errors_total",
			Help: "Failed sends to Ingest by reason.",
		}, []string{"reason"})),
		OSRMSeconds: registerOrReuse(reg, prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "rm_sim_osrm_seconds",
			Help:    "Latency of OSRM calls by endpoint and result.",
			Buckets: prometheus.DefBuckets,
		}, []string{"endpoint", "result"})),
		IngestItems: registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_sim_ingest_items_total",
			Help: "Items accepted or rejected by Ingest.",
		}, []string{"result"})),
		TickOverruns: registerOrReuse(reg, prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_sim_tick_overruns_total",
			Help: "Ticks that took longer than SIM_TICK_MS.",
		})),
		Paused: registerOrReuse(reg, prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "rm_sim_paused",
			Help: "1 while the simulation is paused.",
		})),
	}
}

// registerOrReuse registers c and returns the existing collector when the
// same metric is already registered (multiple metrics sets share a registry
// in tests).
func registerOrReuse[C prometheus.Collector](reg prometheus.Registerer, c C) C {
	if reg == nil {
		return c
	}
	if err := reg.Register(c); err != nil {
		var already prometheus.AlreadyRegisteredError
		if errors.As(err, &already) {
			if existing, ok := already.ExistingCollector.(C); ok {
				return existing
			}
		}
	}
	return c
}
