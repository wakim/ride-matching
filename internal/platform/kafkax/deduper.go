package kafkax

import (
	"container/list"
	"sync"

	"ridematching/internal/contracts/events"
)

// Deduper filters repeated ride-events. It keeps an LRU of event ids and an
// LRU of last-seen version per ride, both bounded by size (kafka.md).
type Deduper struct {
	mu       sync.Mutex
	size     int
	ids      map[string]*list.Element
	idOrder  *list.List
	versions map[string]*list.Element
	verOrder *list.List
}

type versionEntry struct {
	rideID  string
	version int
}

// NewDeduper creates a deduper; size 10000 is recommended by the contract.
func NewDeduper(size int) *Deduper {
	if size < 1 {
		size = 1
	}
	return &Deduper{
		size:     size,
		ids:      make(map[string]*list.Element, size),
		idOrder:  list.New(),
		versions: make(map[string]*list.Element, size),
		verOrder: list.New(),
	}
}

// Seen returns true when env must be IGNORED. Otherwise it records the event
// and returns false. It is safe for concurrent use.
func (d *Deduper) Seen(env events.Envelope) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	if _, ok := d.ids[env.EventID]; ok {
		return true
	}
	if el, ok := d.versions[env.RideID]; ok && el.Value.(*versionEntry).version >= env.Version {
		return true
	}

	d.idOrder.PushFront(env.EventID)
	d.ids[env.EventID] = d.idOrder.Front()
	if d.idOrder.Len() > d.size {
		oldest := d.idOrder.Back()
		delete(d.ids, oldest.Value.(string))
		d.idOrder.Remove(oldest)
	}

	if el, ok := d.versions[env.RideID]; ok {
		el.Value.(*versionEntry).version = env.Version
		d.verOrder.MoveToFront(el)
	} else {
		entry := &versionEntry{rideID: env.RideID, version: env.Version}
		d.versions[env.RideID] = d.verOrder.PushFront(entry)
	}
	for d.verOrder.Len() > d.size {
		oldest := d.verOrder.Back()
		delete(d.versions, oldest.Value.(*versionEntry).rideID)
		d.verOrder.Remove(oldest)
	}
	return false
}
