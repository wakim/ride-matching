package rideapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	commonpb "go.temporal.io/api/common/v1"
	workflowpb "go.temporal.io/api/workflow/v1"

	"ridematching/internal/contracts/api"
	"ridematching/internal/platform/devauth"
	"ridematching/internal/platform/httpx"
)

// SearchRide is one execution returned by the dev search endpoint.
type SearchRide struct {
	WorkflowID string         `json:"workflow_id"`
	RunID      string         `json:"run_id"`
	Status     string         `json:"status"`
	Attributes map[string]any `json:"attributes"`
}

// ErrInvalidSearchQuery maps a Temporal InvalidArgument to 400 invalid_query.
var ErrInvalidSearchQuery = errors.New("rideapi: invalid search query")

// searchRides is registered only in dev mode. The query is passed to Temporal
// visibility unchanged; the attributes come from the Search Attribute payloads.
func (s *Server) searchRides(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, devauth.RoleOps); !ok {
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("query"))
	if query == "" {
		s.metrics.observeSearch("invalid_query")
		writeError(w, http.StatusBadRequest, api.ErrInvalidQuery, "query is required")
		return
	}

	rides, err := s.temporal.SearchRides(r.Context(), query)
	if err != nil {
		if errors.Is(err, ErrInvalidSearchQuery) {
			s.metrics.observeSearch("invalid_query")
			writeError(w, http.StatusBadRequest, api.ErrInvalidQuery, "invalid Temporal query")
			return
		}
		s.metrics.observeSearch("error")
		s.dependencyError(w, "temporal", err)
		return
	}
	s.metrics.observeSearch("ok")
	httpx.WriteJSON(w, http.StatusOK, rides)
}

// searchRide converts one visibility row to the endpoint's response shape.
func searchRide(info *workflowpb.WorkflowExecutionInfo) SearchRide {
	out := SearchRide{Attributes: map[string]any{}}
	if execution := info.GetExecution(); execution != nil {
		out.WorkflowID = execution.GetWorkflowId()
		out.RunID = execution.GetRunId()
	}
	out.Status = info.GetStatus().String()
	if attrs := info.GetSearchAttributes(); attrs != nil {
		for name, payload := range attrs.GetIndexedFields() {
			out.Attributes[name] = attributeValue(payload)
		}
	}
	return out
}

// attributeValue decodes the JSON payload Temporal stores in visibility. Any
// other encoding is returned as its raw string.
func attributeValue(p *commonpb.Payload) any {
	if p == nil {
		return nil
	}
	if enc := string(p.GetMetadata()["encoding"]); enc == "json/plain" || enc == "" {
		var v any
		if err := json.Unmarshal(p.GetData(), &v); err == nil {
			return v
		}
	}
	return string(p.GetData())
}
