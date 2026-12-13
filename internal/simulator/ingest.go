package simulator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/kafkax"
)

const (
	defaultIngestMaxBatch = 5000
	ingestRequestTimeout  = 10 * time.Second
	ingestMaxRespBytes    = 1 << 20
)

// IngestClient sends location batches to POST /v1/locations. It is
// synchronous: Send returns only after Ingest answered every sub-batch, so a
// pod never has two batches in flight and per-entity order is preserved.
type IngestClient struct {
	url      string
	maxBatch int
	http     *http.Client
	metrics  *Metrics
	schema   *kafkax.Registry
	log      *slog.Logger
	sampler  *logSampler
}

// NewIngestClient creates a client for the Ingest base URL. maxBatch caps the
// items per request (INGEST_MAX_BATCH, default 5000). schema may be nil: when
// set, items that do not match the locations schema are counted and dropped.
func NewIngestClient(url string, maxBatch int, metrics *Metrics, schema *kafkax.Registry, log *slog.Logger) *IngestClient {
	if maxBatch <= 0 {
		maxBatch = defaultIngestMaxBatch
	}
	return &IngestClient{
		url:      strings.TrimRight(url, "/") + "/v1/locations",
		maxBatch: maxBatch,
		http:     &http.Client{Timeout: ingestRequestTimeout, Transport: otelhttp.NewTransport(http.DefaultTransport)},
		metrics:  metrics,
		schema:   schema,
		log:      log,
		sampler:  newLogSampler(10 * time.Second),
	}
}

// Send delivers items in sub-batches of maxBatch, each one waiting for the
// response of the previous one. Items that do not match the locations schema
// are counted and dropped before sending.
func (c *IngestClient) Send(ctx context.Context, items []events.LocationItem) error {
	if c.schema.Enabled() {
		valid := make([]events.LocationItem, 0, len(items))
		for _, it := range items {
			body, err := json.Marshal(it)
			if err != nil {
				return fmt.Errorf("simulator: marshal location: %w", err)
			}
			if err := c.schema.ValidateLocation(body); err != nil {
				c.log.Warn("dropping location that does not match the schema", "entity_id", it.EntityID, "err", err)
				continue
			}
			valid = append(valid, it)
		}
		items = valid
	}
	for start := 0; start < len(items); start += c.maxBatch {
		end := start + c.maxBatch
		if end > len(items) {
			end = len(items)
		}
		if err := c.sendOne(ctx, items[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func (c *IngestClient) sendOne(ctx context.Context, items []events.LocationItem) error {
	body, err := json.Marshal(api.LocationBatch{Items: items})
	if err != nil {
		return fmt.Errorf("simulator: marshal locations: %w", err)
	}
	backoff := 250 * time.Millisecond
	for {
		retry, err := c.post(ctx, body, len(items))
		if err != nil {
			return err
		}
		if !retry {
			return nil
		}
		if err := sleepCtx(ctx, backoff); err != nil {
			return err
		}
		if backoff < time.Second {
			backoff *= 2
		} else {
			backoff = time.Second
		}
	}
}

// post sends one body and returns retry=true when the same bytes must be
// resent (503, another 5xx or a network error).
func (c *IngestClient) post(ctx context.Context, body []byte, itemCount int) (retry bool, err error) {
	reqCtx, cancel := context.WithTimeout(ctx, ingestRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return false, fmt.Errorf("simulator: ingest request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		c.countError("network")
		if c.sampler.allow("network") {
			c.log.Warn("ingest request failed, retrying", "err", err)
		}
		return true, nil
	}
	defer func() { _ = resp.Body.Close() }()
	payload, _ := io.ReadAll(io.LimitReader(resp.Body, ingestMaxRespBytes))
	switch {
	case resp.StatusCode == http.StatusOK:
		var out api.LocationBatchResponse
		if err := json.Unmarshal(payload, &out); err != nil {
			return false, fmt.Errorf("simulator: ingest response: %w", err)
		}
		c.observeResponse(out, itemCount)
		return false, nil
	case resp.StatusCode == http.StatusServiceUnavailable:
		c.countError("unavailable")
		if c.sampler.allow("unavailable") {
			c.log.Warn("ingest unavailable, retrying the same batch", "status", resp.StatusCode, "body", string(payload))
		}
		return true, nil
	case resp.StatusCode >= 500:
		c.countError("http_5xx")
		if c.sampler.allow("http_5xx") {
			c.log.Warn("ingest server error, retrying the same batch", "status", resp.StatusCode, "body", string(payload))
		}
		return true, nil
	default:
		c.countError("bad_request")
		c.log.Error("ingest rejected the batch, discarding it", "status", resp.StatusCode, "body", string(payload))
		return false, nil
	}
}

func (c *IngestClient) observeResponse(out api.LocationBatchResponse, itemCount int) {
	if c.metrics != nil {
		c.metrics.IngestItems.WithLabelValues("accepted").Add(float64(out.Accepted))
		c.metrics.IngestItems.WithLabelValues("rejected").Add(float64(len(out.Rejected)))
	}
	for _, r := range out.Rejected {
		c.log.Debug("ingest rejected item", "index", r.Index, "reason", r.Reason)
	}
	if len(out.Rejected) > 0 && len(out.Rejected)*100 > itemCount && c.sampler.allow("rejected") {
		c.log.Warn("ingest rejected more than 1% of the batch", "rejected", len(out.Rejected), "items", itemCount)
	}
}

func (c *IngestClient) countError(reason string) {
	if c.metrics != nil {
		c.metrics.IngestErrors.WithLabelValues(reason).Inc()
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// logSampler allows at most one log per key every 'every' duration.
type logSampler struct {
	mu    sync.Mutex
	last  map[string]time.Time
	every time.Duration
}

func newLogSampler(every time.Duration) *logSampler {
	return &logSampler{last: make(map[string]time.Time), every: every}
}

func (s *logSampler) allow(key string) bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.last[key]; ok && time.Since(t) < s.every {
		return false
	}
	s.last[key] = time.Now()
	return true
}
