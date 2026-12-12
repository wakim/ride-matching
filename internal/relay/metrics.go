package relay

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics holds every rm_relay_* collector. The registerer passed to
// NewMetrics is the admin's, which already adds the service label.
type Metrics struct {
	isLeader        prometheus.Gauge
	leaderChanges   *prometheus.CounterVec
	published       *prometheus.CounterVec
	errors          *prometheus.CounterVec
	pendingRows     prometheus.Gauge
	oldestPending   prometheus.Gauge
	batchSize       prometheus.Histogram
	publishDuration prometheus.Histogram
}

// NewMetrics creates and registers the relay collectors.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		isLeader: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "rm_relay_is_leader",
			Help: "1 if this pod holds the advisory lock and is publishing.",
		}),
		leaderChanges: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_relay_leader_changes_total",
			Help: "Leadership transitions by transition.",
		}, []string{"transition"}),
		published: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_relay_published_total",
			Help: "Events published with an ack, including duplicates.",
		}, []string{"type"}),
		errors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_relay_errors_total",
			Help: "Failures by stage.",
		}, []string{"stage"}),
		pendingRows: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "rm_relay_pending_rows",
			Help: "Outbox rows not published yet, from any replica.",
		}),
		oldestPending: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "rm_relay_oldest_pending_seconds",
			Help: "Age of the oldest unpublished outbox row, from any replica.",
		}),
		batchSize: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "rm_relay_batch_size",
			Help:    "Number of rows in a published batch.",
			Buckets: []float64{1, 10, 50, 100, 200, 500, 1000},
		}),
		publishDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "rm_relay_publish_duration_seconds",
			Help:    "Duration of produce plus mark of a batch.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
		}),
	}
	reg.MustRegister(
		m.isLeader,
		m.leaderChanges,
		m.published,
		m.errors,
		m.pendingRows,
		m.oldestPending,
		m.batchSize,
		m.publishDuration,
	)
	return m
}

func (m *Metrics) setLeader(v bool) {
	if v {
		m.isLeader.Set(1)
		return
	}
	m.isLeader.Set(0)
}

func (m *Metrics) leaderChange(transition string) {
	m.leaderChanges.WithLabelValues(transition).Inc()
}

func (m *Metrics) addPublished(eventType string, n int) {
	m.published.WithLabelValues(eventType).Add(float64(n))
}

func (m *Metrics) addError(stage string) {
	m.errors.WithLabelValues(stage).Inc()
}

func (m *Metrics) stats(pending int64, oldestSeconds float64) {
	m.pendingRows.Set(float64(pending))
	m.oldestPending.Set(oldestSeconds)
}

func (m *Metrics) observeBatch(size int) {
	m.batchSize.Observe(float64(size))
}

func (m *Metrics) observeDuration(d time.Duration) {
	m.publishDuration.Observe(d.Seconds())
}
