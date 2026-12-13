package kafkax

import (
	"errors"

	"github.com/prometheus/client_golang/prometheus"
)

// SchemaMetrics holds the rm_kafka_schema_* collectors. The service label is
// added by the admin registerer (httpx.NewAdmin).
type SchemaMetrics struct {
	Invalid    *prometheus.CounterVec
	Registered *prometheus.GaugeVec
}

// NewSchemaMetrics creates and registers the schema collectors on reg.
func NewSchemaMetrics(reg prometheus.Registerer) *SchemaMetrics {
	if reg == nil {
		reg = prometheus.NewRegistry()
	}
	return &SchemaMetrics{
		Invalid: registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_kafka_schema_invalid_total",
			Help: "Records rejected by the Schema Registry validation, by topic.",
		}, []string{"topic"})),
		Registered: registerOrReuse(reg, prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "rm_kafka_schema_registered",
			Help: "1 when the subject schema is registered, by subject.",
		}, []string{"subject"})),
	}
}

func (m *SchemaMetrics) addInvalid(topic string) {
	if m == nil {
		return
	}
	m.Invalid.WithLabelValues(topic).Inc()
}

func (m *SchemaMetrics) setRegistered(subject string) {
	if m == nil {
		return
	}
	m.Registered.WithLabelValues(subject).Set(1)
}

// registerOrReuse registers c and returns the existing collector when an equal
// one is already registered in reg.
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
