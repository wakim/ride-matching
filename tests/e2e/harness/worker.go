//go:build e2e

package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ridematching/internal/contracts/api"
)

// ErrMetricNotFound is returned when the exposition has no sample of the
// requested metric (a counter vector with no observed labels yet, for example).
var ErrMetricNotFound = errors.New("metric not found")

// Worker is the client of the worker admin server (E2E_WORKER_ADMIN_URL).
type Worker struct {
	AdminURL string
}

// Pause calls POST /debug/pause; the pause is global (Valkey key), so any pod
// is enough.
func (w *Worker) Pause(ctx context.Context, seconds int) error {
	raw, err := json.Marshal(api.PauseRequest{Seconds: seconds})
	if err != nil {
		return fmt.Errorf("marshal pause request: %w", err)
	}
	url := strings.TrimRight(w.AdminURL, "/") + "/debug/pause"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("build pause request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	if resp.StatusCode != http.StatusNoContent {
		hint := ""
		if resp.StatusCode == http.StatusNotFound {
			hint = " (is DEV_MODE=true set on the worker?)"
		}
		return fmt.Errorf("POST %s: HTTP %d%s: %s", url, resp.StatusCode, hint, strings.TrimSpace(string(body)))
	}
	return nil
}

// SumMetricAcrossPods sums one metric over every pod matching selector,
// scraping each pod's admin port through its own port-forward. labelFilter is
// an optional substring of the label block, e.g. `result="taken"`.
func SumMetricAcrossPods(ctx context.Context, kube *Kube, namespace, selector, metric, labelFilter string) (float64, error) {
	pods, err := kube.PodsByLabel(ctx, namespace, selector)
	if err != nil {
		return 0, err
	}
	if len(pods) == 0 {
		return 0, fmt.Errorf("no pod with selector %q in %s", selector, namespace)
	}
	var sum float64
	for _, pod := range pods {
		port, err := FreePort()
		if err != nil {
			return 0, err
		}
		pf, err := StartPortForward(ctx, kube, namespace, "pod/"+pod, port, 9090)
		if err != nil {
			return 0, fmt.Errorf("pod %s: %w", pod, err)
		}
		value, scrapeErr := ScrapeMetric(ctx, fmt.Sprintf("http://127.0.0.1:%d/metrics", port), metric, labelFilter)
		pf.Stop()
		if scrapeErr != nil && !errors.Is(scrapeErr, ErrMetricNotFound) {
			return 0, fmt.Errorf("pod %s: %w", pod, scrapeErr)
		}
		sum += value
	}
	return sum, nil
}

// ScrapeMetric sums every sample of metric in the Prometheus text exposition
// at url, optionally keeping only the samples whose label block contains
// labelFilter.
func ScrapeMetric(ctx context.Context, url, metric, labelFilter string) (float64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, fmt.Errorf("build metrics request: %w", err)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("GET %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	return ParseMetric(resp.Body, metric, labelFilter)
}

// ParseMetric sums the samples of metric in a Prometheus text exposition.
func ParseMetric(r io.Reader, metric, labelFilter string) (float64, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var sum float64
	found := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		nameAndLabels, valueStr, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		name := nameAndLabels
		labels := ""
		if idx := strings.IndexByte(nameAndLabels, '{'); idx >= 0 {
			name = nameAndLabels[:idx]
			labels = nameAndLabels[idx:]
		}
		if name != metric {
			continue
		}
		if labelFilter != "" && !strings.Contains(labels, labelFilter) {
			continue
		}
		value, err := strconv.ParseFloat(strings.TrimSpace(valueStr), 64)
		if err != nil {
			continue
		}
		sum += value
		found = true
	}
	if err := scanner.Err(); err != nil {
		return 0, fmt.Errorf("read metrics: %w", err)
	}
	if !found {
		return 0, fmt.Errorf("%w: %s%s", ErrMetricNotFound, metric, labelFilter)
	}
	return sum, nil
}
