package rideapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/ride"
	"ridematching/internal/platform/devauth"
	"ridematching/internal/platform/faults"
	"ridematching/internal/platform/otelx"
)

// Config holds the values assembled once at process start.
type Config struct {
	ServiceName     string
	Timing          ride.Timing
	RideIDNamespace uuid.UUID
	DevMode         bool
	DevSecret       []byte
	TimeWarp        int
}

// Deps are the dependencies of the HTTP layer.
type Deps struct {
	Temporal   Temporal
	Store      Store
	Positions  Positions
	SimWarp    SimWarp
	Faults     *faults.Registry
	Config     Config
	Logger     *slog.Logger
	Registerer prometheus.Registerer
	Now        func() time.Time
}

// Server serves the Ride API routes.
type Server struct {
	temporal   Temporal
	store      Store
	positions  Positions
	simWarp    SimWarp
	faults     *faults.Registry
	cfg        Config
	log        *slog.Logger
	registerer prometheus.Registerer
	metrics    *Metrics
	now        func() time.Time
}

// New builds a Server, filling in sensible defaults for optional deps.
func New(deps Deps) *Server {
	s := &Server{
		temporal:   deps.Temporal,
		store:      deps.Store,
		positions:  deps.Positions,
		simWarp:    deps.SimWarp,
		faults:     deps.Faults,
		cfg:        deps.Config,
		log:        deps.Logger,
		registerer: deps.Registerer,
		now:        deps.Now,
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.registerer == nil {
		s.registerer = prometheus.NewRegistry()
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.simWarp == nil {
		// New() must keep working without the sim:config reader: fall back to
		// the boot TIME_WARP.
		s.simWarp = staticWarp{warp: s.cfg.TimeWarp}
	}
	if s.faults == nil {
		s.faults = faults.New(nil)
	}
	s.metrics = NewMetrics(s.registerer)
	return s
}

// currentWarp returns the warp in effect now, guarded to the contract range
// minimum so a bad value can never produce a zero or negative duration.
func (s *Server) currentWarp(ctx context.Context) int {
	w := s.simWarp.Warp(ctx)
	if w < minWarp {
		return minWarp
	}
	return w
}

// Handler returns the complete HTTP handler: W3C propagation (otelhttp), the
// rideapi metrics/log middleware, JWT authentication and a mux with the exact
// contract routes. The route label is the mux pattern, never the raw path.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/rides", s.createRide)
	mux.HandleFunc("GET /v1/rides", s.snapshot)
	mux.HandleFunc("GET /v1/rides/{id}", s.getRide)
	mux.HandleFunc("PUT /v1/rides/{id}/mode", s.setMode)
	mux.HandleFunc("POST /v1/rides/{id}/arrived", s.arrived)
	mux.HandleFunc("POST /v1/rides/{id}/start", s.start)
	mux.HandleFunc("POST /v1/rides/{id}/complete", s.complete)
	mux.HandleFunc("POST /v1/rides/{id}/cancel", s.cancel)
	mux.HandleFunc("POST /v1/offers/{offer_id}/accept", s.acceptOffer)
	mux.HandleFunc("POST /v1/offers/{offer_id}/reject", s.rejectOffer)
	if s.cfg.DevMode {
		mux.HandleFunc("POST /v1/dev/token", s.devToken)
		mux.HandleFunc("GET /v1/dev/rides/search", s.searchRides)
		mux.HandleFunc("GET /v1/dev/faults", s.listFaults)
		mux.HandleFunc("POST /v1/dev/faults", s.setFault)
		mux.HandleFunc("DELETE /v1/dev/faults", s.deleteFault)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, api.ErrNotFound, "route not found")
	})
	// The fault middleware runs after authentication and outside the control
	// routes, so an injected HTTP error can never lock the operator out of
	// clearing it.
	return otelhttp.NewHandler(s.observe(s.authMiddleware(s.faultMiddleware(mux))), "rideapi.http")
}

// requestState is installed once by observe and shared across the request.
// Keeping claims and log fields in this struct avoids request clones between
// the mux and the middleware, so r.Pattern stays visible to observe.
type requestState struct {
	fields map[string]any
	claims *devauth.Claims
}

type stateKey struct{}

func stateFrom(r *http.Request) *requestState {
	st, _ := r.Context().Value(stateKey{}).(*requestState)
	return st
}

// addLogField attaches ride_id/driver_id/offer_id to the request's JSON log
// and to the active HTTP span.
func addLogField(r *http.Request, key string, value any) {
	if st := stateFrom(r); st != nil {
		st.fields[key] = value
	}
	setSpanAttribute(r, key, value)
}

// setSpanAttribute adds one domain attribute to the request's active span.
func setSpanAttribute(r *http.Request, key string, value any) {
	switch v := value.(type) {
	case string:
		otelx.SetAttributes(r.Context(), attribute.String(key, v))
	case int:
		otelx.SetAttributes(r.Context(), attribute.Int(key, v))
	}
}

func (s *Server) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		st := &requestState{fields: map[string]any{}}
		r = r.WithContext(context.WithValue(r.Context(), stateKey{}, st))

		rec := newStatusRecorder(w)
		func() {
			defer func() {
				if p := recover(); p != nil {
					s.log.Error("panic in HTTP handler", "panic", fmt.Sprint(p))
					if !rec.wrote {
						writeError(rec, http.StatusInternalServerError, "internal", "internal server error")
					}
				}
			}()
			next.ServeHTTP(rec, r)
		}()

		route := r.Pattern
		if route == "" {
			route = "unmatched"
		}
		d := time.Since(start)
		s.metrics.observeRequest(route, rec.status, d)

		args := []any{
			"route", route,
			"code", rec.status,
			"duration_ms", d.Milliseconds(),
		}
		for k, v := range st.fields {
			args = append(args, k, v)
		}
		// InfoContext lets logx inject trace_id/span_id from the OTel span.
		s.log.InfoContext(r.Context(), "request", args...)
	})
}

// statusRecorder captures the HTTP status without suppressing optional
// interfaces used by net/http.
type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func newStatusRecorder(w http.ResponseWriter) *statusRecorder {
	return &statusRecorder{ResponseWriter: w, status: http.StatusOK}
}

func (w *statusRecorder) WriteHeader(code int) {
	if w.wrote {
		return
	}
	w.status = code
	w.wrote = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusRecorder) Write(p []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusRecorder) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// parseRideID parses the {id} path value; an invalid UUID is a 404 (C19).
func parseRideID(w http.ResponseWriter, r *http.Request) (uuid.UUID, string, bool) {
	idStr := r.PathValue("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		writeError(w, http.StatusNotFound, api.ErrNotFound, "ride not found")
		return uuid.Nil, "", false
	}
	return id, idStr, true
}

func (s *Server) readRide(w http.ResponseWriter, ctx context.Context, id uuid.UUID) (RideRow, bool) {
	row, err := s.store.GetRide(ctx, id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, api.ErrNotFound, "ride not found")
		return RideRow{}, false
	}
	if err != nil {
		s.dependencyError(w, "postgres", err)
		return RideRow{}, false
	}
	return row, true
}

func (s *Server) dependencyError(w http.ResponseWriter, dep string, err error) {
	s.log.Error("dependency unavailable", "dependency", dep, "error", err)
	writeError(w, http.StatusServiceUnavailable, api.ErrDependencyUnavailable, dep+" unavailable")
}

// handleUpdateError maps a Temporal error to the HTTP contract. It returns
// true when the Update succeeded and the caller should write its 2xx body.
func (s *Server) handleUpdateError(w http.ResponseWriter, name string, err error,
	rejections map[string]int, goneCode string, goneStatus int) bool {
	if err == nil {
		s.metrics.observeUpdate(name, "ok")
		return true
	}

	var rejected RejectedError
	if errors.As(err, &rejected) {
		s.metrics.observeUpdate(name, "rejected")
		s.log.Warn("validator rejection", "update", name, "code", rejected.Code)
		status := http.StatusConflict
		if mapped, ok := rejections[rejected.Code]; ok {
			status = mapped
		}
		writeError(w, status, rejected.Code, "workflow rejected the update")
		return false
	}
	if errors.Is(err, ErrWorkflowGone) {
		s.metrics.observeUpdate(name, "gone")
		writeError(w, goneStatus, goneCode, "ride already finished")
		return false
	}
	s.metrics.observeUpdate(name, "error")
	writeError(w, http.StatusServiceUnavailable, api.ErrDependencyUnavailable, "temporal unavailable")
	return false
}
