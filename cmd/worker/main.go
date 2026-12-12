// Command worker is the Temporal worker (B07): it polls the ride task queue,
// hosts the admin endpoints and terminates gracefully on SIGTERM/SIGINT.
package main

import (
	"context"
	"log/slog"
	"os"

	"ridematching/internal/platform/httpx"
)

func main() {
	cfg, err := loadConfig()
	if err != nil {
		slog.Error("worker: invalid configuration", "error", err)
		os.Exit(1)
	}

	ctx, stop := httpx.SignalContext(context.Background())
	code := 0
	if err := run(ctx, cfg); err != nil {
		slog.Error("worker: fatal", "error", err)
		code = 1
	}
	stop()
	os.Exit(code)
}
