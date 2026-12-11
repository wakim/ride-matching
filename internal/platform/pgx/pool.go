package pgx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
)

const (
	defaultMaxConns = int32(10)
	pingBackoff     = 500 * time.Millisecond
)

// Option modifies the pool configuration before it is created.
type Option func(*pgxpool.Config)

// WithMaxConns overrides the default limit of 10 connections.
func WithMaxConns(n int32) Option {
	return func(cfg *pgxpool.Config) {
		if n > 0 {
			cfg.MaxConns = n
		}
	}
}

// WithQueryTracer installs a custom pgx query tracer. By default an OTel
// tracer backed by the global provider is installed.
func WithQueryTracer(t pgx.QueryTracer) Option {
	return func(cfg *pgxpool.Config) { cfg.ConnConfig.Tracer = t }
}

// NewPool parses dsn, applies opts, opens the pool and waits until Postgres
// answers Ping or ctx expires (500 ms backoff while it starts up).
func NewPool(ctx context.Context, dsn string, opts ...Option) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("pgx: parse DSN: %w", err)
	}
	cfg.MaxConns = defaultMaxConns
	if cfg.ConnConfig.Tracer == nil {
		cfg.ConnConfig.Tracer = newOTelTracer(otel.Tracer("ridematching/internal/platform/pgx"))
	}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("pgx: new pool: %w", err)
	}
	for {
		err = pool.Ping(ctx)
		if err == nil {
			return pool, nil
		}
		if ctx.Err() != nil {
			pool.Close()
			return nil, fmt.Errorf("pgx: ping: %w", errors.Join(err, ctx.Err()))
		}
		slog.Debug("pgx: waiting for postgres", "error", err.Error())
		select {
		case <-ctx.Done():
			pool.Close()
			return nil, fmt.Errorf("pgx: ping: %w", ctx.Err())
		case <-time.After(pingBackoff):
		}
	}
}

// Ping verifies that the pool can reach Postgres.
func Ping(ctx context.Context, pool *pgxpool.Pool) error {
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("pgx: ping: %w", err)
	}
	return nil
}
