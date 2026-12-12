package activities

import (
	"math"

	"ridematching/internal/contracts/ride"
)

// Fare is the pure fare formula of temporal.md#activities. Invalid inputs
// (negative or NaN) are treated as zero, so each term is non-negative and
// math.Round rounds half away from zero.
func Fare(distM, durS float64) int {
	if distM < 0 || math.IsNaN(distM) {
		distM = 0
	}
	if durS < 0 || math.IsNaN(durS) {
		durS = 0
	}
	return ride.FareBaseCents +
		int(math.Round(distM/1000*ride.FarePerKmCents)) +
		int(math.Round(durS/60*ride.FarePerMinCents))
}
