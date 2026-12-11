package api

// PauseRequest is POST /debug/pause on a worker admin server (C05).
type PauseRequest struct {
	Seconds int `json:"seconds"`
}

const (
	PauseDefaultSeconds = 35
	PauseMaxSeconds     = 60
)
