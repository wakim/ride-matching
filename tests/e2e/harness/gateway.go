//go:build e2e

package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/coder/websocket"

	"ridematching/internal/contracts/api"
	"ridematching/internal/contracts/events"
	"ridematching/internal/geo"
)

// Gateway is a WebSocket client of the Realtime Gateway. It keeps the last
// position of every entity in the viewport and every ride_event in arrival
// order, indexed by ride_id, deduplicated by event_id.
type Gateway struct {
	conn *websocket.Conn

	mu         sync.Mutex
	hello      api.HelloMessage
	positions  map[string]api.PositionItem
	events     map[string][]events.Envelope
	seen       map[string]bool
	duplicates map[string]int // ride_id -> repeated deliveries
	notify     chan struct{}
	readErr    error
}

// ConnectGateway dials the gateway, sends the whole-city viewport and waits for
// the hello message. The read loop lives until ctx is done or the connection
// closes.
func ConnectGateway(ctx context.Context, wsURL string) (*Gateway, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	//nolint:bodyclose // on a 101 the response body is the upgraded connection, owned by conn
	conn, _, err := websocket.Dial(dialCtx, wsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", wsURL, err)
	}
	// A full positions message carries every entity of the whole-city viewport.
	conn.SetReadLimit(16 << 20)

	g := &Gateway{
		conn:       conn,
		positions:  make(map[string]api.PositionItem),
		events:     make(map[string][]events.Envelope),
		seen:       make(map[string]bool),
		duplicates: make(map[string]int),
		notify:     make(chan struct{}),
	}
	go g.readLoop(ctx)

	// The whole Rio bounding box (config.md), so every simulated entity is sent.
	bbox := [4]float64{geo.RioBBox.MinLng, geo.RioBBox.MinLat, geo.RioBBox.MaxLng, geo.RioBBox.MaxLat}
	if err := g.write(ctx, api.ClientMessage{T: api.MsgViewport, BBox: &bbox}); err != nil {
		g.Close()
		return nil, fmt.Errorf("send viewport: %w", err)
	}
	if err := Eventually(ctx, 15*time.Second, 50*time.Millisecond, func() error {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.hello.T != api.MsgHello {
			return errors.New("hello not received")
		}
		return nil
	}); err != nil {
		g.Close()
		return nil, fmt.Errorf("gateway hello: %w", err)
	}
	return g, nil
}

func (g *Gateway) write(ctx context.Context, msg any) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("marshal message: %w", err)
	}
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := g.conn.Write(writeCtx, websocket.MessageText, raw); err != nil {
		return fmt.Errorf("write message: %w", err)
	}
	return nil
}

func (g *Gateway) readLoop(ctx context.Context) {
	for {
		_, data, err := g.conn.Read(ctx)
		if err != nil {
			g.mu.Lock()
			g.readErr = err
			g.broadcastLocked()
			g.mu.Unlock()
			return
		}
		var probe struct {
			T string `json:"t"`
		}
		if err := json.Unmarshal(data, &probe); err != nil {
			continue
		}
		switch probe.T {
		case api.MsgHello:
			var msg api.HelloMessage
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}
			g.mu.Lock()
			g.hello = msg
			g.broadcastLocked()
			g.mu.Unlock()
		case api.MsgPositions:
			var msg api.PositionsMessage
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}
			g.mu.Lock()
			for _, item := range msg.Items {
				g.positions[item.ID] = item
			}
			for _, id := range msg.Removed {
				delete(g.positions, id)
			}
			g.broadcastLocked()
			g.mu.Unlock()
		case api.MsgRideEvent:
			var msg api.RideEventMessage
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}
			g.mu.Lock()
			if g.seen[msg.Event.EventID] {
				g.duplicates[msg.Event.RideID]++
			} else {
				g.seen[msg.Event.EventID] = true
				g.events[msg.Event.RideID] = append(g.events[msg.Event.RideID], msg.Event)
			}
			g.broadcastLocked()
			g.mu.Unlock()
		}
	}
}

func (g *Gateway) broadcastLocked() {
	close(g.notify)
	g.notify = make(chan struct{})
}

// Hello returns the hello message of the connected pod.
func (g *Gateway) Hello() api.HelloMessage {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.hello
}

// Events returns the ride events received for rideID, in arrival order.
func (g *Gateway) Events(rideID string) []events.Envelope {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]events.Envelope(nil), g.events[rideID]...)
}

// AllEvents returns every ride event received, grouped by ride.
func (g *Gateway) AllEvents() map[string][]events.Envelope {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[string][]events.Envelope, len(g.events))
	for rideID, envs := range g.events {
		out[rideID] = append([]events.Envelope(nil), envs...)
	}
	return out
}

// DuplicatesFor counts the repeated deliveries of rideID's events (the
// gateway deduplicates by event_id, so this should stay zero).
func (g *Gateway) DuplicatesFor(rideID string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.duplicates[rideID]
}

// Position returns the last position of entityID ("driver:42").
func (g *Gateway) Position(entityID string) (api.PositionItem, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	item, ok := g.positions[entityID]
	return item, ok
}

// Entity is an id with its last known position.
type Entity struct {
	ID  int
	Pos geo.LatLng
}

// Passengers returns the passenger positions sorted by id.
func (g *Gateway) Passengers() []Entity { return g.entities(events.KindPassenger) }

// Drivers returns the driver positions sorted by id.
func (g *Gateway) Drivers() []Entity { return g.entities(events.KindDriver) }

func (g *Gateway) entities(kind events.EntityKind) []Entity {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]Entity, 0, len(g.positions))
	for id, item := range g.positions {
		k, n, err := events.ParseEntityID(id)
		if err != nil || k != kind {
			continue
		}
		out = append(out, Entity{ID: n, Pos: geo.LatLng{Lat: item.Lat, Lng: item.Lng}})
	}
	sortEntities(out)
	return out
}

// WaitEvent waits for the first event of type typ on rideID, including events
// already received.
func (g *Gateway) WaitEvent(ctx context.Context, rideID string, typ events.EventType, timeout time.Duration) (events.Envelope, error) {
	return g.WaitEventWhere(ctx, rideID, timeout, func(env events.Envelope) bool { return env.Type == typ })
}

// WaitEventWhere waits for the first event of rideID matching match.
func (g *Gateway) WaitEventWhere(ctx context.Context, rideID string, timeout time.Duration, match func(events.Envelope) bool) (events.Envelope, error) {
	deadline := time.Now().Add(timeout)
	for {
		g.mu.Lock()
		for _, env := range g.events[rideID] {
			if match(env) {
				g.mu.Unlock()
				return env, nil
			}
		}
		wait := g.notify
		readErr := g.readErr
		g.mu.Unlock()

		if readErr != nil {
			return events.Envelope{}, fmt.Errorf("gateway connection: %w", readErr)
		}
		remain := time.Until(deadline)
		if remain <= 0 {
			return events.Envelope{}, fmt.Errorf("timeout waiting for an event on ride %s", rideID)
		}
		select {
		case <-ctx.Done():
			return events.Envelope{}, ctx.Err()
		case <-wait:
		case <-time.After(remain):
		}
	}
}

// WaitPositionWithoutRide waits until entityID has a position with no ride_id
// (the simulator resumed cruising after the ride ended).
func (g *Gateway) WaitPositionWithoutRide(ctx context.Context, entityID string, timeout time.Duration) error {
	return Eventually(ctx, timeout, 200*time.Millisecond, func() error {
		item, ok := g.Position(entityID)
		if !ok {
			return fmt.Errorf("no position for %s", entityID)
		}
		if item.RideID != "" {
			return fmt.Errorf("%s still on ride %s (%s)", entityID, item.RideID, item.Phase)
		}
		return nil
	})
}

// Close drops the WebSocket.
func (g *Gateway) Close() {
	if g == nil || g.conn == nil {
		return
	}
	_ = g.conn.CloseNow()
}
