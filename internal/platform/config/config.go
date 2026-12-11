package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultHTTPAddr     = ":8080"
	defaultAdminAddr    = ":9090"
	defaultLogLevel     = "info"
	defaultKafkaBrokers = "redpanda.rm-infra.svc:9092"
	defaultValkeyAddr   = "valkey.rm-infra.svc:6379"
	defaultPGDSN        = "postgres://rm:rm@postgres.rm-infra.svc:5432/rm?sslmode=disable"
	defaultTemporalAddr = "temporal-frontend.rm-infra.svc:7233"
	defaultTemporalNS   = "default"
	defaultOTLPEndpoint = "http://otel-collector.rm-obs.svc:4317"
	defaultTimeWarp     = 1
	defaultSimEpochMS   = int64(1767225600000) // 2026-01-01 UTC (CHANGES.md C23)
)

// Common holds the environment variables shared by every Go service.
type Common struct {
	ServiceName       string
	HTTPAddr          string
	AdminAddr         string
	LogLevel          string
	KafkaBrokers      []string
	ValkeyAddr        string
	PGDSN             string
	TemporalAddr      string
	TemporalNamespace string
	OTLPEndpoint      string
	DevMode           bool
	DevJWTSecret      string
	TimeWarp          int
	SimEpochMS        int64
	PodName           string
}

// LookupFunc has the signature of os.LookupEnv.
type LookupFunc func(key string) (string, bool)

// Load reads the common variables from the process environment.
func Load(defaultService string) (Common, error) {
	return LoadFrom(defaultService, os.LookupEnv)
}

// LoadFrom is Load with an injectable source (tests).
func LoadFrom(defaultService string, lookup LookupFunc) (Common, error) {
	r := NewReaderFrom(lookup)

	c := Common{
		ServiceName:       r.String("SERVICE_NAME", defaultService),
		HTTPAddr:          r.String("HTTP_ADDR", defaultHTTPAddr),
		AdminAddr:         r.String("ADMIN_ADDR", defaultAdminAddr),
		LogLevel:          r.String("LOG_LEVEL", defaultLogLevel),
		KafkaBrokers:      r.StringList("KAFKA_BROKERS", []string{defaultKafkaBrokers}),
		ValkeyAddr:        r.String("VALKEY_ADDR", defaultValkeyAddr),
		PGDSN:             r.String("PG_DSN", defaultPGDSN),
		TemporalAddr:      r.String("TEMPORAL_ADDR", defaultTemporalAddr),
		TemporalNamespace: r.String("TEMPORAL_NAMESPACE", defaultTemporalNS),
		OTLPEndpoint:      otlpEndpoint(lookup),
		DevMode:           r.Bool("DEV_MODE", false),
		DevJWTSecret:      r.String("DEV_JWT_SECRET", ""),
		TimeWarp:          r.Int("TIME_WARP", defaultTimeWarp),
		SimEpochMS:        r.Int64("SIM_EPOCH_MS", defaultSimEpochMS),
		PodName:           r.String("POD_NAME", hostname()),
	}

	var errs []error
	errs = append(errs, r.Err())

	if c.TimeWarp < 1 {
		errs = append(errs, fmt.Errorf("config: TIME_WARP: must be integer >= 1, got %q", rawValue(lookup, "TIME_WARP")))
	}
	if c.SimEpochMS < 0 {
		errs = append(errs, fmt.Errorf("config: SIM_EPOCH_MS: must be integer >= 0, got %q", rawValue(lookup, "SIM_EPOCH_MS")))
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("config: LOG_LEVEL: must be one of debug, info, warn, error, got %q", c.LogLevel))
	}
	if c.DevMode && c.DevJWTSecret == "" {
		errs = append(errs, errors.New("config: DEV_JWT_SECRET: required when DEV_MODE=true"))
	}

	return c, errors.Join(errs...)
}

// otlpEndpoint follows a special rule: an empty but defined value disables traces.
func otlpEndpoint(lookup LookupFunc) string {
	v, ok := lookup("OTEL_EXPORTER_OTLP_ENDPOINT")
	if !ok {
		return defaultOTLPEndpoint
	}
	return v
}

func hostname() string {
	name, err := os.Hostname()
	if err != nil {
		return ""
	}
	return name
}

func rawValue(lookup LookupFunc, key string) string {
	v, _ := lookup(key)
	return v
}

// Reader reads specific variables accumulating parse errors. A variable that is
// defined but empty uses the default; use Required when a value is mandatory.
type Reader struct {
	lookup LookupFunc
	errs   []error
}

// NewReader returns a Reader backed by the process environment.
func NewReader() *Reader {
	return NewReaderFrom(os.LookupEnv)
}

// NewReaderFrom returns a Reader backed by lookup (tests).
func NewReaderFrom(lookup LookupFunc) *Reader {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	return &Reader{lookup: lookup}
}

func (r *Reader) lookupValue(key string) (string, bool) {
	v, ok := r.lookup(key)
	if !ok || v == "" {
		return "", false
	}
	return v, true
}

func (r *Reader) addError(key, kind, value string) {
	r.errs = append(r.errs, fmt.Errorf("config: %s: must be a %s, got %q", key, kind, value))
}

// String reads a string variable.
func (r *Reader) String(key, def string) string {
	v, ok := r.lookupValue(key)
	if !ok {
		return def
	}
	return v
}

// Int reads an integer variable.
func (r *Reader) Int(key string, def int) int {
	v, ok := r.lookupValue(key)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		r.addError(key, "integer", v)
		return def
	}
	return n
}

// Int64 reads a 64-bit integer variable.
func (r *Reader) Int64(key string, def int64) int64 {
	v, ok := r.lookupValue(key)
	if !ok {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		r.addError(key, "integer", v)
		return def
	}
	return n
}

// Float64 reads a floating-point variable.
func (r *Reader) Float64(key string, def float64) float64 {
	v, ok := r.lookupValue(key)
	if !ok {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		r.addError(key, "float64", v)
		return def
	}
	return f
}

// Bool reads a boolean variable (strconv.ParseBool).
func (r *Reader) Bool(key string, def bool) bool {
	v, ok := r.lookupValue(key)
	if !ok {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		r.addError(key, "boolean", v)
		return def
	}
	return b
}

// Float64List reads a comma-separated list of float64 values ("1000,2000,3000").
func (r *Reader) Float64List(key string, def []float64) []float64 {
	v, ok := r.lookupValue(key)
	if !ok {
		return def
	}
	out := make([]float64, 0, strings.Count(v, ",")+1)
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		f, err := strconv.ParseFloat(part, 64)
		if err != nil {
			r.addError(key, "float64", part)
			continue
		}
		out = append(out, f)
	}
	if len(out) == 0 {
		return def
	}
	return out
}

// StringList reads a comma-separated list, trimming spaces and dropping empties.
func (r *Reader) StringList(key string, def []string) []string {
	v, ok := r.lookupValue(key)
	if !ok {
		return def
	}
	var out []string
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	if len(out) == 0 {
		return def
	}
	return out
}

// DurationMS reads an integer number of milliseconds.
func (r *Reader) DurationMS(key string, def time.Duration) time.Duration {
	return time.Duration(r.Int64(key, int64(def/time.Millisecond))) * time.Millisecond
}

// DurationS reads an integer number of seconds.
func (r *Reader) DurationS(key string, def time.Duration) time.Duration {
	return time.Duration(r.Int64(key, int64(def/time.Second))) * time.Second
}

// Required reads a mandatory variable, accumulating an error if it is missing or empty.
func (r *Reader) Required(key string) string {
	v, ok := r.lookupValue(key)
	if !ok || strings.TrimSpace(v) == "" {
		r.errs = append(r.errs, fmt.Errorf("config: %s: required", key))
		return ""
	}
	return v
}

// Err joins all accumulated errors; nil when none occurred.
func (r *Reader) Err() error {
	return errors.Join(r.errs...)
}
