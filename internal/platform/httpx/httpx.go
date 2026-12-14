package httpx

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	// Importing net/http/pprof registers /debug/pprof/* handlers on
	// http.DefaultServeMux at init time, regardless of DEV_MODE. Profiling is
	// exposed only through Admin.EnableProfiling on the admin mux; never serve
	// http.DefaultServeMux (e.g. http.ListenAndServe(addr, nil)) or pprof would
	// be publicly reachable.
	"net/http/pprof"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/trace"
)

// Check is a readiness check for a dependency (Postgres, Kafka, Valkey, ...).
type Check struct {
	Name string
	Fn   func(ctx context.Context) error
}

// Admin holds the health/metrics server and the extra routes of a service.
type Admin struct {
	Registry   *prometheus.Registry
	Registerer prometheus.Registerer
	Mux        *http.ServeMux

	addr          string
	checks        []Check
	server        *http.Server
	readyHandler  http.HandlerFunc
	profilingOnce sync.Once
}

// NewAdmin creates an admin server with /healthz, /readyz and /metrics.
func NewAdmin(service, addr string, checks ...Check) *Admin {
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector())
	registry.MustRegister(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	mux := http.NewServeMux()
	a := &Admin{
		Registry:   registry,
		Registerer: prometheus.WrapRegistererWith(prometheus.Labels{"service": service}, registry),
		Mux:        mux,
		addr:       addr,
		checks:     checks,
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	a.readyHandler = a.readyz
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		a.readyHandler(w, r)
	})
	mux.Handle("GET /metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{EnableOpenMetrics: true}))
	a.server = &http.Server{Addr: addr, Handler: mux}
	return a
}

// EnableProfiling registers the net/http/pprof handlers on the admin mux under
// /debug/pprof/. It is opt-in and must only be called for DEV_MODE services,
// never on the public HTTP server. Calling it more than once is a no-op.
func (a *Admin) EnableProfiling() {
	a.profilingOnce.Do(func() {
		a.Mux.HandleFunc("/debug/pprof/", pprof.Index)
		a.Mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		a.Mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		a.Mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		a.Mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
		for _, name := range []string{
			"goroutine", "heap", "allocs", "block", "mutex", "threadcreate",
		} {
			a.Mux.Handle("/debug/pprof/"+name, pprof.Handler(name))
		}
	})
}

// AddCheck registers an extra readiness check.
func (a *Admin) AddCheck(c Check) {
	a.checks = append(a.checks, c)
}

// SetReadyHandler replaces the /readyz handler. It must be called before the
// admin server starts. A nil handler restores the default implementation.
func (a *Admin) SetReadyHandler(h http.HandlerFunc) {
	if h == nil {
		h = a.readyz
	}
	a.readyHandler = h
}

// Server returns the underlying HTTP server so a main can pass it to Run.
func (a *Admin) Server() *http.Server {
	return a.server
}

func (a *Admin) readyz(w http.ResponseWriter, r *http.Request) {
	type result struct {
		name string
		err  error
	}
	results := make([]result, len(a.checks))
	var wg sync.WaitGroup
	for i, c := range a.checks {
		wg.Add(1)
		go func(i int, c Check) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if c.Fn == nil {
				results[i] = result{name: c.Name, err: fmt.Errorf("check %s has no function", c.Name)}
				return
			}
			results[i] = result{name: c.Name, err: c.Fn(ctx)}
		}(i, c)
	}
	wg.Wait()

	failed := make(map[string]string)
	for _, res := range results {
		if res.err != nil {
			failed[res.name] = res.err.Error()
		}
	}
	if len(failed) != 0 {
		WriteJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status": "unavailable",
			"failed": failed,
		})
		return
	}
	WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// Run starts all servers and blocks until ctx is canceled or a server fails.
// On cancellation every server gets a graceful shutdown with a 20 s timeout.
func Run(ctx context.Context, servers ...*http.Server) error {
	errCh := make(chan error, len(servers)+1)
	for _, s := range servers {
		s := s
		go func() {
			if err := s.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

	var runErr error
	select {
	case runErr = <-errCh:
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var errs []error
	for _, s := range servers {
		if err := s.Shutdown(shutdownCtx); err != nil {
			errs = append(errs, fmt.Errorf("httpx: shutdown: %w", err))
		}
	}
	return errors.Join(runErr, errors.Join(errs...))
}

// SignalContext is canceled on SIGINT or SIGTERM.
func SignalContext(parent context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
}

type patternKey struct{}

type patternHolder struct {
	value   string
	traceID string
}

type httpMetrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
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

func newHTTPMetrics(reg prometheus.Registerer) *httpMetrics {
	m := &httpMetrics{
		requests: registerOrReuse(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rm_http_requests_total",
			Help: "Total number of HTTP requests.",
		}, []string{"route", "method", "code"})),
		duration: registerOrReuse(reg, prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "rm_http_request_duration_seconds",
			Help: "HTTP request duration in seconds.",
		}, []string{"route", "method"})),
	}
	return m
}

// Middleware adds an OTel span, W3C propagation, the rm_http_* metrics and
// panic recovery. The route label comes from r.Pattern (Go 1.22 ServeMux).
func Middleware(service string, reg prometheus.Registerer, next http.Handler) http.Handler {
	m := newHTTPMetrics(reg)

	// otelhttp clones the request before calling next; the holder survives the
	// clone through the context so the pattern set by ServeMux can be read back.
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h, ok := r.Context().Value(patternKey{}).(*patternHolder); ok {
			if sc := trace.SpanContextFromContext(r.Context()); sc.IsValid() {
				h.traceID = sc.TraceID().String()
			}
		}
		next.ServeHTTP(w, r)
		if h, ok := r.Context().Value(patternKey{}).(*patternHolder); ok {
			h.value = r.Pattern
		}
	})
	instrumented := otelhttp.NewHandler(wrapped, "http.server")

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		holder := &patternHolder{}
		r = r.WithContext(context.WithValue(r.Context(), patternKey{}, holder))

		rec := newStatusRecorder(w)
		func() {
			defer func() {
				if p := recover(); p != nil {
					slog.Default().With("service", service).Error("panic in HTTP handler",
						"route", routeOf(r, holder), "panic", fmt.Sprint(p))
					if !rec.wrote {
						WriteError(rec, http.StatusInternalServerError, "internal", "internal server error")
					}
				}
			}()
			instrumented.ServeHTTP(rec, r)
		}()

		route := routeOf(r, holder)
		m.requests.WithLabelValues(route, r.Method, strconv.Itoa(rec.status)).Inc()
		observer := m.duration.WithLabelValues(route, r.Method)
		elapsed := time.Since(start).Seconds()
		if holder != nil && holder.traceID != "" {
			if exemplarObserver, ok := observer.(prometheus.ExemplarObserver); ok {
				exemplarObserver.ObserveWithExemplar(elapsed, prometheus.Labels{"trace_id": holder.traceID})
				return
			}
		}
		observer.Observe(elapsed)
	})
}

func routeOf(r *http.Request, holder *patternHolder) string {
	if holder != nil && holder.value != "" {
		return holder.value
	}
	if r.Pattern != "" {
		return r.Pattern
	}
	return "unmatched"
}

// statusRecorder captures the response code and keeps optional interfaces usable.
type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func newStatusRecorder(w http.ResponseWriter) *statusRecorder {
	return &statusRecorder{ResponseWriter: w, status: http.StatusOK}
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.wrote {
		return
	}
	s.status = code
	s.wrote = true
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(p []byte) (int, error) {
	if !s.wrote {
		s.WriteHeader(http.StatusOK)
	}
	return s.ResponseWriter.Write(p)
}

func (s *statusRecorder) Unwrap() http.ResponseWriter {
	return s.ResponseWriter
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := s.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("httpx: hijacking not supported")
}

// WriteJSON writes v as JSON with the given status code.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type errorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

// WriteError writes the standard {"error": code, "message": msg} body.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	WriteJSON(w, status, errorBody{Error: code, Message: message})
}

// DecodeJSON decodes the request body, allowing unknown fields. An empty body is an error.
func DecodeJSON(r *http.Request, v any, maxBytes int64) error {
	if maxBytes <= 0 {
		maxBytes = 1 << 20 // 1 MiB
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBytes))
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("httpx: decode JSON: %w", err)
	}
	return nil
}
