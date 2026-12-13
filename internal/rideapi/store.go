package rideapi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/events"
	"ridematching/internal/platform/faults"
)

// ErrNotFound is returned by Store.GetRide and Store.GetOffer for a missing row.
var ErrNotFound = errors.New("rideapi: not found")

// Store is the read-only view of Postgres used by the Ride API. There are
// deliberately no write methods: rides.mode and ride:{id}:mode belong to the
// worker's SetMode activity (C11).
type Store interface {
	PassengerExists(ctx context.Context, id int) (bool, error)
	GetRide(ctx context.Context, id uuid.UUID) (RideRow, error)
	GetOffer(ctx context.Context, offerID string) (OfferRow, error)
	Snapshot(ctx context.Context) (api.Snapshot, error)
}

// RideRow mirrors the rides table (database.md).
type RideRow struct {
	ID          uuid.UUID
	PassengerID int
	Status      string
	Mode        string
	DriverID    *int
	PickupLat   float64
	PickupLng   float64
	DestLat     float64
	DestLng     float64
	DistM       *float64
	FareCents   *int
	Version     int
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// View converts a row into the contract's RideView. Nullable columns become
// nil pointers so encoding/json omits them (C12).
func (r RideRow) View() api.RideView {
	return api.RideView{
		ID:          r.ID.String(),
		PassengerID: r.PassengerID,
		Status:      r.Status,
		Mode:        r.Mode,
		DriverID:    r.DriverID,
		Pickup:      api.LatLng{Lat: r.PickupLat, Lng: r.PickupLng},
		Dest:        api.LatLng{Lat: r.DestLat, Lng: r.DestLng},
		DistM:       r.DistM,
		FareCents:   r.FareCents,
		Version:     r.Version,
		CreatedAt:   r.CreatedAt,
		UpdatedAt:   r.UpdatedAt,
	}
}

// OfferRow is the authorization data the API needs for accept/reject.
type OfferRow struct {
	ID       string
	RideID   string
	DriverID int
}

const rideColumns = `id, passenger_id, status, mode, driver_id,
	pickup_lat, pickup_lng, dest_lat, dest_lng,
	dist_m, fare_cents, version, created_at, updated_at`

type pgStore struct {
	pool   *pgxpool.Pool
	faults *faults.Registry
	now    func() time.Time
}

// NewStore returns the Postgres-backed Store. Every query waits for any
// injected pg_latency first (see faults).
func NewStore(pool *pgxpool.Pool, f *faults.Registry) Store {
	return &pgStore{pool: pool, faults: f, now: time.Now}
}

func (s *pgStore) PassengerExists(ctx context.Context, id int) (bool, error) {
	if err := s.faults.Wait(ctx, faults.PGLatency); err != nil {
		return false, fmt.Errorf("rideapi: passenger exists: %w", err)
	}
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM passengers WHERE id = $1)`, id).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("rideapi: passenger exists: %w", err)
	}
	return exists, nil
}

func (s *pgStore) GetRide(ctx context.Context, id uuid.UUID) (RideRow, error) {
	if err := s.faults.Wait(ctx, faults.PGLatency); err != nil {
		return RideRow{}, fmt.Errorf("rideapi: get ride: %w", err)
	}
	row, err := scanRide(s.pool.QueryRow(ctx, `SELECT `+rideColumns+` FROM rides WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return RideRow{}, ErrNotFound
	}
	if err != nil {
		return RideRow{}, fmt.Errorf("rideapi: get ride: %w", err)
	}
	return row, nil
}

func (s *pgStore) GetOffer(ctx context.Context, offerID string) (OfferRow, error) {
	if err := s.faults.Wait(ctx, faults.PGLatency); err != nil {
		return OfferRow{}, fmt.Errorf("rideapi: get offer: %w", err)
	}
	var o OfferRow
	var rideUUID pgtype.UUID
	err := s.pool.QueryRow(ctx, `SELECT id, ride_id, driver_id FROM offers WHERE id = $1`, offerID).
		Scan(&o.ID, &rideUUID, &o.DriverID)
	if errors.Is(err, pgx.ErrNoRows) {
		return OfferRow{}, ErrNotFound
	}
	if err != nil {
		return OfferRow{}, fmt.Errorf("rideapi: get offer: %w", err)
	}
	o.RideID = rideUUID.String()
	return o, nil
}

// Snapshot runs the three queries of database.md in one REPEATABLE READ READ
// ONLY transaction so rides, offers and drivers are mutually consistent.
// as_of_ms is the real clock sampled before the first query.
func (s *pgStore) Snapshot(ctx context.Context) (api.Snapshot, error) {
	if err := s.faults.Wait(ctx, faults.PGLatency); err != nil {
		return api.Snapshot{}, fmt.Errorf("rideapi: snapshot: %w", err)
	}
	asOfMs := s.now().UnixMilli()

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return api.Snapshot{}, fmt.Errorf("rideapi: snapshot begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	snap := api.Snapshot{
		AsOfMs:  asOfMs,
		Rides:   []api.RideView{},
		Offers:  []api.OfferView{},
		Drivers: []api.DriverStatus{},
	}

	rows, err := tx.Query(ctx, `SELECT `+rideColumns+` FROM rides WHERE status NOT IN ('COMPLETED','CANCELLED','NO_SHOW','NO_DRIVER')`)
	if err != nil {
		return api.Snapshot{}, fmt.Errorf("rideapi: snapshot rides: %w", err)
	}
	for rows.Next() {
		row, err := scanRide(rows)
		if err != nil {
			rows.Close()
			return api.Snapshot{}, fmt.Errorf("rideapi: scan ride: %w", err)
		}
		snap.Rides = append(snap.Rides, row.View())
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return api.Snapshot{}, fmt.Errorf("rideapi: snapshot rides rows: %w", err)
	}
	rows.Close()

	rows, err = tx.Query(ctx, `SELECT id, ride_id, driver_id, round, expires_at
		FROM offers WHERE status = 'PENDING' AND expires_at > now()`)
	if err != nil {
		return api.Snapshot{}, fmt.Errorf("rideapi: snapshot offers: %w", err)
	}
	for rows.Next() {
		var id string
		var rideUUID pgtype.UUID
		var driverID, round int
		var expiresAt time.Time
		if err := rows.Scan(&id, &rideUUID, &driverID, &round, &expiresAt); err != nil {
			rows.Close()
			return api.Snapshot{}, fmt.Errorf("rideapi: scan offer: %w", err)
		}
		_, seq, err := events.ParseOfferID(id)
		if err != nil {
			seq = 0
		}
		snap.Offers = append(snap.Offers, api.OfferView{
			ID:        id,
			RideID:    rideUUID.String(),
			DriverID:  driverID,
			Seq:       seq,
			Round:     round,
			ExpiresAt: expiresAt,
		})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return api.Snapshot{}, fmt.Errorf("rideapi: snapshot offers rows: %w", err)
	}
	rows.Close()

	rows, err = tx.Query(ctx, `SELECT id, status FROM drivers WHERE status <> 'AVAILABLE'`)
	if err != nil {
		return api.Snapshot{}, fmt.Errorf("rideapi: snapshot drivers: %w", err)
	}
	for rows.Next() {
		var d api.DriverStatus
		if err := rows.Scan(&d.ID, &d.Status); err != nil {
			rows.Close()
			return api.Snapshot{}, fmt.Errorf("rideapi: scan driver: %w", err)
		}
		snap.Drivers = append(snap.Drivers, d)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return api.Snapshot{}, fmt.Errorf("rideapi: snapshot drivers rows: %w", err)
	}
	rows.Close()

	if err := tx.Commit(ctx); err != nil {
		return api.Snapshot{}, fmt.Errorf("rideapi: snapshot commit: %w", err)
	}
	return snap, nil
}

func scanRide(row pgx.Row) (RideRow, error) {
	var r RideRow
	err := row.Scan(
		&r.ID, &r.PassengerID, &r.Status, &r.Mode, &r.DriverID,
		&r.PickupLat, &r.PickupLng, &r.DestLat, &r.DestLng,
		&r.DistM, &r.FareCents, &r.Version, &r.CreatedAt, &r.UpdatedAt,
	)
	return r, err
}
