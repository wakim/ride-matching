// Command migrate applies the database migrations and the seed. It runs as a
// short-lived Kubernetes Job (Helm hook pre-install,pre-upgrade), so it does not
// start the admin server that every long-lived service runs (documented
// exception to conventions.md).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ridematching/db"
	"ridematching/internal/platform/config"
	"ridematching/internal/platform/logx"
	rmpgx "ridematching/internal/platform/pgx"
)

func main() {
	if err := run(); err != nil {
		slog.Error("migrate failed", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load("migrate")
	if err != nil {
		return fmt.Errorf("migrate: config: %w", err)
	}
	logger := logx.New(cfg.ServiceName, cfg.LogLevel, os.Stdout)
	slog.SetDefault(logger)

	r := config.NewReader()
	seed := r.Bool("MIGRATE_SEED", true)
	timeout := r.DurationS("MIGRATE_TIMEOUT_S", 120*time.Second)
	if err := r.Err(); err != nil {
		return fmt.Errorf("migrate: config: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	pool, err := rmpgx.NewPool(ctx, cfg.PGDSN)
	if err != nil {
		return fmt.Errorf("migrate: postgres: %w", err)
	}
	defer pool.Close()

	m, err := newMigrator(cfg.PGDSN)
	if err != nil {
		return err
	}
	defer func() {
		if srcErr, dbErr := m.Close(); srcErr != nil || dbErr != nil {
			logger.Warn("migrate: close", "source_error", srcErr, "database_error", dbErr)
		}
	}()

	down := len(os.Args) > 1 && os.Args[1] == "down"
	if down {
		err = m.Steps(-1)
	} else {
		err = m.Up()
	}
	if err != nil && !errors.Is(err, migrate.ErrNoChange) {
		version, dirty, verr := m.Version()
		if verr == nil && dirty {
			return fmt.Errorf("migrate: database is dirty at version %d: inspect the failed migration, then run `migrate force %d` (or this binary with the down argument) to recover: %w",
				version, version, err)
		}
		return fmt.Errorf("migrate: apply: %w", err)
	}

	version, dirty, err := m.Version()
	if err != nil && !errors.Is(err, migrate.ErrNilVersion) {
		return fmt.Errorf("migrate: version: %w", err)
	}
	logger.Info("migrations applied", "version", version, "dirty", dirty)

	if !seed || down {
		return nil
	}
	return applySeed(ctx, pool, logger)
}

// newMigrator builds a golang-migrate instance over the embedded migrations.
func newMigrator(dsn string) (*migrate.Migrate, error) {
	src, err := iofs.New(db.Migrations, "migrations")
	if err != nil {
		return nil, fmt.Errorf("migrate: source: %w", err)
	}
	dbURL, err := pgx5URL(dsn)
	if err != nil {
		return nil, err
	}
	m, err := migrate.NewWithSourceInstance("iofs", src, dbURL)
	if err != nil {
		return nil, fmt.Errorf("migrate: database: %w", err)
	}
	return m, nil
}

// pgx5URL rewrites the DSN scheme to pgx5, the scheme registered by the
// golang-migrate pgx/v5 database driver.
func pgx5URL(dsn string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("migrate: parse PG_DSN: %w", err)
	}
	u.Scheme = "pgx5"
	return u.String(), nil
}

// applySeed runs the embedded seed in a transaction and logs the resulting
// counts. The seed is idempotent, so running it again keeps the counts.
func applySeed(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	seedSQL, err := db.Seed.ReadFile("seed/seed.sql")
	if err != nil {
		return fmt.Errorf("migrate: read seed: %w", err)
	}
	if err := rmpgx.WithTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, string(seedSQL)); err != nil {
			return fmt.Errorf("migrate: seed: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}

	var drivers, passengers int64
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM drivers").Scan(&drivers); err != nil {
		return fmt.Errorf("migrate: count drivers: %w", err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM passengers").Scan(&passengers); err != nil {
		return fmt.Errorf("migrate: count passengers: %w", err)
	}
	logger.Info("seed applied", "drivers", drivers, "passengers", passengers)
	return nil
}
