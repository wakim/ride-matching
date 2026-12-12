package location

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/valkey-io/valkey-go"

	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/valkeyx"
)

// tripResult is the decoded {code, dist_m, dur_s} of apply_trip_position.lua.
type tripResult struct {
	code  int
	distM float64
	durS  float64
}

// runScript calls the embedded Lua script with ARGV as strings. Floats use
// FormatFloat(..., 'f', -1, 64) so they never turn into scientific notation.
func (h *TripProcessor) runScript(ctx context.Context, key string, it events.LocationItem) (tripResult, error) {
	args := []string{
		strconv.FormatInt(it.Seq, 10),
		strconv.FormatFloat(it.Lat, 'f', -1, 64),
		strconv.FormatFloat(it.Lng, 'f', -1, 64),
		strconv.FormatInt(it.SimTsMs, 10),
		strconv.FormatFloat(it.SpeedKmh, 'f', -1, 64),
		string(it.Phase),
		strconv.FormatFloat(h.cfg.RadiusM, 'f', -1, 64),
		strconv.FormatFloat(h.cfg.MaxSpeedKmh, 'f', -1, 64),
		strconv.Itoa(h.cfg.Readings),
		strconv.FormatFloat(h.cfg.MaxPlausibleKmh, 'f', -1, 64),
	}

	start := time.Now()
	res := h.scripts.Exec(ctx, h.vk, valkeyx.ScriptApplyTripPosition, []string{key}, args)
	h.m.ScriptDuration.Observe(time.Since(start).Seconds())
	if err := res.Error(); err != nil {
		return tripResult{}, fmt.Errorf("trip: apply_trip_position: %w", err)
	}
	values, err := res.ToArray()
	if err != nil {
		return tripResult{}, fmt.Errorf("trip: script response: %w", err)
	}
	if len(values) < 3 {
		return tripResult{}, fmt.Errorf("trip: script response has %d values, want 3", len(values))
	}

	code, err := scriptInt(values[0])
	if err != nil {
		return tripResult{}, err
	}
	distM, err := scriptFloat(values[1])
	if err != nil {
		return tripResult{}, err
	}
	durS, err := scriptFloat(values[2])
	if err != nil {
		return tripResult{}, err
	}
	out := tripResult{code: code, distM: distM, durS: durS}
	h.m.Results.WithLabelValues(strconv.Itoa(code)).Inc()
	return out, nil
}

// scriptInt accepts both a RESP integer and a RESP string (valkey.md).
func scriptInt(m valkey.ValkeyMessage) (int, error) {
	if m.IsInt64() {
		v, err := m.ToInt64()
		if err != nil {
			return 0, fmt.Errorf("trip: script code: %w", err)
		}
		return int(v), nil
	}
	s, err := m.ToString()
	if err != nil {
		return 0, fmt.Errorf("trip: script code: %w", err)
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("trip: script code %q: %w", s, err)
	}
	return v, nil
}

// scriptFloat parses a string returned by the script. Lua numbers are
// truncated to integers by RESP, so dist_m/dur_s are always strings.
func scriptFloat(m valkey.ValkeyMessage) (float64, error) {
	s, err := m.ToString()
	if err != nil {
		return 0, fmt.Errorf("trip: script number: %w", err)
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("trip: script number %q: %w", s, err)
	}
	return v, nil
}

// stringOrEmpty turns a missing GET/HGET field into "". Any other Valkey
// error (connection, wrong type, ...) is returned to the caller.
func stringOrEmpty(res valkey.ValkeyResult) (string, error) {
	s, err := res.ToString()
	if err != nil && !errors.Is(err, valkey.Nil) {
		return "", err
	}
	return s, nil
}
