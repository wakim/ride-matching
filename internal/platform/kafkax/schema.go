package kafkax

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/twmb/franz-go/pkg/kgo"

	"ridematching/internal/contracts/events"
	"ridematching/schemas"
)

// DefaultSchemaRegistryURL is the default of SCHEMA_REGISTRY_URL (kafka.md).
const DefaultSchemaRegistryURL = "http://redpanda.rm-infra.svc:8081"

const (
	registryTimeout = 5 * time.Second
	registryRetries = 5
	registryBackoff = 2 * time.Second
	// compatibility is the subject compatibility level required by kafka.md.
	compatibility = "BACKWARD"
	registryBody  = 1 << 20
)

// Schema is one compiled JSON Schema of a topic value.
type Schema struct {
	subject  string
	document []byte
	id       int
	compiled *jsonschema.Schema
}

// CompileSchema compiles document as the JSON Schema of subject.
func CompileSchema(subject string, document []byte) (*Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(document))
	if err != nil {
		return nil, fmt.Errorf("kafkax: schema %s: %w", subject, err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(subject+".json", doc); err != nil {
		return nil, fmt.Errorf("kafkax: schema %s: %w", subject, err)
	}
	compiled, err := c.Compile(subject + ".json")
	if err != nil {
		return nil, fmt.Errorf("kafkax: schema %s: %w", subject, err)
	}
	return &Schema{subject: subject, document: document, compiled: compiled}, nil
}

// Subject returns the Schema Registry subject ("<topic>-value").
func (s *Schema) Subject() string { return s.subject }

// ID returns the Schema Registry id fetched at boot (0 when not registered).
func (s *Schema) ID() int { return s.id }

// Validate parses value and checks it against the schema. It is safe on a nil
// receiver.
func (s *Schema) Validate(value []byte) error {
	if s == nil {
		return nil
	}
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(value))
	if err != nil {
		return fmt.Errorf("kafkax: schema %s: invalid JSON: %w", s.subject, err)
	}
	if err := s.compiled.Validate(instance); err != nil {
		return fmt.Errorf("kafkax: schema %s: %w", s.subject, err)
	}
	return nil
}

// Registry holds the compiled schemas of the domain topics and registers them
// in the Redpanda Schema Registry at boot. A Registry with an empty URL is
// disabled: every validation passes.
type Registry struct {
	locations  *Schema
	rideEvents *Schema
	metrics    *SchemaMetrics
	log        *slog.Logger
	disabled   bool
}

// NewRegistry compiles the embedded schemas and, unless url is empty,
// registers both subjects (idempotent) with BACKWARD compatibility.
func NewRegistry(ctx context.Context, url string, metrics *SchemaMetrics, log *slog.Logger) (*Registry, error) {
	if log == nil {
		log = slog.Default()
	}
	locations, err := CompileSchema(events.SubjectLocationsValue, schemas.LocationsValue)
	if err != nil {
		return nil, err
	}
	rideEvents, err := CompileSchema(events.SubjectRideEventsValue, schemas.RideEventsValue)
	if err != nil {
		return nil, err
	}
	r := &Registry{locations: locations, rideEvents: rideEvents, metrics: metrics, log: log}

	if strings.TrimSpace(url) == "" {
		r.disabled = true
		log.Info("schema validation disabled", "reason", "SCHEMA_REGISTRY_URL is empty")
		return r, nil
	}

	client := &registryClient{
		base: strings.TrimRight(strings.TrimSpace(url), "/"),
		http: &http.Client{Timeout: registryTimeout},
	}
	for _, s := range []*Schema{locations, rideEvents} {
		id, err := registerWithRetry(ctx, client, s, log)
		if err != nil {
			return nil, err
		}
		s.id = id
		if metrics != nil {
			metrics.setRegistered(s.subject)
		}
		log.Info("schema registered", "subject", s.subject, "id", id, "compatibility", compatibility)
	}
	return r, nil
}

// Enabled reports whether records are validated against the registry.
func (r *Registry) Enabled() bool { return r != nil && !r.disabled }

// ValidateLocation validates one locations value against locations-value.
func (r *Registry) ValidateLocation(value []byte) error {
	if r == nil {
		return nil
	}
	return r.validate(events.TopicLocations, r.locations, value)
}

// ValidateRideEvent validates one ride-events value against ride-events-value.
func (r *Registry) ValidateRideEvent(value []byte) error {
	if r == nil {
		return nil
	}
	return r.validate(events.TopicRideEvents, r.rideEvents, value)
}

// ValidateRecord validates rec.Value with the schema of its topic. Records of
// other topics are accepted.
func (r *Registry) ValidateRecord(rec *kgo.Record) error {
	if rec == nil {
		return nil
	}
	switch rec.Topic {
	case events.TopicLocations:
		return r.ValidateLocation(rec.Value)
	case events.TopicRideEvents:
		return r.ValidateRideEvent(rec.Value)
	default:
		return nil
	}
}

func (r *Registry) validate(topic string, s *Schema, value []byte) error {
	if r.disabled {
		return nil
	}
	if err := s.Validate(value); err != nil {
		if r.metrics != nil {
			r.metrics.addInvalid(topic)
		}
		return err
	}
	return nil
}

// registryClient talks to the Confluent-compatible Schema Registry API.
type registryClient struct {
	base string
	http *http.Client
}

func (c *registryClient) do(ctx context.Context, method, path string, body, out any) (int, error) {
	var reader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("kafkax: schema registry request: %w", err)
		}
		reader = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return 0, fmt.Errorf("kafkax: schema registry request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/vnd.schemaregistry.v1+json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("kafkax: schema registry %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, registryBody))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("kafkax: schema registry %s %s: %w", method, path, err)
	}
	if resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("kafkax: schema registry %s %s: %s: %s",
			method, path, resp.Status, strings.TrimSpace(string(payload)))
	}
	if out != nil && len(payload) > 0 {
		if err := json.Unmarshal(payload, out); err != nil {
			return resp.StatusCode, fmt.Errorf("kafkax: schema registry %s %s: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

type schemaID struct {
	ID      int `json:"id"`
	Version int `json:"version"`
}

// register posts the schema (a 409 means that it already exists) and returns
// the latest id of the subject.
func (c *registryClient) register(ctx context.Context, s *Schema) (int, error) {
	status, err := c.do(ctx, http.MethodPost, "/subjects/"+s.subject+"/versions", map[string]any{
		"schema":     string(s.document),
		"schemaType": "JSON",
	}, nil)
	if err != nil && status != http.StatusConflict {
		return 0, err
	}
	var latest schemaID
	if _, err := c.do(ctx, http.MethodGet, "/subjects/"+s.subject+"/versions/latest", nil, &latest); err != nil {
		return 0, err
	}
	return latest.ID, nil
}

// setCompatibility pins the subject compatibility level.
func (c *registryClient) setCompatibility(ctx context.Context, subject string) error {
	_, err := c.do(ctx, http.MethodPut, "/config/"+subject, map[string]string{"compatibility": compatibility}, nil)
	return err
}

// registerWithRetry registers one subject, retrying while the registry is
// still starting (services restart often: registration is idempotent).
func registerWithRetry(ctx context.Context, client *registryClient, s *Schema, log *slog.Logger) (int, error) {
	var lastErr error
	for attempt := 1; attempt <= registryRetries; attempt++ {
		id, err := client.register(ctx, s)
		if err == nil {
			if err := client.setCompatibility(ctx, s.subject); err != nil {
				return 0, err
			}
			return id, nil
		}
		lastErr = err
		if attempt == registryRetries {
			break
		}
		log.Warn("schema registry not ready, retrying", "subject", s.subject, "attempt", attempt, "err", err)
		timer := time.NewTimer(registryBackoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, ctx.Err()
		case <-timer.C:
		}
	}
	return 0, fmt.Errorf("kafkax: register schema %s: %w", s.subject, lastErr)
}
