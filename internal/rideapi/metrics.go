package rideapi

import (
	"errors"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics holds the rideapi-specific Prometheus collectors (all labeled with
// service="rideapi" by the admin registerer).
type Metrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	starts   *prometheus.CounterVec
	updates  *prometheus.CounterVec
	search   *prometheus.CounterVec
	fallback prometheus.Counter
}

// NewMetrics creates and registers the Ride API metrics.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	if reg == nil {
		reg = prometheus.NewRegistry()
	}
	return &Metrics{
		requests: registerCollector(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_rideapi_requests_total",
			Help: "Total number of Ride API HTTP requests by route and status code.",
		}, []string{"route", "code"})),
		duration: registerCollector(reg, prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "rm_rideapi_request_seconds",
			Help: "Ride API request duration in seconds by route.",
		}, []string{"route"})),
		starts: registerCollector(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_rideapi_workflow_starts_total",
			Help: "RideWorkflow starts by result.",
		}, []string{"result"})),
		updates: registerCollector(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_rideapi_updates_total",
			Help: "Temporal updates by name and result.",
		}, []string{"update", "result"})),
		search: registerCollector(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_rideapi_search_total",
			Help: "Dev ride searches by result.",
		}, []string{"result"})),
		fallback: registerCollector(reg, prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_rideapi_trip_fallback_total",
			Help: "Manual completions that used the haversine/updated_at fallback.",
		})),
	}
}

func registerCollector[C prometheus.Collector](reg prometheus.Registerer, c C) C {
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

func (m *Metrics) observeRequest(route string, code int, d time.Duration) {
	m.requests.WithLabelValues(route, strconv.Itoa(code)).Inc()
	m.duration.WithLabelValues(route).Observe(d.Seconds())
}

func (m *Metrics) observeStart(result string) {
	m.starts.WithLabelValues(result).Inc()
}

func (m *Metrics) observeUpdate(name, result string) {
	m.updates.WithLabelValues(name, result).Inc()
}

func (m *Metrics) observeSearch(result string) {
	m.search.WithLabelValues(result).Inc()
}

func (m *Metrics) observeFallback() {
	m.fallback.Inc()
}
