package gateway

import (
	"sync"
	"time"

	"ridematching/internal/contracts/events"
)

// Position is the last known position of one entity.
type Position struct {
	ID       string
	Lat      float64
	Lng      float64
	Heading  float64
	SpeedKmh float64
	RideID   string
	Phase    string

	seq     int64
	seenAt  time.Time
	version uint64
}

// Store keeps the last position per entity and the set changed since the last
// tick. It is safe for concurrent use: the consumer writes while the ticker
// reads.
type Store struct {
	mu      sync.RWMutex
	stale   time.Duration
	byID    map[string]*Position
	dirty   map[string]struct{}
	version uint64
}

// NewStore creates a Store that expires entities after stale without a
// position (GATEWAY_STALE_S).
func NewStore(stale time.Duration) *Store {
	return &Store{
		stale: stale,
		byID:  make(map[string]*Position),
		dirty: make(map[string]struct{}),
	}
}

// Upsert records it unless it is a redelivery: a seq not greater than the
// current one is ignored and does not mark the entity dirty.
func (s *Store) Upsert(it events.LocationItem, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.byID[it.EntityID]; ok && it.Seq <= cur.seq {
		return
	}
	s.version++
	s.byID[it.EntityID] = &Position{
		ID:       it.EntityID,
		Lat:      it.Lat,
		Lng:      it.Lng,
		Heading:  it.Heading,
		SpeedKmh: it.SpeedKmh,
		RideID:   it.RideID,
		Phase:    string(it.Phase),
		seq:      it.Seq,
		seenAt:   now,
		version:  s.version,
	}
	s.dirty[it.EntityID] = struct{}{}
}

// TakeDirty copies the positions changed since the last call and clears the
// set.
func (s *Store) TakeDirty() map[string]Position {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]Position, len(s.dirty))
	for id := range s.dirty {
		if p, ok := s.byID[id]; ok {
			out[id] = *p
		}
	}
	s.dirty = make(map[string]struct{}, len(out))
	return out
}

// InBBox returns every position inside b.
func (s *Store) InBBox(b BBox) []Position {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Position, 0, len(s.byID))
	for _, p := range s.byID {
		if b.Contains(p.Lat, p.Lng) {
			out = append(out, *p)
		}
	}
	return out
}

// Expire removes entities without a position for longer than the stale window
// and returns their last positions.
func (s *Store) Expire(now time.Time) []Position {
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := now.Add(-s.stale)
	var gone []Position
	for id, p := range s.byID {
		if p.seenAt.Before(cutoff) {
			gone = append(gone, *p)
			delete(s.byID, id)
			delete(s.dirty, id)
		}
	}
	return gone
}

// Len returns the number of tracked entities.
func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.byID)
}
