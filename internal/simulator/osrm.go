package simulator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ridematching/internal/geo"
)

// ErrNoRoute is returned when OSRM answers with a non-Ok code (NoRoute,
// NoSegment, ...) or no route at all.
var ErrNoRoute = errors.New("simulator: no route")

// Router resolves road geometry. OSRMClient implements it; tests use fakes.
type Router interface {
	Nearest(ctx context.Context, p geo.LatLng) (geo.LatLng, error)
	Route(ctx context.Context, from, to geo.LatLng) (*Route, error)
}

const (
	osrmCallTimeout   = 3 * time.Second
	osrmMaxConcurrent = 8
	osrmMaxBodyBytes  = 8 << 20
)

// OSRMClient is the HTTP client of the OSRM server (contract §4).
type OSRMClient struct {
	baseURL string
	http    *http.Client
	sem     chan struct{}
	metrics *Metrics
	log     *slog.Logger
	sampler *logSampler
}

// NewOSRMClient creates a client for baseURL with at most 8 concurrent calls.
func NewOSRMClient(baseURL string, metrics *Metrics, log *slog.Logger) *OSRMClient {
	return &OSRMClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: 10 * time.Second},
		sem:     make(chan struct{}, osrmMaxConcurrent),
		metrics: metrics,
		log:     log,
		sampler: newLogSampler(10 * time.Second),
	}
}

// coord formats a point as "lng,lat" with 6 decimals: OSRM and GeoJSON use
// longitude first, unlike the contracts.
func coord(p geo.LatLng) string {
	return strconv.FormatFloat(p.Lng, 'f', 6, 64) + "," + strconv.FormatFloat(p.Lat, 'f', 6, 64)
}

type osrmWaypoint struct {
	Location []float64 `json:"location"`
}

type osrmNearestResponse struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Waypoints []osrmWaypoint `json:"waypoints"`
}

type osrmRouteResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Routes  []struct {
		Distance float64 `json:"distance"`
		Geometry struct {
			Coordinates [][]float64 `json:"coordinates"`
		} `json:"geometry"`
		Legs []struct {
			Annotation struct {
				Speed []float64 `json:"speed"`
			} `json:"annotation"`
		} `json:"legs"`
	} `json:"routes"`
}

// Nearest snaps p to the nearest drivable road.
func (c *OSRMClient) Nearest(ctx context.Context, p geo.LatLng) (geo.LatLng, error) {
	u := c.baseURL + "/nearest/v1/driving/" + coord(p) + "?number=1"
	var resp osrmNearestResponse
	start := time.Now()
	err := c.get(ctx, u, &resp)
	c.observe("nearest", start, err)
	if err != nil {
		return geo.LatLng{}, err
	}
	if resp.Code != "Ok" {
		return geo.LatLng{}, fmt.Errorf("%w: nearest: %s", ErrNoRoute, resp.Code)
	}
	if len(resp.Waypoints) == 0 || len(resp.Waypoints[0].Location) < 2 {
		return geo.LatLng{}, fmt.Errorf("simulator: nearest: no waypoint")
	}
	loc := resp.Waypoints[0].Location
	return geo.LatLng{Lat: loc[1], Lng: loc[0]}, nil
}

// Route returns the road route from 'from' to 'to' with geometry and speeds.
func (c *OSRMClient) Route(ctx context.Context, from, to geo.LatLng) (*Route, error) {
	u := c.baseURL + "/route/v1/driving/" + coord(from) + ";" + coord(to) +
		"?overview=full&geometries=geojson&annotations=speed&steps=false"
	var resp osrmRouteResponse
	start := time.Now()
	err := c.get(ctx, u, &resp)
	c.observe("route", start, err)
	if err != nil {
		return nil, err
	}
	if resp.Code != "Ok" {
		return nil, fmt.Errorf("%w: route: %s", ErrNoRoute, resp.Code)
	}
	if len(resp.Routes) == 0 {
		return nil, fmt.Errorf("%w: route: empty routes", ErrNoRoute)
	}
	rt := resp.Routes[0]
	points := make([]geo.LatLng, 0, len(rt.Geometry.Coordinates))
	for _, c := range rt.Geometry.Coordinates {
		if len(c) < 2 {
			continue
		}
		points = append(points, geo.LatLng{Lat: c[1], Lng: c[0]})
	}
	var speeds []float64
	if len(rt.Legs) > 0 {
		speeds = rt.Legs[0].Annotation.Speed
	}
	if len(speeds) != len(points)-1 {
		if len(speeds) > 0 && c.log != nil {
			c.log.Debug("osrm: speed annotation size mismatch, ignoring speeds",
				"coords", len(points), "speeds", len(speeds))
		}
		speeds = nil
	}
	route, err := NewRoute(points, speeds)
	if err != nil {
		return nil, fmt.Errorf("simulator: osrm route: %w", err)
	}
	return route, nil
}

// WaitReady polls Nearest at the map center with exponential backoff until
// OSRM answers or max elapses (the graph may still be loading at boot).
func (c *OSRMClient) WaitReady(ctx context.Context, max time.Duration, log *slog.Logger) error {
	deadline := time.Now().Add(max)
	backoff := 500 * time.Millisecond
	for {
		callCtx, cancel := context.WithTimeout(ctx, osrmCallTimeout)
		_, err := c.Nearest(callCtx, geo.MapCenter)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("simulator: osrm not ready after %s: %w", max, err)
		}
		if log != nil {
			log.Debug("osrm not ready, retrying", "err", err, "backoff", backoff)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if backoff < 5*time.Second {
			backoff *= 2
		}
	}
}

func (c *OSRMClient) get(ctx context.Context, url string, out any) error {
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-c.sem }()

	callCtx, cancel := context.WithTimeout(ctx, osrmCallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("simulator: osrm request: %w", err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("simulator: osrm: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("simulator: osrm: http %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, osrmMaxBodyBytes)).Decode(out); err != nil {
		return fmt.Errorf("simulator: osrm decode: %w", err)
	}
	return nil
}

func (c *OSRMClient) observe(endpoint string, start time.Time, err error) {
	result := "ok"
	if err != nil {
		result = "error"
		if c.log != nil && c.sampler.allow("osrm_"+endpoint) {
			c.log.Warn("osrm call failed", "endpoint", endpoint, "err", err)
		}
	}
	if c.metrics == nil {
		return
	}
	c.metrics.OSRMSeconds.WithLabelValues(endpoint, result).Observe(time.Since(start).Seconds())
}
