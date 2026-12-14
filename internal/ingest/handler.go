// Package ingest implements Location Ingest (B01): it validates batches of
// events.LocationItem, produces the valid ones to the locations topic and only
// responds after the Kafka ack, which preserves the per-entity order
// (architecture.md, flow 1).
package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/httpx"
	"ridematching/internal/platform/otelx"
)

// produceTimeout bounds the synchronous produce of one batch. It is shorter
// than the public server WriteTimeout (15s).
const produceTimeout = 5 * time.Second

// codeMethodNotAllowed is the 405 error code of the route.
const codeMethodNotAllowed = "method_not_allowed"

// Handler serves POST /v1/locations.
type Handler struct {
	producer Producer
	maxBatch int
	metrics  *Metrics
	logger   *slog.Logger
}

// NewHandler builds the ingest handler. maxBatch is INGEST_MAX_BATCH.
func NewHandler(producer Producer, maxBatch int, metrics *Metrics, logger *slog.Logger) *Handler {
	return &Handler{producer: producer, maxBatch: maxBatch, metrics: metrics, logger: logger}
}

// ServeHTTP implements the handler flow of the task: decode, validate each
// item, produce the valid ones synchronously and only then respond.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		httpx.WriteError(w, http.StatusMethodNotAllowed, codeMethodNotAllowed, "only POST is allowed")
		return
	}

	start := time.Now()
	code := http.StatusOK
	defer func() {
		h.metrics.RequestDuration.WithLabelValues(strconv.Itoa(code)).Observe(time.Since(start).Seconds())
		switch code {
		case http.StatusOK, http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusServiceUnavailable:
			h.metrics.Batches.WithLabelValues(strconv.Itoa(code)).Inc()
		}
	}()

	r.Body = http.MaxBytesReader(w, r.Body, api.IngestMaxBodyBytes)
	var batch api.LocationBatch
	if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			code = http.StatusRequestEntityTooLarge
			httpx.WriteError(w, code, api.ErrBodyTooLarge, fmt.Sprintf("body exceeds %d bytes", api.IngestMaxBodyBytes))
			return
		}
		code = http.StatusBadRequest
		httpx.WriteError(w, code, api.ErrInvalidBody, "invalid JSON body")
		return
	}
	otelx.SetAttributes(r.Context(),
		semconv.MessagingSystemKey.String("kafka"),
		semconv.MessagingDestinationNameKey.String(events.TopicLocations),
		semconv.MessagingBatchMessageCountKey.Int(len(batch.Items)),
	)
	if batch.Items == nil {
		code = http.StatusBadRequest
		httpx.WriteError(w, code, api.ErrInvalidBody, "items is required")
		return
	}
	h.metrics.BatchSize.Observe(float64(len(batch.Items)))
	if len(batch.Items) > h.maxBatch {
		code = http.StatusRequestEntityTooLarge
		httpx.WriteError(w, code, api.ErrBatchTooLarge, fmt.Sprintf("batch has %d items, maximum is %d", len(batch.Items), h.maxBatch))
		return
	}

	accepted := make([]*kgo.Record, 0, len(batch.Items))
	rejected := make([]api.ItemRejection, 0)
	for i, item := range batch.Items {
		reason, ok := Validate(item)
		if !ok {
			rejected = append(rejected, api.ItemRejection{Index: i, Reason: reason})
			h.metrics.Items.WithLabelValues(metricResultRejected).Inc()
			h.metrics.Rejected.WithLabelValues(reason).Inc()
			continue
		}
		rec, err := toRecord(r.Context(), item)
		if err != nil {
			// LocationItem cannot fail to marshal once validated; keep the
			// handler total instead of panicking.
			h.logger.ErrorContext(r.Context(), "build location record", "error", err, "index", i)
			code = http.StatusInternalServerError
			httpx.WriteError(w, code, "internal", "internal server error")
			return
		}
		accepted = append(accepted, rec)
	}

	if len(accepted) > 0 {
		if err := h.produce(r.Context(), accepted); err != nil {
			code = http.StatusServiceUnavailable
			h.logger.WarnContext(r.Context(), "kafka produce failed", "error", err, "items", len(accepted))
			httpx.WriteError(w, code, api.ErrKafkaUnavailable, err.Error())
			return
		}
		// accepted only counts items that were acked.
		h.metrics.Items.WithLabelValues(metricResultAccepted).Add(float64(len(accepted)))
	}

	h.logger.DebugContext(r.Context(), "batch processed",
		"accepted", len(accepted), "rejected", len(rejected), "duration_ms", time.Since(start).Milliseconds())
	httpx.WriteJSON(w, http.StatusOK, api.LocationBatchResponse{Accepted: len(accepted), Rejected: rejected})
}

// produce calls the producer with the batch deadline and records its duration.
func (h *Handler) produce(ctx context.Context, recs []*kgo.Record) error {
	ctx, cancel := context.WithTimeout(ctx, produceTimeout)
	defer cancel()
	start := time.Now()
	err := h.producer.ProduceBatch(ctx, recs)
	result := metricResultOK
	if err != nil {
		result = metricResultError
	}
	h.metrics.ProduceDuration.WithLabelValues(result).Observe(time.Since(start).Seconds())
	return err
}
