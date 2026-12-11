package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHealthz(t *testing.T) {
	a := NewAdmin("svc", ":0")
	rec := httptest.NewRecorder()
	a.Server().Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"status":"ok"}`, rec.Body.String())
}

func TestReadyOK(t *testing.T) {
	a := NewAdmin("svc", ":0", Check{Name: "db", Fn: func(context.Context) error { return nil }})
	rec := httptest.NewRecorder()
	a.Server().Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"status":"ok"}`, rec.Body.String())
}

func TestReadyFailed(t *testing.T) {
	a := NewAdmin("svc", ":0", Check{
		Name: "kafka",
		Fn:   func(context.Context) error { return errors.New("broker down") },
	})
	a.AddCheck(Check{Name: "valkey", Fn: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}})

	rec := httptest.NewRecorder()
	a.Server().Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)

	var body struct {
		Status string            `json:"status"`
		Failed map[string]string `json:"failed"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "unavailable", body.Status)
	assert.Equal(t, "broker down", body.Failed["kafka"])
	assert.Contains(t, body.Failed["valkey"], "context deadline exceeded")
}

func TestMetricsEndpoint(t *testing.T) {
	a := NewAdmin("svc", ":0")
	rec := httptest.NewRecorder()
	a.Server().Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "go_goroutines")
}

func TestMiddlewareMetricsUsePattern(t *testing.T) {
	a := NewAdmin("svc", ":0")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /hello", func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]string{"ok": "yes"})
	})
	handler := Middleware("svc", a.Registerer, mux)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/hello", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	families, err := a.Registry.Gather()
	require.NoError(t, err)
	found := false
	for _, mf := range families {
		if mf.GetName() != "rm_http_requests_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			labels := make(map[string]string)
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["route"] == "GET /hello" && labels["method"] == "GET" &&
				labels["code"] == "200" && m.GetCounter().GetValue() >= 1 {
				found = true
				assert.Equal(t, "svc", labels["service"])
			}
		}
	}
	assert.True(t, found, "rm_http_requests_total with route=GET /hello not found")
}

func TestMiddlewareRecoversPanic(t *testing.T) {
	a := NewAdmin("svc", ":0")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /panic", func(http.ResponseWriter, *http.Request) { panic("boom") })
	handler := Middleware("svc", a.Registerer, mux)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panic", nil))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Contains(t, rec.Body.String(), `"error":"internal"`)
}

func TestWriteJSONAndError(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteJSON(rec, http.StatusCreated, map[string]string{"id": "r1"})
	assert.Equal(t, http.StatusCreated, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.JSONEq(t, `{"id":"r1"}`, rec.Body.String())

	rec = httptest.NewRecorder()
	WriteError(rec, http.StatusBadRequest, "invalid_query", "bad query")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.JSONEq(t, `{"error":"invalid_query","message":"bad query"}`, rec.Body.String())
}

func TestDecodeJSON(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"x","unknown":1}`))
	var p payload
	require.NoError(t, DecodeJSON(req, &p, 1024))
	assert.Equal(t, "x", p.Name)

	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(""))
	require.Error(t, DecodeJSON(req, &p, 1024))
}

func TestRunStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	srv := &http.Server{Addr: "127.0.0.1:0", Handler: http.NewServeMux()}

	done := make(chan error, 1)
	go func() { done <- Run(ctx, srv) }()
	cancel()

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return within 2 s after cancellation")
	}
}

func TestSignalContext(t *testing.T) {
	ctx, stop := SignalContext(context.Background())
	require.NotNil(t, ctx)
	stop()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("SignalContext was not canceled by stop")
	}
}
