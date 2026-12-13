package api

// SimConfig is the simulator control state stored in sim:config.
type SimConfig struct {
	Paused           bool    `json:"paused"`
	SpeedKmh         float64 `json:"speed_kmh"`
	SpeedMode        string  `json:"speed_mode"`
	SpeedJitter      float64 `json:"speed_jitter"`
	Stops            bool    `json:"stops"`
	GPSNoiseM        float64 `json:"gps_noise_m"`
	ActiveDrivers    int     `json:"active_drivers"`
	ActivePassengers int     `json:"active_passengers"`
	TimeWarp         int     `json:"time_warp"`
}

// SimConfigPatch is a partial PUT: nil means "do not change".
type SimConfigPatch struct {
	Paused           *bool    `json:"paused,omitempty"`
	SpeedKmh         *float64 `json:"speed_kmh,omitempty"`
	SpeedMode        *string  `json:"speed_mode,omitempty"`
	SpeedJitter      *float64 `json:"speed_jitter,omitempty"`
	Stops            *bool    `json:"stops,omitempty"`
	GPSNoiseM        *float64 `json:"gps_noise_m,omitempty"`
	ActiveDrivers    *int     `json:"active_drivers,omitempty"`
	ActivePassengers *int     `json:"active_passengers,omitempty"`
	TimeWarp         *int     `json:"time_warp,omitempty"`
}

// Apply returns c with the non-nil fields of p replaced (merge semantics).
func (c SimConfig) Apply(p SimConfigPatch) SimConfig {
	if p.Paused != nil {
		c.Paused = *p.Paused
	}
	if p.SpeedKmh != nil {
		c.SpeedKmh = *p.SpeedKmh
	}
	if p.SpeedMode != nil {
		c.SpeedMode = *p.SpeedMode
	}
	if p.SpeedJitter != nil {
		c.SpeedJitter = *p.SpeedJitter
	}
	if p.Stops != nil {
		c.Stops = *p.Stops
	}
	if p.GPSNoiseM != nil {
		c.GPSNoiseM = *p.GPSNoiseM
	}
	if p.ActiveDrivers != nil {
		c.ActiveDrivers = *p.ActiveDrivers
	}
	if p.ActivePassengers != nil {
		c.ActivePassengers = *p.ActivePassengers
	}
	if p.TimeWarp != nil {
		c.TimeWarp = *p.TimeWarp
	}
	return c
}

// DefaultSimConfig matches config.md defaults.
func DefaultSimConfig() SimConfig {
	return SimConfig{
		Paused: false, SpeedKmh: 40, SpeedMode: "fixed", SpeedJitter: 0.15,
		Stops: false, GPSNoiseM: 4, ActiveDrivers: 500, ActivePassengers: 200, TimeWarp: 1,
	}
}

// SimStats comes from one pod; the panel aggregates by Pod.
type SimStats struct {
	Pod        string `json:"pod"`
	Drivers    int    `json:"drivers"`
	Passengers int    `json:"passengers"`
	OnTrip     int    `json:"on_trip"`
	Ticks      int64  `json:"ticks"`
	LastTickMs int64  `json:"last_tick_ms"`
}
