package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func lookupFrom(m map[string]string) LookupFunc {
	return func(key string) (string, bool) {
		v, ok := m[key]
		return v, ok
	}
}

func TestLoadFromDefaults(t *testing.T) {
	c, err := LoadFrom("ingest", lookupFrom(nil))
	require.NoError(t, err)

	assert.Equal(t, "ingest", c.ServiceName)
	assert.Equal(t, ":8080", c.HTTPAddr)
	assert.Equal(t, ":9090", c.AdminAddr)
	assert.Equal(t, "info", c.LogLevel)
	assert.Equal(t, []string{"redpanda.rm-infra.svc:9092"}, c.KafkaBrokers)
	assert.Equal(t, "valkey.rm-infra.svc:6379", c.ValkeyAddr)
	assert.Equal(t, "postgres://rm:rm@postgres.rm-infra.svc:5432/rm?sslmode=disable", c.PGDSN)
	assert.Equal(t, "temporal-frontend.rm-infra.svc:7233", c.TemporalAddr)
	assert.Equal(t, "default", c.TemporalNamespace)
	assert.Equal(t, "http://otel-collector.rm-obs.svc:4317", c.OTLPEndpoint)
	assert.False(t, c.DevMode)
	assert.Empty(t, c.DevJWTSecret)
	assert.Equal(t, 1, c.TimeWarp)
	assert.Equal(t, int64(1767225600000), c.SimEpochMS)
	assert.Equal(t, hostname(), c.PodName)
}

func TestLoadFromOverrides(t *testing.T) {
	c, err := LoadFrom("fallback", lookupFrom(map[string]string{
		"SERVICE_NAME":                "rideapi",
		"HTTP_ADDR":                   ":9000",
		"ADMIN_ADDR":                  ":9100",
		"LOG_LEVEL":                   "debug",
		"KAFKA_BROKERS":               "broker-a:9092, broker-b:9092,",
		"VALKEY_ADDR":                 "valkey:6380",
		"PG_DSN":                      "postgres://x/y",
		"TEMPORAL_ADDR":               "temporal:7233",
		"TEMPORAL_NAMESPACE":          "ns",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4317",
		"DEV_MODE":                    "true",
		"DEV_JWT_SECRET":              "secret",
		"TIME_WARP":                   "4",
		"SIM_EPOCH_MS":                "123",
		"POD_NAME":                    "gateway-1",
	}))
	require.NoError(t, err)

	assert.Equal(t, "rideapi", c.ServiceName)
	assert.Equal(t, ":9000", c.HTTPAddr)
	assert.Equal(t, ":9100", c.AdminAddr)
	assert.Equal(t, "debug", c.LogLevel)
	assert.Equal(t, []string{"broker-a:9092", "broker-b:9092"}, c.KafkaBrokers)
	assert.Equal(t, "valkey:6380", c.ValkeyAddr)
	assert.Equal(t, "postgres://x/y", c.PGDSN)
	assert.Equal(t, "temporal:7233", c.TemporalAddr)
	assert.Equal(t, "ns", c.TemporalNamespace)
	assert.Equal(t, "http://collector:4317", c.OTLPEndpoint)
	assert.True(t, c.DevMode)
	assert.Equal(t, "secret", c.DevJWTSecret)
	assert.Equal(t, 4, c.TimeWarp)
	assert.Equal(t, int64(123), c.SimEpochMS)
	assert.Equal(t, "gateway-1", c.PodName)
}

func TestLoadFromEmptyValueUsesDefault(t *testing.T) {
	c, err := LoadFrom("svc", lookupFrom(map[string]string{
		"SERVICE_NAME":  "",
		"HTTP_ADDR":     "",
		"KAFKA_BROKERS": "",
		"TIME_WARP":     "",
	}))
	require.NoError(t, err)
	assert.Equal(t, "svc", c.ServiceName)
	assert.Equal(t, ":8080", c.HTTPAddr)
	assert.Equal(t, []string{"redpanda.rm-infra.svc:9092"}, c.KafkaBrokers)
	assert.Equal(t, 1, c.TimeWarp)
}

func TestLoadFromOTLPEmptyDisablesTraces(t *testing.T) {
	c, err := LoadFrom("svc", lookupFrom(map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": ""}))
	require.NoError(t, err)
	assert.Empty(t, c.OTLPEndpoint)
}

func TestLoadFromErrors(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"time warp zero", map[string]string{"TIME_WARP": "0"}, `config: TIME_WARP: must be integer >= 1, got "0"`},
		{"time warp negative", map[string]string{"TIME_WARP": "-2"}, `config: TIME_WARP: must be integer >= 1, got "-2"`},
		{"time warp not an integer", map[string]string{"TIME_WARP": "fast"}, "config: TIME_WARP:"},
		{"sim epoch negative", map[string]string{"SIM_EPOCH_MS": "-1"}, `config: SIM_EPOCH_MS: must be integer >= 0, got "-1"`},
		{"sim epoch not an integer", map[string]string{"SIM_EPOCH_MS": "soon"}, "config: SIM_EPOCH_MS:"},
		{"bad log level", map[string]string{"LOG_LEVEL": "trace"}, `config: LOG_LEVEL: must be one of debug, info, warn, error, got "trace"`},
		{"bad dev mode", map[string]string{"DEV_MODE": "maybe"}, "config: DEV_MODE:"},
		{"dev mode without secret", map[string]string{"DEV_MODE": "true"}, "config: DEV_JWT_SECRET: required when DEV_MODE=true"},
		{"dev mode with empty secret", map[string]string{"DEV_MODE": "true", "DEV_JWT_SECRET": ""}, "config: DEV_JWT_SECRET: required when DEV_MODE=true"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadFrom("svc", lookupFrom(tt.env))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

func TestLoadPodName(t *testing.T) {
	t.Setenv("POD_NAME", "simulator-0")
	c, err := Load("simulator")
	require.NoError(t, err)
	assert.Equal(t, "simulator-0", c.PodName)

	t.Setenv("POD_NAME", "")
	c, err = Load("simulator")
	require.NoError(t, err)
	assert.Equal(t, hostname(), c.PodName)
}

func TestReaderValues(t *testing.T) {
	r := NewReaderFrom(lookupFrom(map[string]string{
		"STR":    "value",
		"EMPTY":  "",
		"INT":    "42",
		"INT64":  "9000000000",
		"FLOAT":  "2.5",
		"BOOL":   "true",
		"FLOATS": "1000, 2000 ,3000,",
		"WORDS":  " a, b ,, c ",
		"MS":     "1500",
		"SEC":    "7",
		"REQ":    "present",
	}))

	assert.Equal(t, "value", r.String("STR", "def"))
	assert.Equal(t, "def", r.String("EMPTY", "def"))
	assert.Equal(t, "def", r.String("MISSING", "def"))
	assert.Equal(t, 42, r.Int("INT", 1))
	assert.Equal(t, int64(9000000000), r.Int64("INT64", 0))
	assert.InDelta(t, 2.5, r.Float64("FLOAT", 0), 0)
	assert.True(t, r.Bool("BOOL", false))
	assert.Equal(t, []float64{1000, 2000, 3000}, r.Float64List("FLOATS", nil))
	assert.Equal(t, []string{"a", "b", "c"}, r.StringList("WORDS", nil))
	assert.Equal(t, 1500*time.Millisecond, r.DurationMS("MS", time.Second))
	assert.Equal(t, 7*time.Second, r.DurationS("SEC", time.Second))
	assert.Equal(t, "present", r.Required("REQ"))
	require.NoError(t, r.Err())

	r2 := NewReaderFrom(lookupFrom(nil))
	assert.Equal(t, 3, r2.Int("MISSING", 3))
	assert.Equal(t, int64(4), r2.Int64("MISSING", 4))
	assert.InDelta(t, 1.5, r2.Float64("MISSING", 1.5), 0)
	assert.False(t, r2.Bool("MISSING", false))
	assert.Equal(t, []string{"d"}, r2.StringList("EMPTY", []string{"d"}))
	assert.Equal(t, []float64{9}, r2.Float64List("MISSING", []float64{9}))
	assert.Equal(t, 250*time.Millisecond, r2.DurationMS("MISSING", 250*time.Millisecond))
	assert.Equal(t, 5*time.Second, r2.DurationS("MISSING", 5*time.Second))
	require.NoError(t, r2.Err())
}

func TestReaderAccumulatesErrors(t *testing.T) {
	r := NewReaderFrom(lookupFrom(map[string]string{"A": "abc", "B": "xyz", "C": "nope"}))
	r.Int("A", 1)
	r.Float64("B", 1.0)
	r.Required("MISSING")

	err := r.Err()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "config: A:")
	assert.Contains(t, err.Error(), "config: B:")
	assert.Contains(t, err.Error(), "config: MISSING: required")
	assert.Equal(t, 1, r.Int("A", 1))
	assert.Equal(t, float64(1), r.Float64("B", 1.0))
}

func TestReaderDurationDefaults(t *testing.T) {
	assert.Equal(t, time.Duration(100)*time.Millisecond,
		NewReaderFrom(lookupFrom(nil)).DurationMS("X", 100*time.Millisecond))
	assert.Equal(t, time.Duration(3)*time.Second,
		NewReaderFrom(lookupFrom(nil)).DurationS("X", 3*time.Second))
}
