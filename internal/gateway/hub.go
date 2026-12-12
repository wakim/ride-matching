package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/coder/websocket"

	"ridematching/internal/contracts/api"
)

// closeWait bounds how long CloseAll waits for the close handshakes.
const closeWait = 10 * time.Second

// Hub owns the connected clients and the periodic positions ticker.
type Hub struct {
	store     *Store
	pushEvery time.Duration
	metrics   *Metrics
	log       *slog.Logger

	mu      sync.Mutex
	clients map[*Client]struct{}
}

// NewHub creates a Hub that pushes positions every pushEvery.
func NewHub(store *Store, pushEvery time.Duration, metrics *Metrics, log *slog.Logger) *Hub {
	return &Hub{
		store:     store,
		pushEvery: pushEvery,
		metrics:   metrics,
		log:       log,
		clients:   make(map[*Client]struct{}),
	}
}

// Run pushes positions every pushEvery until ctx is canceled.
func (h *Hub) Run(ctx context.Context) {
	t := time.NewTicker(h.pushEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			h.Tick(now)
		}
	}
}

// Register adds a client that was already accepted.
func (h *Hub) Register(c *Client) {
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	h.metrics.Connections.Inc()
	h.metrics.ConnectionsTotal.Inc()
}

// Unregister removes a client and updates the connections gauge.
func (h *Hub) Unregister(c *Client) {
	h.mu.Lock()
	if _, ok := h.clients[c]; ok {
		delete(h.clients, c)
		h.metrics.Connections.Dec()
	}
	h.mu.Unlock()
}

func (h *Hub) snapshot() []*Client {
	h.mu.Lock()
	defer h.mu.Unlock()
	clients := make([]*Client, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	return clients
}

// BroadcastRideEvent serializes the raw envelope once and queues it to every
// client. A client whose queue is full is closed with 1013: the dashboard
// reconnects and rebuilds the snapshot (http-api.md).
func (h *Hub) BroadcastRideEvent(raw []byte) {
	msg := rideEventMessage(raw)
	for _, c := range h.snapshot() {
		if !c.enqueueRide(msg) {
			c.closeSlow(websocket.StatusTryAgainLater, "ride_queue_full", "slow client")
		}
	}
}

// Tick expires stale entities and sends the positions changes to every client
// that has a viewport.
func (h *Hub) Tick(now time.Time) {
	start := time.Now()
	gone := h.store.Expire(now)
	dirty := h.store.TakeDirty()
	h.metrics.Entities.Set(float64(h.store.Len()))
	for _, c := range h.snapshot() {
		h.pushPositions(c, now, dirty, gone)
	}
	h.metrics.PushDuration.Observe(time.Since(start).Seconds())
}

// pushPositions sends at most one pending positions message per client. A
// dropped message leaves needFull set so the next one recovers the state.
func (h *Hub) pushPositions(c *Client, now time.Time, dirty map[string]Position, gone []Position) {
	c.mu.Lock()
	viewport := c.viewport
	needFull := c.needFull
	gen := c.viewportGen
	c.mu.Unlock()
	if viewport == nil {
		return
	}

	msg := api.PositionsMessage{T: api.MsgPositions, TsMs: now.UnixMilli()}
	if needFull {
		positions := h.store.InBBox(*viewport)
		msg.Full = true
		msg.Items = make([]api.PositionItem, 0, len(positions))
		for _, p := range positions {
			msg.Items = append(msg.Items, positionItem(p))
		}
		msg.Removed = []string{}
	} else {
		for _, p := range dirty {
			if viewport.Contains(p.Lat, p.Lng) {
				msg.Items = append(msg.Items, positionItem(p))
			}
		}
		for _, p := range gone {
			if viewport.Contains(p.Lat, p.Lng) {
				msg.Removed = append(msg.Removed, p.ID)
			}
		}
		if len(msg.Items) == 0 && len(msg.Removed) == 0 {
			return
		}
	}

	raw, err := json.Marshal(msg)
	if err != nil {
		h.log.Warn("marshal positions message", "error", err)
		return
	}
	h.metrics.PushItems.Observe(float64(len(msg.Items)))

	select {
	case c.posSlot <- raw:
		if needFull {
			c.mu.Lock()
			// A newer viewport needs its own full send.
			if c.viewportGen == gen {
				c.needFull = false
			}
			c.mu.Unlock()
		}
	default:
		h.metrics.Dropped.WithLabelValues("positions").Inc()
		c.mu.Lock()
		c.needFull = true
		c.mu.Unlock()
	}
}

// CloseAll starts the close handshake on every client and waits, bounded by
// closeWait, for the handlers to finish. http.Server.Shutdown does not close
// hijacked WebSockets.
func (h *Hub) CloseAll(code websocket.StatusCode, reason string) {
	clients := h.snapshot()
	for _, c := range clients {
		c.closeWith(code, reason)
	}
	timer := time.NewTimer(closeWait)
	defer timer.Stop()
	for _, c := range clients {
		select {
		case <-c.done:
		case <-timer.C:
			return
		}
	}
}

func positionItem(p Position) api.PositionItem {
	return api.PositionItem{
		ID:       p.ID,
		Lat:      p.Lat,
		Lng:      p.Lng,
		Heading:  p.Heading,
		SpeedKmh: p.SpeedKmh,
		RideID:   p.RideID,
		Phase:    p.Phase,
	}
}
