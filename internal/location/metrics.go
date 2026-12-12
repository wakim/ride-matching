package location

import (
	"errors"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics holds the rm_processor_* metrics of the Location Processor.
type Metrics struct {
	Records            *prometheus.CounterVec
	BadMessages        prometheus.Counter
	BatchDuration      prometheus.Histogram
	BatchRecords       prometheus.Histogram
	PartitionDuration  prometheus.Histogram
	BatchRetries       prometheus.Counter
	Lag                *prometheus.GaugeVec
	CommitErrors       prometheus.Counter
	FetchErrors        prometheus.Counter
	GeoWrites          *prometheus.CounterVec
	PartitionsAssigned prometheus.Gauge
	Rebalances         *prometheus.CounterVec
}

var durationBuckets = []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60}

// NewMetrics creates and registers the processor metrics. Registering the
// same collector twice (for example two Processors sharing a registry)
// returns the collector already registered instead of panicking.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	if reg == nil {
		reg = prometheus.NewRegistry()
	}
	return &Metrics{
		Records: registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_processor_records_total",
			Help: "Location records decoded (ok) or discarded (bad).",
		}, []string{"result"})),
		BadMessages: registerOrReuse(reg, prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_processor_bad_messages_total",
			Help: "Location messages that do not decode or validate.",
		})),
		BatchDuration: registerOrReuse(reg, prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "rm_processor_batch_duration_seconds",
			Help:    "Duration of a batch from poll to commit.",
			Buckets: durationBuckets,
		})),
		BatchRecords: registerOrReuse(reg, prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "rm_processor_batch_records",
			Help:    "Records per polled batch.",
			Buckets: []float64{1, 10, 100, 500, 1000, 2500, 5000},
		})),
		PartitionDuration: registerOrReuse(reg, prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "rm_processor_partition_duration_seconds",
			Help:    "Duration of processing one partition batch, including retries.",
			Buckets: durationBuckets,
		})),
		BatchRetries: registerOrReuse(reg, prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_processor_batch_retries_total",
			Help: "Partition retries due to a transient error.",
		})),
		Lag: registerOrReuse(reg, prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "rm_processor_lag_records",
			Help: "Records behind the high watermark, per partition.",
		}, []string{"partition"})),
		CommitErrors: registerOrReuse(reg, prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_processor_commit_errors_total",
			Help: "Offset commit failures.",
		})),
		FetchErrors: registerOrReuse(reg, prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_processor_fetch_errors_total",
			Help: "Kafka fetch errors.",
		})),
		GeoWrites: registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_processor_geo_writes_total",
			Help: "GEO/last_seen members written, per Valkey key.",
		}, []string{"key"})),
		PartitionsAssigned: registerOrReuse(reg, prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "rm_processor_partitions_assigned",
			Help: "Partitions assigned to this pod.",
		})),
		Rebalances: registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_processor_rebalances_total",
			Help: "Rebalance events.",
		}, []string{"event"})),
	}
}

// registerOrReuse registers c and returns the existing collector when an
// equal one is already registered in reg.
func registerOrReuse[C prometheus.Collector](reg prometheus.Registerer, c C) C {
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
