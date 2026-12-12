package activities

import (
	"context"
	"fmt"
	"strconv"

	"ridematching/internal/contracts/ride"
	"ridematching/internal/platform/valkeyx"
)

// geoHit is one driver returned by GEOSEARCH, with the distance reported by
// Valkey (WITHDIST). The workflow forwards DistanceM to ReserveDriver (C02).
type geoHit struct {
	driverID  int
	distanceM float64
}

// lockDriver acquires the optimization lock. A Valkey error fails open:
// Postgres is the source of truth for the reservation (ADR-02).
func (a *Activities) lockDriver(ctx context.Context, driverID int, rideID string) bool {
	acquired, err := valkeyx.AcquireDriverLock(ctx, a.Valkey, driverID, rideID, a.Cfg.LockTTL)
	if err != nil {
		a.M.LockErrors.Inc()
		a.Log.WarnContext(ctx, "lock unavailable, fail open", "driver_id", driverID, "ride_id", rideID, "err", err)
		return true
	}
	return acquired
}

// geoSearchDrivers runs GEOSEARCH ... FROMLONLAT <lng> <lat> ... WITHDIST ASC
// COUNT 50. The longitude comes first in the command (valkey.md).
func (a *Activities) geoSearchDrivers(ctx context.Context, p ride.LatLng, radiusM float64) ([]geoHit, error) {
	cmd := a.Valkey.B().Geosearch().
		Key(valkeyx.KeyDriversAll).
		Fromlonlat(p.Lng, p.Lat).
		Byradius(radiusM).M().
		Asc().
		Count(int64(ride.GeoSearchCount)).
		Withdist().
		Build()
	locs, err := a.Valkey.Do(ctx, cmd).AsGeosearch()
	if err != nil {
		return nil, fmt.Errorf("geosearch drivers: %w", err)
	}
	hits := make([]geoHit, 0, len(locs))
	for _, loc := range locs {
		id, err := strconv.Atoi(loc.Name)
		if err != nil {
			// A malformed member is not a candidate; never fail the round.
			continue
		}
		hits = append(hits, geoHit{driverID: id, distanceM: loc.Dist})
	}
	return hits, nil
}

// lastSeenScores reads drivers:last_seen. A missing member (nil score) is
// simply absent from the result: "no recent position".
func (a *Activities) lastSeenScores(ctx context.Context, ids []string) (map[string]int64, error) {
	out := make(map[string]int64, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	cmd := a.Valkey.B().Zmscore().Key(valkeyx.KeyDriversLastSeen).Member(ids...).Build()
	arr, err := a.Valkey.Do(ctx, cmd).ToArray()
	if err != nil {
		return nil, fmt.Errorf("zmscore last_seen: %w", err)
	}
	if len(arr) != len(ids) {
		return nil, fmt.Errorf("zmscore last_seen: got %d scores for %d ids", len(arr), len(ids))
	}
	for i, item := range arr {
		if item.IsNil() {
			continue
		}
		score, err := item.ToFloat64()
		if err != nil {
			return nil, fmt.Errorf("zmscore last_seen[%d]: %w", i, err)
		}
		out[ids[i]] = int64(score)
	}
	return out, nil
}
