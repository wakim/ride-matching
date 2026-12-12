package ingest

import "github.com/prometheus/client_golang/prometheus"

// Label values of the rm_ingest_* metrics.
const (
	metricResultAccepted = "accepted"
	metricResultRejected = "rejected"
	metricResultOK       = "ok"
	metricResultError    = "error"
)

// Metrics are the rm_ingest_* metrics. They are registered on the registerer
// of the admin server, which applies the service label.
type Metrics struct {
	Items           *prometheus.CounterVec
	Rejected        *prometheus.CounterVec
	Batches         *prometheus.CounterVec
	BatchSize       prometheus.Histogram
	ProduceDuration *prometheus.HistogramVec
	RequestDuration *prometheus.HistogramVec
}

// NewMetrics creates and registers the ingest metrics.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		Items: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_ingest_items_total",
			Help: "Location items by result.",
		}, []string{"result"}),
		Rejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_ingest_rejected_total",
			Help: "Rejected location items by reason.",
		}, []string{"reason"}),
		Batches: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_ingest_batches_total",
			Help: "Location batches by HTTP status code.",
		}, []string{"code"}),
		BatchSize: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "rm_ingest_batch_size",
			Help:    "Items per location batch.",
			Buckets: []float64{1, 10, 50, 100, 250, 500, 1000, 2500, 5000},
		}),
		ProduceDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "rm_ingest_produce_duration_seconds",
			Help: "Duration of the synchronous produce of a batch.",
		}, []string{"result"}),
		RequestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "rm_ingest_request_duration_seconds",
			Help: "Total handler duration.",
		}, []string{"code"}),
	}
	reg.MustRegister(m.Items, m.Rejected, m.Batches, m.BatchSize, m.ProduceDuration, m.RequestDuration)
	return m
}
