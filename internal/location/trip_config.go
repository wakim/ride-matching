package location

import (
	"errors"
	"fmt"

	"ridematching/internal/platform/config"
)

const (
	defaultGeofenceRadiusM   = 50.0
	defaultGeofenceMaxSpeed  = 5.0
	defaultGeofenceReadings  = 2
	defaultMaxPlausibleSpeed = 150.0
)

// TripConfig holds the processor's geofence/plausibility knobs (config.md).
type TripConfig struct {
	RadiusM         float64 // GEOFENCE_RADIUS_M
	MaxSpeedKmh     float64 // GEOFENCE_MAX_SPEED_KMH
	Readings        int     // GEOFENCE_READINGS
	MaxPlausibleKmh float64 // MAX_PLAUSIBLE_SPEED_KMH
}

// LoadTripConfig reads the processor-specific variables via config.Reader.
func LoadTripConfig() (TripConfig, error) {
	r := config.NewReader()
	c := TripConfig{
		RadiusM:         r.Float64("GEOFENCE_RADIUS_M", defaultGeofenceRadiusM),
		MaxSpeedKmh:     r.Float64("GEOFENCE_MAX_SPEED_KMH", defaultGeofenceMaxSpeed),
		Readings:        r.Int("GEOFENCE_READINGS", defaultGeofenceReadings),
		MaxPlausibleKmh: r.Float64("MAX_PLAUSIBLE_SPEED_KMH", defaultMaxPlausibleSpeed),
	}
	if err := r.Err(); err != nil {
		return c, err
	}
	var errs []error
	if c.RadiusM <= 0 {
		errs = append(errs, fmt.Errorf("config: GEOFENCE_RADIUS_M: must be > 0, got %v", c.RadiusM))
	}
	if c.MaxSpeedKmh < 0 {
		errs = append(errs, fmt.Errorf("config: GEOFENCE_MAX_SPEED_KMH: must be >= 0, got %v", c.MaxSpeedKmh))
	}
	if c.Readings < 1 {
		errs = append(errs, fmt.Errorf("config: GEOFENCE_READINGS: must be >= 1, got %d", c.Readings))
	}
	if c.MaxPlausibleKmh <= 0 {
		errs = append(errs, fmt.Errorf("config: MAX_PLAUSIBLE_SPEED_KMH: must be > 0, got %v", c.MaxPlausibleKmh))
	}
	return c, errors.Join(errs...)
}
