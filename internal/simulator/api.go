package simulator

import (
	"errors"
	"io"
	"log/slog"
	"net/http"

	"ridematching/internal/contracts/api"
	"ridematching/internal/platform/httpx"
)

const apiMaxBodyBytes = 1 << 20

// API serves the simulator control routes under /v1/sim.
type API struct {
	engine   *Engine
	store    ConfigBackend
	defaults api.SimConfig
	limits   Limits
	log      *slog.Logger
}

// NewAPI creates the control handlers. defaults is the SimConfig used when
// sim:config does not exist.
func NewAPI(engine *Engine, store ConfigBackend, defaults api.SimConfig, limits Limits, log *slog.Logger) *API {
	return &API{engine: engine, store: store, defaults: defaults, limits: limits, log: log}
}

// Register adds the control routes to mux.
func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/sim/config", a.getConfig)
	mux.HandleFunc("PUT /v1/sim/config", a.putConfig)
	mux.HandleFunc("GET /v1/sim/stats", a.getStats)
}

func (a *API) getConfig(w http.ResponseWriter, r *http.Request) {
	cfg, found, err := a.store.Get(r.Context())
	switch {
	case errors.Is(err, ErrInvalidStoredConfig):
		a.log.Error("invalid sim:config in valkey, responding defaults", "err", err)
		cfg, found = a.defaults, true
	case err != nil:
		httpx.WriteError(w, http.StatusServiceUnavailable, api.ErrDependencyUnavailable, "valkey unavailable")
		return
	}
	if !found {
		cfg = a.defaults
	}
	cfg = WithWarpDefault(cfg, a.defaults.TimeWarp)
	httpx.WriteJSON(w, http.StatusOK, cfg)
}

func (a *API) putConfig(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, apiMaxBodyBytes))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, api.ErrInvalidBody, "cannot read body")
		return
	}
	current, found, err := a.store.Get(r.Context())
	switch {
	case errors.Is(err, ErrInvalidStoredConfig):
		a.log.Error("invalid sim:config in valkey, merging over defaults", "err", err)
		current, found = a.defaults, true
	case err != nil:
		httpx.WriteError(w, http.StatusServiceUnavailable, api.ErrDependencyUnavailable, "valkey unavailable")
		return
	}
	if !found {
		current = a.defaults
	}
	current = WithWarpDefault(current, a.defaults.TimeWarp)
	merged, err := MergeJSON(current, body)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, api.ErrInvalidBody, err.Error())
		return
	}
	if err := Validate(merged, a.limits); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, api.ErrInvalidBody, err.Error())
		return
	}
	if err := a.store.Set(r.Context(), merged); err != nil {
		a.log.Error("cannot store sim:config", "err", err)
		httpx.WriteError(w, http.StatusServiceUnavailable, api.ErrDependencyUnavailable, "valkey unavailable")
		return
	}
	a.engine.ApplyConfig(merged)
	httpx.WriteJSON(w, http.StatusOK, merged)
}

func (a *API) getStats(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, a.engine.Stats())
}
