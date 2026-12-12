package location

import (
	"context"
	"errors"
	"fmt"

	pgxv5 "github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"ridematching/internal/contracts/ride"
	"ridematching/internal/geo"
)

// TripRide is the slice of a ride needed to initialize trip:{ride_id}.
// A nil DriverID means the ride has no driver assigned yet.
type TripRide struct {
	DriverID *int
	Status   ride.Status
	Pickup   geo.LatLng
	Dest     geo.LatLng
}

// RideStore is the Postgres boundary of the trip handler. Load returns
// pgx.ErrNoRows when the ride does not exist; connection errors are returned
// unchanged so the Processor can retry the batch.
type RideStore interface {
	Load(ctx context.Context, rideID string) (TripRide, error)
}

// PGRideStore reads rides from the application database (database.md).
type PGRideStore struct {
	pool *pgxpool.Pool
}

func NewPGRideStore(pool *pgxpool.Pool) *PGRideStore {
	return &PGRideStore{pool: pool}
}

func (s *PGRideStore) Load(ctx context.Context, rideID string) (TripRide, error) {
	const query = `SELECT driver_id, status, pickup_lat, pickup_lng, dest_lat, dest_lng
	              FROM rides WHERE id = $1`
	var (
		row      TripRide
		driverID pgtype.Int4
		status   string
	)
	err := s.pool.QueryRow(ctx, query, rideID).Scan(
		&driverID, &status,
		&row.Pickup.Lat, &row.Pickup.Lng,
		&row.Dest.Lat, &row.Dest.Lng,
	)
	if err != nil {
		if errors.Is(err, pgxv5.ErrNoRows) {
			return TripRide{}, pgxv5.ErrNoRows
		}
		return TripRide{}, fmt.Errorf("trip: load ride %s: %w", rideID, err)
	}
	if driverID.Valid {
		id := int(driverID.Int32)
		row.DriverID = &id
	}
	row.Status = ride.Status(status)
	return row, nil
}
