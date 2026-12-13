package faults

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Kind identifies an injectable fault.
type Kind string

const (
	// PGLatency sleeps before each Postgres call of the Ride API.
	PGLatency Kind = "pg_latency"
	// ValkeyLatency sleeps before each Valkey call of the Ride API.
	ValkeyLatency Kind = "valkey_latency"
	// KafkaPause sleeps before a Kafka produce.
	KafkaPause Kind = "kafka_pause"
	// HTTPError rejects the HTTP request with 500 injected_fault.
	HTTPError Kind = "http_error"
)

// allKinds is the fixed set of kinds, in the order shown by the panel.
var allKinds = []Kind{PGLatency, ValkeyLatency, KafkaPause, HTTPError}

// ParseKind validates a kind coming from JSON or a query string.
func ParseKind(s string) (Kind, bool) {
	for _, k := range allKinds {
		if string(k) == s {
			return k, true
		}
	}
	return "", false
}

// Entry is one active fault. ExpiresAt is never zero for entries created by
// the API: every fault has a TTL and expires on its own.
type Entry struct {
	Kind        Kind      `json:"kind"`
	ValueMS     int       `json:"value_ms"`
	Probability float64   `json:"probability"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func (e Entry) expired(now time.Time) bool {
	return !e.ExpiresAt.IsZero() && !now.Before(e.ExpiresAt)
}

// snapshot is an immutable copy of the registry, swapped atomically so readers
// never take the mutex.
type snapshot map[Kind]Entry

// Registry holds the active faults. The zero value is not usable: call New.
type Registry struct {
	current atomic.Pointer[snapshot]

	mu      sync.Mutex
	entries map[Kind]Entry

	now func() time.Time

	injected *prometheus.CounterVec
}

// New returns a Registry and registers its metrics on reg (nil disables them).
func New(reg prometheus.Registerer) *Registry {
	r := &Registry{entries: make(map[Kind]Entry), now: time.Now}
	if reg == nil {
		return r
	}
	r.injected = registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "rm_faults_injected_total",
		Help: "Faults actually injected, by kind.",
	}, []string{"kind"}))
	_ = registerOrReuse(reg, activeCollector{r: r})
	return r
}

// Set validates and stores e, replacing any fault of the same kind.
func (r *Registry) Set(e Entry) error {
	if r == nil {
		return errors.New("faults: registry not configured")
	}
	if _, ok := ParseKind(string(e.Kind)); !ok {
		return fmt.Errorf("faults: unknown kind %q", e.Kind)
	}
	if e.ValueMS < 0 {
		return fmt.Errorf("faults: value_ms must be >= 0, got %d", e.ValueMS)
	}
	if e.Probability < 0 || e.Probability > 1 {
		return fmt.Errorf("faults: probability must be in [0, 1], got %v", e.Probability)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries[e.Kind] = e
	r.publishLocked()
	return nil
}

// Delete removes one kind, or every fault when kind is empty.
func (r *Registry) Delete(kind Kind) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if kind == "" {
		clear(r.entries)
	} else {
		delete(r.entries, kind)
	}
	r.publishLocked()
}

// publishLocked copies the map and swaps the snapshot. An empty registry
// stores nil so the hot path stops after one atomic load.
func (r *Registry) publishLocked() {
	if len(r.entries) == 0 {
		r.current.Store(nil)
		return
	}
	snap := make(snapshot, len(r.entries))
	for k, e := range r.entries {
		snap[k] = e
	}
	r.current.Store(&snap)
}

// List returns the active (not expired) entries ordered by kind.
func (r *Registry) List() []Entry {
	if r == nil {
		return nil
	}
	snap := r.current.Load()
	if snap == nil {
		return []Entry{}
	}
	now := r.clock()
	out := make([]Entry, 0, len(*snap))
	for _, e := range *snap {
		if !e.expired(now) {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}

// Latency returns how long to sleep for kind, or zero when the fault is not
// active or its probability did not hit. A non-zero result counts as an
// injected fault.
func (r *Registry) Latency(kind Kind) time.Duration {
	e, ok := r.lookup(kind)
	if !ok || e.ValueMS <= 0 || !hit(e.Probability) {
		return 0
	}
	r.observeInjected(kind)
	return time.Duration(e.ValueMS) * time.Millisecond
}

// ShouldFail reports whether kind should fail this operation.
func (r *Registry) ShouldFail(kind Kind) bool {
	e, ok := r.lookup(kind)
	if !ok || !hit(e.Probability) {
		return false
	}
	r.observeInjected(kind)
	return true
}

// Wait sleeps for the latency of kind, honoring ctx. It is the hook used by
// the dependency paths: a canceled request stops waiting immediately.
func (r *Registry) Wait(ctx context.Context, kind Kind) error {
	d := r.Latency(kind)
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// lookup is the hot path: an empty registry returns after one atomic load.
func (r *Registry) lookup(kind Kind) (Entry, bool) {
	if r == nil {
		return Entry{}, false
	}
	snap := r.current.Load()
	if snap == nil || len(*snap) == 0 {
		return Entry{}, false
	}
	e, ok := (*snap)[kind]
	if !ok || e.expired(r.clock()) {
		return Entry{}, false
	}
	return e, true
}

func (r *Registry) clock() time.Time {
	if r.now == nil {
		return time.Now()
	}
	return r.now()
}

func (r *Registry) observeInjected(kind Kind) {
	if r != nil && r.injected != nil {
		r.injected.WithLabelValues(string(kind)).Inc()
	}
}

// hit rolls the probability; p = 1 always hits and p = 0 never does.
func hit(p float64) bool {
	if p >= 1 {
		return true
	}
	if p <= 0 {
		return false
	}
	return rand.Float64() < p
}

// activeCollector reports rm_faults_active{kind} at scrape time, so an expired
// fault disappears from the gauge without any background goroutine.
type activeCollector struct{ r *Registry }

var activeDesc = prometheus.NewDesc(
	"rm_faults_active",
	"Active injected faults per kind (1 while the entry has not expired).",
	[]string{"kind"}, nil,
)

func (c activeCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- activeDesc
}

func (c activeCollector) Collect(ch chan<- prometheus.Metric) {
	active := make(map[Kind]bool, len(allKinds))
	for _, e := range c.r.List() {
		active[e.Kind] = true
	}
	for _, k := range allKinds {
		value := 0.0
		if active[k] {
			value = 1
		}
		ch <- prometheus.MustNewConstMetric(activeDesc, prometheus.GaugeValue, value, string(k))
	}
}

func registerOrReuse[C prometheus.Collector](reg prometheus.Registerer, c C) C {
	if err := reg.Register(c); err != nil {
		var already prometheus.AlreadyRegisteredError
		if errors.As(err, &already) {
			if existing, ok := already.ExistingCollector.(C); ok {
				return existing
			}
		}
	}
	return c
}
