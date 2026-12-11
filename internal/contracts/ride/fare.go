package ride

import "math"

// Fare constants of temporal.md#activities.
const (
	FareBaseCents   = 500
	FarePerKmCents  = 250
	FarePerMinCents = 40
)

// Fare computes the fare in cents: base + round(dist/1000*250) + round(dur/60*40).
func Fare(distM, durS float64) int {
	return FareBaseCents +
		int(math.Round(distM/1000*FarePerKmCents)) +
		int(math.Round(durS/60*FarePerMinCents))
}
