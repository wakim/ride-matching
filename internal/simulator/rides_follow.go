package simulator

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/valkey-io/valkey-go"

	"ridematching/internal/geo"
	"ridematching/internal/platform/valkeyx"
)

const (
	remoteFollowInterval = time.Second
	remoteWarnInterval   = 30 * time.Second
)

// remoteCarPositions is the last known position of cars owned by other pods
// that carry a passenger of this pod. The ids are published by the engine
// goroutine; the lookup goroutine refreshes the positions once per second
// with a single GEOPOS command.
type remoteCarPositions struct {
	mu  sync.RWMutex
	ids map[int]struct{}
	pos map[int]geo.LatLng
}

func newRemoteCarPositions() *remoteCarPositions {
	return &remoteCarPositions{
		ids: make(map[int]struct{}),
		pos: make(map[int]geo.LatLng),
	}
}

// setIDs replaces the set of followed remote cars (engine goroutine).
func (r *remoteCarPositions) setIDs(ids []int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := make(map[int]struct{}, len(ids))
	for _, id := range ids {
		next[id] = struct{}{}
	}
	for id := range r.pos {
		if _, ok := next[id]; !ok {
			delete(r.pos, id)
		}
	}
	r.ids = next
}

// get returns the last known position of a remote car.
func (r *remoteCarPositions) get(id int) (geo.LatLng, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.pos[id]
	return p, ok
}

// snapshotIDs returns a stable copy of the followed ids.
func (r *remoteCarPositions) snapshotIDs() []int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]int, 0, len(r.ids))
	for id := range r.ids {
		ids = append(ids, id)
	}
	return ids
}

// update stores the non-null positions of one GEOPOS reply.
func (r *remoteCarPositions) update(ids []int, arr []valkey.ValkeyMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, m := range arr {
		if i >= len(ids) || m.IsNil() {
			continue
		}
		p, err := geoposMessage(m)
		if err != nil {
			continue
		}
		r.pos[ids[i]] = p
	}
}

// followRemoteLoop refreshes all followed remote cars in one GEOPOS command.
func (f *RideFollower) followRemoteLoop(ctx context.Context) {
	ticker := time.NewTicker(remoteFollowInterval)
	defer ticker.Stop()
	var lastWarn time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		ids := f.remotes.snapshotIDs()
		if len(ids) == 0 || f.deps.Valkey == nil {
			continue
		}
		members := make([]string, 0, len(ids))
		for _, id := range ids {
			members = append(members, strconv.Itoa(id))
		}
		vk := f.deps.Valkey
		res := vk.Do(ctx, vk.B().Geopos().Key(valkeyx.KeyDriversAll).Member(members...).Build())
		arr, err := res.ToArray()
		if err != nil {
			f.metrics.FollowLookupErrors.Inc()
			if f.clock.Now().Sub(lastWarn) >= remoteWarnInterval {
				f.log.Warn("remote car GEOPOS failed", "err", err, "cars", len(ids))
				lastWarn = f.clock.Now()
			}
			continue
		}
		f.remotes.update(ids, arr)
	}
}
