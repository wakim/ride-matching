package httpx

import (
	"fmt"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"ridematching/internal/platform/config"
	"ridematching/internal/platform/devauth"
)

// Defaults of the rate-limit and backpressure knobs (config.md).
const (
	DefaultRateLimitRPS   = 50.0
	DefaultRateLimitBurst = 100
	DefaultMaxInflight    = 64
)

// Label values of rm_http_rate_limited_total{reason}.
const (
	reasonRate     = "rate"
	reasonInflight = "inflight"
)

const (
	// bucketIdleTTL is how long an unused token bucket is kept before the lazy
	// sweep drops it.
	bucketIdleTTL = 10 * time.Minute
	// bucketSweepEvery bounds how often the whole map is scanned.
	bucketSweepEvery = time.Minute
	// bucketMaxCount caps the map under pathological identity churn.
	bucketMaxCount = 100_000
)

// LimitConfig configures the rate-limit and in-flight middleware. The zero
// value is invalid; use LoadLimitConfig or fill every field.
type LimitConfig struct {
	// RPS is the token refill rate per identity.
	RPS float64
	// Burst is the token bucket size.
	Burst int
	// MaxInflight is the maximum number of concurrent requests per pod.
	MaxInflight int
	// DevSecret verifies "Authorization: Bearer <jwt>" so the limiter can key
	// the bucket by the dev token subject. Empty means IP-only identity.
	DevSecret []byte
}

// LoadLimitConfig reads RATE_LIMIT_RPS, RATE_LIMIT_BURST and MAX_INFLIGHT from r
// and validates them. Parse errors stay accumulated in r for the caller's own
// r.Err() check.
func LoadLimitConfig(r *config.Reader, devSecret []byte) (LimitConfig, error) {
	cfg := LimitConfig{
		RPS:         r.Float64("RATE_LIMIT_RPS", DefaultRateLimitRPS),
		Burst:       r.Int("RATE_LIMIT_BURST", DefaultRateLimitBurst),
		MaxInflight: r.Int("MAX_INFLIGHT", DefaultMaxInflight),
		DevSecret:   devSecret,
	}
	if cfg.RPS <= 0 {
		return cfg, fmt.Errorf("httpx: RATE_LIMIT_RPS must be > 0, got %v", cfg.RPS)
	}
	if cfg.Burst < 1 {
		return cfg, fmt.Errorf("httpx: RATE_LIMIT_BURST must be >= 1, got %d", cfg.Burst)
	}
	if cfg.MaxInflight < 1 {
		return cfg, fmt.Errorf("httpx: MAX_INFLIGHT must be >= 1, got %d", cfg.MaxInflight)
	}
	return cfg, nil
}

type limitMetrics struct {
	limited  *prometheus.CounterVec
	inflight prometheus.Gauge
}

// tokenBucket is the per-identity state: available tokens and the instant they
// were last refilled.
type tokenBucket struct {
	tokens float64
	last   time.Time
}

type limiter struct {
	cfg     LimitConfig
	metrics *limitMetrics
	sem     chan struct{}

	mu      sync.Mutex
	buckets map[string]*tokenBucket
	swept   time.Time
}

// Limit returns middleware that applies a per-identity token bucket and a
// bounded in-flight limit to next. Over the rate it answers 429 with
// Retry-After and X-RateLimit-*; over the in-flight limit it answers 503 with
// Retry-After: 1. /healthz and /metrics are exempt.
func Limit(cfg LimitConfig, reg prometheus.Registerer, next http.Handler) http.Handler {
	if reg == nil {
		reg = prometheus.NewRegistry()
	}
	if cfg.Burst < 1 {
		cfg.Burst = DefaultRateLimitBurst
	}
	if cfg.MaxInflight < 1 {
		cfg.MaxInflight = DefaultMaxInflight
	}
	if cfg.RPS <= 0 {
		cfg.RPS = DefaultRateLimitRPS
	}
	m := &limitMetrics{
		limited: registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_http_rate_limited_total",
			Help: "HTTP requests rejected by the rate limiter or the in-flight limit.",
		}, []string{"route", "reason"})),
		inflight: registerOrReuse(reg, prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "rm_http_inflight",
			Help: "HTTP requests currently being served.",
		})),
	}
	l := &limiter{
		cfg:     cfg,
		metrics: m,
		sem:     make(chan struct{}, cfg.MaxInflight),
		buckets: make(map[string]*tokenBucket),
	}
	return l.wrap(next)
}

func (l *limiter) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if exemptFromLimits(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		select {
		case l.sem <- struct{}{}:
			l.metrics.inflight.Inc()
			defer func() {
				<-l.sem
				l.metrics.inflight.Dec()
			}()
		default:
			l.metrics.limited.WithLabelValues(metricRoute(r), reasonInflight).Inc()
			w.Header().Set("Retry-After", "1")
			WriteError(w, http.StatusServiceUnavailable, "overloaded", "too many concurrent requests")
			return
		}

		ok, retryAfter := l.take(limitIdentity(r, l.cfg.DevSecret))
		if !ok {
			l.metrics.limited.WithLabelValues(metricRoute(r), reasonRate).Inc()
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
			w.Header().Set("X-RateLimit-Limit", strconv.Itoa(l.cfg.Burst))
			w.Header().Set("X-RateLimit-Remaining", "0")
			WriteError(w, http.StatusTooManyRequests, "rate_limited", "rate limit exceeded")
			return
		}

		next.ServeHTTP(w, r)
	})
}

// exemptFromLimits reports the paths that never consume a token or a slot.
func exemptFromLimits(path string) bool {
	return path == "/healthz" || path == "/metrics"
}

// metricRoute is the bounded route label: the ServeMux pattern when the request
// was routed, "unmatched" otherwise (requests rejected before routing).
func metricRoute(r *http.Request) string {
	if r.Pattern != "" {
		return r.Pattern
	}
	return "unmatched"
}

// limitIdentity keys the bucket: the dev token subject when a valid bearer
// token is present, else the client IP of RemoteAddr.
func limitIdentity(r *http.Request, secret []byte) string {
	if claims, ok := devauth.ClaimsFrom(r.Context()); ok {
		if subject := claimsSubject(claims); subject != "" {
			return subject
		}
	}
	if len(secret) > 0 {
		parts := strings.Fields(r.Header.Get("Authorization"))
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			if claims, err := devauth.Verify(secret, parts[1], time.Now()); err == nil {
				if subject := claimsSubject(claims); subject != "" {
					return subject
				}
			}
		}
	}
	return clientIP(r.RemoteAddr)
}

func claimsSubject(claims *devauth.Claims) string {
	switch claims.Role {
	case devauth.RoleOps:
		return "ops"
	case devauth.RoleDriver:
		return fmt.Sprintf("driver:%d", claims.DriverID)
	case devauth.RolePassenger:
		return fmt.Sprintf("passenger:%d", claims.PassengerID)
	}
	return ""
}

func clientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	if host == "" {
		return "unknown"
	}
	return host
}

// take consumes one token from the identity's bucket. It returns false and the
// Retry-After seconds (at least 1) when the bucket is empty.
func (l *limiter) take(id string) (bool, int) {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()

	l.sweepLocked(now)

	b := l.buckets[id]
	if b == nil {
		b = &tokenBucket{tokens: float64(l.cfg.Burst), last: now}
		l.buckets[id] = b
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = math.Min(float64(l.cfg.Burst), b.tokens+elapsed*l.cfg.RPS)
	}
	b.last = now

	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	retry := int(math.Ceil((1 - b.tokens) / l.cfg.RPS))
	if retry < 1 {
		retry = 1
	}
	return false, retry
}

// sweepLocked drops idle buckets. It runs at most once per bucketSweepEvery
// unless the map reached its cap, and evicts down to half of it in that case.
func (l *limiter) sweepLocked(now time.Time) {
	if now.Sub(l.swept) < bucketSweepEvery && len(l.buckets) < bucketMaxCount {
		return
	}
	l.swept = now
	for id, b := range l.buckets {
		if now.Sub(b.last) > bucketIdleTTL {
			delete(l.buckets, id)
		}
	}
	if len(l.buckets) >= bucketMaxCount {
		drop := len(l.buckets) - bucketMaxCount/2
		for id := range l.buckets {
			if drop <= 0 {
				break
			}
			delete(l.buckets, id)
			drop--
		}
	}
}
