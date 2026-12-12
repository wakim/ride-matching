package rideapi

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"ridematching/internal/contracts/ride"
	"ridematching/internal/platform/config"
)

const (
	defaultOfferTimeoutS = 10
	defaultMaxRounds     = 5
	defaultArrivalWaitS  = 300
)

var defaultRadii = []float64{1000, 2000, 3000, 5000, 8000}

// LoadTiming builds ride.Timing from the Ride API environment. Durations are
// divided by TIME_WARP; the round backoff uses ride.RoundBackoffBase / warp
// (C09). Invalid values are startup errors: the process must not start.
func LoadTiming(lookup config.LookupFunc, timeWarp int) (ride.Timing, error) {
	if timeWarp < 1 {
		return ride.Timing{}, fmt.Errorf("rideapi: TIME_WARP must be an integer >= 1, got %d", timeWarp)
	}
	r := config.NewReaderFrom(lookup)
	offerS := r.Int("OFFER_TIMEOUT_S", defaultOfferTimeoutS)
	maxRounds := r.Int("MAX_ROUNDS", defaultMaxRounds)
	arrivalS := r.Int("ARRIVAL_WAIT_S", defaultArrivalWaitS)
	radii, err := searchRadii(lookup)
	if err != nil {
		return ride.Timing{}, err
	}
	if err := r.Err(); err != nil {
		return ride.Timing{}, err
	}
	if offerS <= 0 || arrivalS <= 0 || maxRounds <= 0 {
		return ride.Timing{}, fmt.Errorf("rideapi: OFFER_TIMEOUT_S, ARRIVAL_WAIT_S and MAX_ROUNDS must be > 0")
	}

	warp := time.Duration(timeWarp)
	return ride.Timing{
		OfferTimeout: time.Duration(offerS) * time.Second / warp,
		MaxRounds:    maxRounds,
		SearchRadiiM: radii,
		ArrivalWait:  time.Duration(arrivalS) * time.Second / warp,
		ArrivalTolM:  ride.ArrivalTolM,
		RoundBackoff: ride.RoundBackoffBase / warp,
	}, nil
}

func searchRadii(lookup config.LookupFunc) ([]float64, error) {
	raw, ok := lookup("SEARCH_RADII_M")
	if !ok {
		return append([]float64(nil), defaultRadii...), nil
	}
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("rideapi: SEARCH_RADII_M must not be empty")
	}
	parts := strings.Split(raw, ",")
	radii := make([]float64, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("rideapi: SEARCH_RADII_M has an empty radius")
		}
		f, err := strconv.ParseFloat(part, 64)
		if err != nil || f <= 0 {
			return nil, fmt.Errorf("rideapi: SEARCH_RADII_M: invalid radius %q", part)
		}
		radii = append(radii, f)
	}
	return radii, nil
}
