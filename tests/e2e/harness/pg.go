//go:build e2e

package harness

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"ridematching/internal/geo"
)

// PG is a Postgres pool used for the SQL asserts and the invariant queries.
type PG struct {
	Pool *pgxpool.Pool
}

// ConnectPG opens the pool and pings the server once.
func ConnectPG(ctx context.Context, dsn string) (*PG, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("postgres connect: %w", err)
	}
	pg := &PG{Pool: pool}
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres ping: %w", err)
	}
	return pg, nil
}

// Close releases the pool.
func (p *PG) Close() { p.Pool.Close() }

// Ping checks the connection.
func (p *PG) Ping(ctx context.Context) error { return p.Pool.Ping(ctx) }

// RideRow mirrors the columns of rides used by the asserts.
type RideRow struct {
	ID        string
	Status    string
	DriverID  *int
	Fence     *int64
	DistM     *float64
	DurS      *float64
	FareCents *int
	Version   int
	Pickup    geo.LatLng
	Dest      geo.LatLng
}

// Ride reads one ride.
func (p *PG) Ride(ctx context.Context, id string) (RideRow, error) {
	var r RideRow
	err := p.Pool.QueryRow(ctx, `
		SELECT id::text, status, driver_id, fence, dist_m, dur_s, fare_cents, version,
		       pickup_lat, pickup_lng, dest_lat, dest_lng
		  FROM rides WHERE id = $1`, id).
		Scan(&r.ID, &r.Status, &r.DriverID, &r.Fence, &r.DistM, &r.DurS, &r.FareCents, &r.Version,
			&r.Pickup.Lat, &r.Pickup.Lng, &r.Dest.Lat, &r.Dest.Lng)
	if errors.Is(err, pgx.ErrNoRows) {
		return RideRow{}, fmt.Errorf("ride %s not found", id)
	}
	if err != nil {
		return RideRow{}, fmt.Errorf("read ride %s: %w", id, err)
	}
	return r, nil
}

// RideStatus reads only the status of a ride.
func (p *PG) RideStatus(ctx context.Context, id string) (string, error) {
	var status string
	if err := p.Pool.QueryRow(ctx, `SELECT status FROM rides WHERE id = $1`, id).Scan(&status); err != nil {
		return "", fmt.Errorf("read status of ride %s: %w", id, err)
	}
	return status, nil
}

// DriverRow mirrors the columns of drivers used by the asserts.
type DriverRow struct {
	ID        int
	Status    string
	Fence     int64
	OfferRide *string
}

// Driver reads one driver.
func (p *PG) Driver(ctx context.Context, id int) (DriverRow, error) {
	var d DriverRow
	err := p.Pool.QueryRow(ctx, `
		SELECT id, status, fence, offer_ride::text FROM drivers WHERE id = $1`, id).
		Scan(&d.ID, &d.Status, &d.Fence, &d.OfferRide)
	if errors.Is(err, pgx.ErrNoRows) {
		return DriverRow{}, fmt.Errorf("driver %d not found", id)
	}
	if err != nil {
		return DriverRow{}, fmt.Errorf("read driver %d: %w", id, err)
	}
	return d, nil
}

// DriverFence reads the current fencing token of a driver.
func (p *PG) DriverFence(ctx context.Context, id int) (int64, error) {
	var fence int64
	if err := p.Pool.QueryRow(ctx, `SELECT fence FROM drivers WHERE id = $1`, id).Scan(&fence); err != nil {
		return 0, fmt.Errorf("read fence of driver %d: %w", id, err)
	}
	return fence, nil
}

// OfferRow mirrors the columns of offers used by the asserts.
type OfferRow struct {
	ID        string
	RideID    string
	DriverID  int
	Seq       int
	Round     int
	Fence     int64
	Status    string
	ExpiresAt time.Time
	CreatedAt time.Time
}

// Offers reads the offers of a ride ordered by seq.
func (p *PG) Offers(ctx context.Context, rideID string) ([]OfferRow, error) {
	rows, err := p.Pool.Query(ctx, `
		SELECT id, ride_id::text, driver_id, seq, round, fence, status, expires_at, created_at
		  FROM offers WHERE ride_id = $1 ORDER BY seq`, rideID)
	if err != nil {
		return nil, fmt.Errorf("read offers of ride %s: %w", rideID, err)
	}
	defer rows.Close()
	return scanOffers(rows)
}

// OffersByDriverSince reads a driver's offers created at or after since,
// ordered by creation time.
func (p *PG) OffersByDriverSince(ctx context.Context, driverID int, since time.Time) ([]OfferRow, error) {
	rows, err := p.Pool.Query(ctx, `
		SELECT id, ride_id::text, driver_id, seq, round, fence, status, expires_at, created_at
		  FROM offers WHERE driver_id = $1 AND created_at >= $2 ORDER BY created_at`, driverID, since)
	if err != nil {
		return nil, fmt.Errorf("read offers of driver %d: %w", driverID, err)
	}
	defer rows.Close()
	return scanOffers(rows)
}

func scanOffers(rows pgx.Rows) ([]OfferRow, error) {
	var out []OfferRow
	for rows.Next() {
		var o OfferRow
		if err := rows.Scan(&o.ID, &o.RideID, &o.DriverID, &o.Seq, &o.Round, &o.Fence,
			&o.Status, &o.ExpiresAt, &o.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan offer: %w", err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("offers rows: %w", err)
	}
	return out, nil
}

// OutboxRow mirrors the columns of outbox used by the asserts.
type OutboxRow struct {
	EventID     string
	RideID      string
	Type        string
	Version     int
	PublishedAt *time.Time
	CreatedAt   time.Time
}

// OutboxForRides reads every outbox row of the given rides.
func (p *PG) OutboxForRides(ctx context.Context, rideIDs []string) ([]OutboxRow, error) {
	rows, err := p.Pool.Query(ctx, `
		SELECT event_id::text, ride_id::text, type, version, published_at, created_at
		  FROM outbox WHERE ride_id = ANY($1::uuid[]) ORDER BY created_at, event_id`, rideIDs)
	if err != nil {
		return nil, fmt.Errorf("read outbox: %w", err)
	}
	defer rows.Close()
	var out []OutboxRow
	for rows.Next() {
		var o OutboxRow
		if err := rows.Scan(&o.EventID, &o.RideID, &o.Type, &o.Version, &o.PublishedAt, &o.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan outbox: %w", err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("outbox rows: %w", err)
	}
	return out, nil
}

// PaymentRow mirrors the columns of payments used by the asserts.
type PaymentRow struct {
	RideID      string
	AmountCents int
	Status      string
}

// Payment reads the payment of a ride; ok is false when there is none.
func (p *PG) Payment(ctx context.Context, rideID string) (PaymentRow, bool, error) {
	var pay PaymentRow
	err := p.Pool.QueryRow(ctx, `
		SELECT ride_id::text, amount_cents, status FROM payments WHERE ride_id = $1`, rideID).
		Scan(&pay.RideID, &pay.AmountCents, &pay.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return PaymentRow{}, false, nil
	}
	if err != nil {
		return PaymentRow{}, false, fmt.Errorf("read payment of ride %s: %w", rideID, err)
	}
	return pay, true, nil
}

// Count runs a query returning a single count.
func (p *PG) Count(ctx context.Context, query string, args ...any) (int64, error) {
	var n int64
	if err := p.Pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count: %w", err)
	}
	return n, nil
}

// QueryViolations runs an invariant query and formats every returned row as
// "column=value, ...". An empty result means the invariant holds.
func (p *PG) QueryViolations(ctx context.Context, query string) ([]string, error) {
	rows, err := p.Pool.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("run invariant query: %w", err)
	}
	defer rows.Close()
	fields := rows.FieldDescriptions()
	var out []string
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return nil, fmt.Errorf("read invariant row: %w", err)
		}
		var parts []string
		for i, v := range values {
			name := fmt.Sprintf("col%d", i)
			if i < len(fields) {
				name = fields[i].Name
			}
			parts = append(parts, fmt.Sprintf("%s=%v", name, v))
		}
		out = append(out, strings.Join(parts, ", "))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("invariant rows: %w", err)
	}
	return out, nil
}
