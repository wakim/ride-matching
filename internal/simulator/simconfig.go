package simulator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/valkey-io/valkey-go"

	"ridematching/internal/contracts/api"
	"ridematching/internal/platform/config"
	"ridematching/internal/platform/valkeyx"
)

// Config is the simulator runtime configuration: the common environment
// block plus the SIM_* variables of config.md.
type Config struct {
	ServiceName  string
	HTTPAddr     string
	AdminAddr    string
	ValkeyAddr   string
	KafkaBrokers []string
	RideAPIURL   string
	OSRMURL      string
	IngestURL    string
	PodName      string
	TimeWarp     int
	SimEpochMS   int64
	Drivers      int
	Passengers   int
	TickMS       int
	SpeedKmh     float64
	SpeedMode    string
	Replicas     int
	Ordinal      int
}

// Limits bounds active_drivers and active_passengers.
type Limits struct {
	Drivers    int
	Passengers int
}

// Limits returns the configured limits.
func (c Config) Limits() Limits {
	return Limits{Drivers: c.Drivers, Passengers: c.Passengers}
}

// LoadConfig reads the simulator variables from r on top of the common block
// and validates them. It reads POD_NAME from r directly (not the hostname
// fallback of config.Common) because the simulator needs the raw value to
// parse the StatefulSet ordinal.
func LoadConfig(common config.Common, r *config.Reader) (Config, error) {
	c := Config{
		ServiceName:  common.ServiceName,
		HTTPAddr:     common.HTTPAddr,
		AdminAddr:    common.AdminAddr,
		ValkeyAddr:   common.ValkeyAddr,
		KafkaBrokers: common.KafkaBrokers,
		PodName:      r.String("POD_NAME", ""),
		TimeWarp:     common.TimeWarp,
		SimEpochMS:   common.SimEpochMS,
		Drivers:      r.Int("SIM_DRIVERS", 500),
		Passengers:   r.Int("SIM_PASSENGERS", 200),
		TickMS:       r.Int("SIM_TICK_MS", 2000),
		SpeedKmh:     r.Float64("SIM_SPEED_KMH", 40),
		SpeedMode:    r.String("SIM_SPEED_MODE", "fixed"),
		Replicas:     r.Int("SIM_REPLICAS", 1),
		OSRMURL:      r.String("OSRM_URL", "http://osrm.rm.svc:5000"),
		IngestURL:    r.String("INGEST_URL", "http://ingest.rm.svc:8080"),
		RideAPIURL:   r.String("RIDEAPI_URL", "http://rideapi.rm.svc:8080"),
	}
	if err := r.Err(); err != nil {
		return Config{}, err
	}
	switch {
	case c.Drivers < 0 || c.Drivers > 2000:
		return Config{}, fmt.Errorf("config: SIM_DRIVERS: must be in [0, 2000], got %d", c.Drivers)
	case c.Passengers < 0 || c.Passengers > 1000:
		return Config{}, fmt.Errorf("config: SIM_PASSENGERS: must be in [0, 1000], got %d", c.Passengers)
	case c.Replicas < 1:
		return Config{}, fmt.Errorf("config: SIM_REPLICAS: must be >= 1, got %d", c.Replicas)
	case c.TimeWarp < 1 || c.TimeWarp > 60:
		return Config{}, fmt.Errorf("config: TIME_WARP: must be in [1, 60], got %d", c.TimeWarp)
	case c.TickMS < 1:
		return Config{}, fmt.Errorf("config: SIM_TICK_MS: must be >= 1, got %d", c.TickMS)
	}
	ordinal, err := ParseOrdinal(c.PodName, c.Replicas)
	if err != nil {
		return Config{}, err
	}
	c.Ordinal = ordinal
	if err := Validate(DefaultSimConfig(c), c.Limits()); err != nil {
		return Config{}, fmt.Errorf("config: simulator defaults: %w", err)
	}
	return c, nil
}

// DefaultSimConfig is the SimConfig used when sim:config does not exist: the
// env defaults of config.md.
func DefaultSimConfig(c Config) api.SimConfig {
	return api.SimConfig{
		Paused:           false,
		SpeedKmh:         c.SpeedKmh,
		SpeedMode:        c.SpeedMode,
		SpeedJitter:      0.15,
		Stops:            false,
		GPSNoiseM:        4,
		ActiveDrivers:    c.Drivers,
		ActivePassengers: c.Passengers,
		TimeWarp:         c.TimeWarp,
	}
}

// WithWarpDefault fills time_warp when it is absent: values stored before
// C34 do not have the field, and a zero warp would otherwise invalidate the
// whole config. Non-zero values are left untouched (Validate decides).
func WithWarpDefault(cfg api.SimConfig, def int) api.SimConfig {
	if cfg.TimeWarp == 0 {
		cfg.TimeWarp = def
	}
	return cfg
}

// Validate checks a SimConfig against the bounds of task B11 §12.
func Validate(c api.SimConfig, lim Limits) error {
	var problems []string
	if c.SpeedKmh < 5 || c.SpeedKmh > 120 {
		problems = append(problems, fmt.Sprintf("speed_kmh: must be in [5, 120], got %g", c.SpeedKmh))
	}
	if c.SpeedMode != "fixed" && c.SpeedMode != "osrm" {
		problems = append(problems, fmt.Sprintf("speed_mode: must be \"fixed\" or \"osrm\", got %q", c.SpeedMode))
	}
	if c.SpeedJitter < 0 || c.SpeedJitter > 0.5 {
		problems = append(problems, fmt.Sprintf("speed_jitter: must be in [0, 0.5], got %g", c.SpeedJitter))
	}
	if c.GPSNoiseM < 0 || c.GPSNoiseM > 50 {
		problems = append(problems, fmt.Sprintf("gps_noise_m: must be in [0, 50], got %g", c.GPSNoiseM))
	}
	if c.ActiveDrivers < 0 || c.ActiveDrivers > lim.Drivers {
		problems = append(problems, fmt.Sprintf("active_drivers: must be in [0, %d], got %d", lim.Drivers, c.ActiveDrivers))
	}
	if c.ActivePassengers < 0 || c.ActivePassengers > lim.Passengers {
		problems = append(problems, fmt.Sprintf("active_passengers: must be in [0, %d], got %d", lim.Passengers, c.ActivePassengers))
	}
	if c.TimeWarp < 1 || c.TimeWarp > 60 {
		problems = append(problems, fmt.Sprintf("time_warp: must be in [1, 60], got %d", c.TimeWarp))
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// MergeJSON decodes a partial SimConfig object and applies only the fields
// present in it. Unknown fields are rejected.
func MergeJSON(current api.SimConfig, body []byte) (api.SimConfig, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return current, fmt.Errorf("body: %w", err)
	}
	if raw == nil {
		return current, errors.New("body: expected a JSON object")
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := raw[k]
		var err error
		switch k {
		case "paused":
			err = json.Unmarshal(v, &current.Paused)
		case "speed_kmh":
			err = json.Unmarshal(v, &current.SpeedKmh)
		case "speed_mode":
			err = json.Unmarshal(v, &current.SpeedMode)
		case "speed_jitter":
			err = json.Unmarshal(v, &current.SpeedJitter)
		case "stops":
			err = json.Unmarshal(v, &current.Stops)
		case "gps_noise_m":
			err = json.Unmarshal(v, &current.GPSNoiseM)
		case "active_drivers":
			err = json.Unmarshal(v, &current.ActiveDrivers)
		case "active_passengers":
			err = json.Unmarshal(v, &current.ActivePassengers)
		case "time_warp":
			err = json.Unmarshal(v, &current.TimeWarp)
		default:
			err = errors.New("unknown field")
		}
		if err != nil {
			return current, fmt.Errorf("%s: %w", k, err)
		}
	}
	return current, nil
}

// ErrInvalidStoredConfig marks a sim:config value that does not decode.
var ErrInvalidStoredConfig = errors.New("simulator: invalid sim:config value")

// ConfigBackend is the persistence of sim:config. The API and the poller use
// it; tests use a fake.
type ConfigBackend interface {
	Get(ctx context.Context) (cfg api.SimConfig, found bool, err error)
	Set(ctx context.Context, cfg api.SimConfig) error
}

// ConfigStore is ConfigBackend on Valkey.
type ConfigStore struct {
	client valkey.Client
}

// NewConfigStore creates a store on c.
func NewConfigStore(c valkey.Client) *ConfigStore { return &ConfigStore{client: c} }

// Get reads sim:config; found is false when the key does not exist.
func (s *ConfigStore) Get(ctx context.Context) (api.SimConfig, bool, error) {
	raw, err := s.client.Do(ctx, s.client.B().Get().Key(valkeyx.KeySimConfig).Build()).ToString()
	if errors.Is(err, valkey.Nil) {
		return api.SimConfig{}, false, nil
	}
	if err != nil {
		return api.SimConfig{}, false, fmt.Errorf("simulator: get %s: %w", valkeyx.KeySimConfig, err)
	}
	var cfg api.SimConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return api.SimConfig{}, true, fmt.Errorf("%w: %w", ErrInvalidStoredConfig, err)
	}
	return cfg, true, nil
}

// Set writes sim:config.
func (s *ConfigStore) Set(ctx context.Context, cfg api.SimConfig) error {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("simulator: encode sim:config: %w", err)
	}
	if err := s.client.Do(ctx, s.client.B().Set().Key(valkeyx.KeySimConfig).Value(string(raw)).Build()).Error(); err != nil {
		return fmt.Errorf("simulator: set %s: %w", valkeyx.KeySimConfig, err)
	}
	return nil
}

// Poller applies sim:config changes written by any pod or the control API.
type Poller struct {
	store    ConfigBackend
	engine   *Engine
	limits   Limits
	log      *slog.Logger
	interval time.Duration
}

// NewPoller creates the 1 s sim:config poller.
func NewPoller(store ConfigBackend, engine *Engine, limits Limits, log *slog.Logger) *Poller {
	return &Poller{store: store, engine: engine, limits: limits, log: log, interval: time.Second}
}

// Run polls until ctx is canceled. A Valkey error keeps the last config and
// logs at most once every 30 s; an invalid value is ignored with an error log.
func (p *Poller) Run(ctx context.Context) {
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	last := p.engine.Config()
	var lastWarn, lastInvalid time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		cfg, found, err := p.store.Get(ctx)
		if err != nil {
			if time.Since(lastWarn) >= 30*time.Second {
				p.log.Warn("sim:config read failed, keeping the last config", "err", err)
				lastWarn = time.Now()
			}
			continue
		}
		cfg = WithWarpDefault(cfg, p.engine.Config().TimeWarp)
		if !found || cfg == last {
			continue
		}
		if err := Validate(cfg, p.limits); err != nil {
			if time.Since(lastInvalid) >= 30*time.Second {
				p.log.Error("invalid sim:config ignored", "err", err)
				lastInvalid = time.Now()
			}
			continue
		}
		p.engine.ApplyConfig(cfg)
		p.log.Info("sim config applied", "changed", changedFields(last, cfg), "config", cfg)
		last = cfg
	}
}

// changedFields lists the SimConfig fields that differ between a and b.
func changedFields(a, b api.SimConfig) []string {
	var out []string
	if a.Paused != b.Paused {
		out = append(out, "paused")
	}
	if a.SpeedKmh != b.SpeedKmh {
		out = append(out, "speed_kmh")
	}
	if a.SpeedMode != b.SpeedMode {
		out = append(out, "speed_mode")
	}
	if a.SpeedJitter != b.SpeedJitter {
		out = append(out, "speed_jitter")
	}
	if a.Stops != b.Stops {
		out = append(out, "stops")
	}
	if a.GPSNoiseM != b.GPSNoiseM {
		out = append(out, "gps_noise_m")
	}
	if a.ActiveDrivers != b.ActiveDrivers {
		out = append(out, "active_drivers")
	}
	if a.ActivePassengers != b.ActivePassengers {
		out = append(out, "active_passengers")
	}
	if a.TimeWarp != b.TimeWarp {
		out = append(out, "time_warp")
	}
	return out
}
