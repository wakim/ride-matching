package simulator

import (
	"context"
	"math"
	"math/rand/v2"
	"sync"

	"ridematching/internal/contracts/events"
	"ridematching/internal/geo"
)

const (
	metersPerDegreeLat = 111320.0
	spawnMarginDeg     = 0.01
	// maxSpawnSnapM is how far a drawn spawn point may be from the nearest
	// road before it is discarded: beyond this it is water, forest or another
	// off-road area (same idea as maxRoamSnapM in planner.go).
	maxSpawnSnapM = 100.0
)

// PickHotspot draws one of geo.Hotspots by relative weight.
func PickHotspot(rng *rand.Rand) geo.Hotspot {
	total := 0
	for _, h := range geo.Hotspots {
		total += h.Weight
	}
	if total <= 0 {
		return geo.Hotspot{Center: geo.MapCenter, Weight: 1}
	}
	n := rng.IntN(total)
	for _, h := range geo.Hotspots {
		if n < h.Weight {
			return h
		}
		n -= h.Weight
	}
	return geo.Hotspots[len(geo.Hotspots)-1]
}

// RandomPointNearHotspot draws a point within geo.HotspotSpreadM of a
// weighted hotspot, clamped to the Rio bounding box with a 0.01 degree margin.
func RandomPointNearHotspot(rng *rand.Rand) geo.LatLng {
	h := PickHotspot(rng)
	r := geo.HotspotSpreadM * math.Sqrt(rng.Float64())
	p := geo.Offset(h.Center, r, rng.Float64()*360)
	return ClampToBBox(p, geo.RioBBox, spawnMarginDeg)
}

// RandomRoamDest draws the next cruise destination: 60% a point near a
// hotspot, 40% 1 to 4 km in a random direction from 'from'.
func RandomRoamDest(rng *rand.Rand, from geo.LatLng) geo.LatLng {
	var p geo.LatLng
	if rng.Float64() < 0.6 {
		p = RandomPointNearHotspot(rng)
	} else {
		p = geo.Offset(from, 1000+3000*rng.Float64(), rng.Float64()*360)
	}
	return ClampToBBox(p, geo.RioBBox, spawnMarginDeg)
}

// ClampToBBox clamps p into b, keeping at least margin degrees from the edges.
func ClampToBBox(p geo.LatLng, b geo.BBox, margin float64) geo.LatLng {
	minLng, maxLng := b.MinLng+margin, b.MaxLng-margin
	minLat, maxLat := b.MinLat+margin, b.MaxLat-margin
	if minLng > maxLng {
		minLng, maxLng = b.MinLng, b.MaxLng
	}
	if minLat > maxLat {
		minLat, maxLat = b.MinLat, b.MaxLat
	}
	return geo.LatLng{Lat: math.Min(maxLat, math.Max(minLat, p.Lat)), Lng: math.Min(maxLng, math.Max(minLng, p.Lng))}
}

type spawnReq struct {
	Kind events.EntityKind
	ID   int
	Pos  geo.LatLng
}

type spawnRes struct {
	Kind events.EntityKind
	ID   int
	Pos  geo.LatLng
	// OK is false when the drawn point could not be snapped to a road or was
	// too far from one; the engine then draws another point on a later tick.
	OK bool
}

// Spawner snaps drawn points to the road network with a bounded number of
// concurrent Nearest calls, off the tick's critical path.
type Spawner struct {
	router  Router
	reqs    chan spawnReq
	res     chan spawnRes
	workers int
	wg      sync.WaitGroup
}

// NewSpawner creates a spawner with the given worker count and queue size.
func NewSpawner(router Router, workers, queue int) *Spawner {
	if workers < 1 {
		workers = 1
	}
	if queue < 1 {
		queue = 1
	}
	return &Spawner{router: router, reqs: make(chan spawnReq, queue), res: make(chan spawnRes, queue), workers: workers}
}

// Start launches the worker goroutines; they stop when ctx is canceled.
func (s *Spawner) Start(ctx context.Context) {
	for i := 0; i < s.workers; i++ {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case req := <-s.reqs:
					res := spawnRes{Kind: req.Kind, ID: req.ID, Pos: req.Pos, OK: s.router == nil}
					if s.router != nil {
						if snapped, err := s.router.Nearest(ctx, req.Pos); err == nil &&
							geo.Haversine(req.Pos, snapped) <= maxSpawnSnapM {
							res.Pos, res.OK = snapped, true
						}
					}
					select {
					case s.res <- res:
					case <-ctx.Done():
						return
					}
				}
			}
		}()
	}
}

// Request enqueues a Nearest request; a full queue drops it and returns false.
func (s *Spawner) Request(kind events.EntityKind, id int, p geo.LatLng) bool {
	select {
	case s.reqs <- spawnReq{Kind: kind, ID: id, Pos: p}:
		return true
	default:
		return false
	}
}

// Results is the channel of finished requests.
func (s *Spawner) Results() <-chan spawnRes { return s.res }

// Drain returns the finished requests without blocking.
func (s *Spawner) Drain() []spawnRes {
	var out []spawnRes
	for {
		select {
		case r := <-s.res:
			out = append(out, r)
		default:
			return out
		}
	}
}
