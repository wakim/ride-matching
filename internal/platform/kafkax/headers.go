package kafkax

import (
	"context"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// SetHeader replaces an existing header with the same key or appends it.
func SetHeader(r *kgo.Record, key, value string) {
	for i := range r.Headers {
		if r.Headers[i].Key == key {
			r.Headers[i].Value = []byte(value)
			return
		}
	}
	r.Headers = append(r.Headers, kgo.RecordHeader{Key: key, Value: []byte(value)})
}

// Header returns the last value for key.
func Header(r *kgo.Record, key string) (string, bool) {
	value := ""
	found := false
	for _, h := range r.Headers {
		if h.Key == key {
			value, found = string(h.Value), true
		}
	}
	return value, found
}

// RecordCarrier adapts Kafka headers to OTel's TextMapCarrier.
type RecordCarrier struct{ R *kgo.Record }

var _ propagation.TextMapCarrier = (*RecordCarrier)(nil)

// Get returns the header value for a key.
func (c RecordCarrier) Get(key string) string {
	value, _ := Header(c.R, key)
	return value
}

// Set stores a header, replacing an existing one.
func (c RecordCarrier) Set(key, value string) {
	if c.R != nil {
		SetHeader(c.R, key, value)
	}
}

// Keys lists the distinct header keys of the record.
func (c RecordCarrier) Keys() []string {
	keys := make([]string, 0, len(c.R.Headers))
	seen := make(map[string]struct{}, len(c.R.Headers))
	for _, h := range c.R.Headers {
		if _, ok := seen[h.Key]; !ok {
			seen[h.Key] = struct{}{}
			keys = append(keys, h.Key)
		}
	}
	return keys
}

// InjectTrace writes the active W3C context into the record headers.
func InjectTrace(ctx context.Context, r *kgo.Record) {
	if r == nil {
		return
	}
	otel.GetTextMapPropagator().Inject(ctx, RecordCarrier{R: r})
}

// ExtractTrace reads a W3C context from the record headers.
func ExtractTrace(ctx context.Context, r *kgo.Record) context.Context {
	if r == nil {
		return ctx
	}
	return otel.GetTextMapPropagator().Extract(ctx, RecordCarrier{R: r})
}
