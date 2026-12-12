package simulator

import (
	"context"
	"sync"

	"ridematching/internal/geo"
)

type routeReq struct {
	DriverID int
	Gen      uint64
	From     geo.LatLng
	To       geo.LatLng
}

type routeRes struct {
	DriverID int
	Gen      uint64
	Route    *Route
	Err      error
}

// Planner resolves OSRM routes for cars through a bounded worker pool, off
// the tick's critical path.
type Planner struct {
	router  Router
	reqs    chan routeReq
	res     chan routeRes
	workers int
	wg      sync.WaitGroup
}

// NewPlanner creates a planner with a request queue and worker count.
func NewPlanner(router Router, queueSize, workers int) *Planner {
	if queueSize < 1 {
		queueSize = 1
	}
	if workers < 1 {
		workers = 1
	}
	return &Planner{
		router:  router,
		reqs:    make(chan routeReq, queueSize),
		res:     make(chan routeRes, queueSize),
		workers: workers,
	}
}

// Start launches the workers; they stop when ctx is canceled.
func (p *Planner) Start(ctx context.Context) {
	for i := 0; i < p.workers; i++ {
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case req := <-p.reqs:
					var (
						route *Route
						err   error
					)
					if p.router == nil {
						route = StraightRoute(req.From, req.To)
					} else {
						route, err = p.router.Route(ctx, req.From, req.To)
						if err == nil && route != nil {
							route, err = NewRouteTo(route.Points, route.SpeedsMS, req.To)
						}
					}
					select {
					case p.res <- routeRes{DriverID: req.DriverID, Gen: req.Gen, Route: route, Err: err}:
					case <-ctx.Done():
						return
					}
				}
			}
		}()
	}
}

// Request enqueues a route request without blocking. It returns false when
// the queue is full; the engine retries on the next tick.
func (p *Planner) Request(req routeReq) bool {
	select {
	case p.reqs <- req:
		return true
	default:
		return false
	}
}

// Drain returns the finished routes without blocking.
func (p *Planner) Drain() []routeRes {
	var out []routeRes
	for {
		select {
		case r := <-p.res:
			out = append(out, r)
		default:
			return out
		}
	}
}

// Stop waits for the workers; it must only be called after the context passed
// to Start was canceled.
func (p *Planner) Stop() { p.wg.Wait() }
