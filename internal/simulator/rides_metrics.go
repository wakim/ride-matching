package simulator

import (
	"github.com/prometheus/client_golang/prometheus"
)

// RideMetrics holds the rm_sim_* series of the ride follower (task B12). The
// service label is added by the admin registerer that wraps reg.
type RideMetrics struct {
	RideEvents         *prometheus.CounterVec
	RidesTracked       *prometheus.GaugeVec
	Conflicts          prometheus.Counter
	RecoveredRides     *prometheus.GaugeVec
	RecoverySeconds    prometheus.Gauge
	FollowLookupErrors prometheus.Counter
}

// newRideMetrics registers the B12 series on reg and returns them. As with
// NewMetrics, an already registered series is reused.
func newRideMetrics(reg prometheus.Registerer) *RideMetrics {
	return &RideMetrics{
		RideEvents: registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_sim_ride_events_total",
			Help: "ride-events seen by this simulator by type and result.",
		}, []string{"type", "result"})),
		RidesTracked: registerOrReuse(reg, prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "rm_sim_rides_tracked",
			Help: "Active rides followed by this pod by phase.",
		}, []string{"phase"})),
		Conflicts: registerOrReuse(reg, prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_sim_ride_conflicts_total",
			Help: "DriverAssigned events for a car already on another active ride.",
		})),
		RecoveredRides: registerOrReuse(reg, prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "rm_sim_recovered_rides",
			Help: "Rides reconstructed from the snapshot on the last boot by phase.",
		}, []string{"phase"})),
		RecoverySeconds: registerOrReuse(reg, prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "rm_sim_recovery_seconds",
			Help: "Duration of the last boot recovery in seconds.",
		})),
		FollowLookupErrors: registerOrReuse(reg, prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rm_sim_follow_lookup_errors_total",
			Help: "GEOPOS failures while looking up remote cars followed by this pod.",
		})),
	}
}
