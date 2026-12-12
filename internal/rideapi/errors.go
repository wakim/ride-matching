package rideapi

import (
	"net/http"

	"ridematching/internal/platform/httpx"
)

// writeError writes the contract body {"error": code, "message": msg}.
func writeError(w http.ResponseWriter, status int, code, msg string) {
	httpx.WriteError(w, status, code, msg)
}
