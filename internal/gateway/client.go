package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/coder/websocket"

	"ridematching/internal/contracts/api"
)

const (
	rideQueueCap = 256
	writeTimeout = 5 * time.Second
	readLimit    = 8 << 10
	keepalive    = 30 * time.Second
)

// Client is one WebSocket connection. All data messages are written by
// writeLoop: coder/websocket does not allow concurrent writes on a connection.
type Client struct {
	conn       *websocket.Conn
	metrics    *Metrics
	log        *slog.Logger
	remoteAddr string

	mu          sync.Mutex
	viewport    *BBox
	viewportGen uint64
	needFull    bool

	rideQ   chan []byte
	posSlot chan []byte

	closeOnce sync.Once
	done      chan struct{}
}

func newClient(conn *websocket.Conn, remoteAddr string, metrics *Metrics, log *slog.Logger) *Client {
	return &Client{
		conn:       conn,
		metrics:    metrics,
		log:        log,
		remoteAddr: remoteAddr,
		rideQ:      make(chan []byte, rideQueueCap),
		posSlot:    make(chan []byte, 1),
		done:       make(chan struct{}),
	}
}

// setViewport replaces the viewport and makes the next positions send full.
func (c *Client) setViewport(b BBox) {
	c.mu.Lock()
	c.viewport = &b
	c.viewportGen++
	c.needFull = true
	c.mu.Unlock()
}

// enqueueRide queues hello, pong or ride_event, reporting whether there was
// room.
func (c *Client) enqueueRide(msg []byte) bool {
	select {
	case c.rideQ <- msg:
		return true
	default:
		return false
	}
}

// closeWith starts the close handshake once and reports whether this call
// started it, so callers count a reason only once per connection.
func (c *Client) closeWith(code websocket.StatusCode, reason string) bool {
	started := false
	c.closeOnce.Do(func() {
		started = true
		go func() {
			_ = c.conn.Close(code, reason)
		}()
	})
	return started
}

// closeSlow closes a client that cannot keep up and counts the reason once.
func (c *Client) closeSlow(code websocket.StatusCode, reason, closeReason string) {
	if c.closeWith(code, closeReason) {
		c.metrics.SlowClientCloses.WithLabelValues(reason).Inc()
	}
}

// readLoop processes client messages until the connection fails or closes.
func (c *Client) readLoop(ctx context.Context) error {
	for {
		typ, data, err := c.conn.Read(ctx)
		if err != nil {
			return err
		}
		if typ != websocket.MessageText {
			c.metrics.ClientMessages.WithLabelValues("unknown", "invalid").Inc()
			continue
		}
		var m api.ClientMessage
		if err := json.Unmarshal(data, &m); err != nil {
			c.metrics.ClientMessages.WithLabelValues("unknown", "invalid").Inc()
			continue
		}
		switch m.T {
		case api.MsgViewport:
			b, ok := ParseBBox(m.BBox)
			if !ok {
				c.metrics.ClientMessages.WithLabelValues(api.MsgViewport, "invalid").Inc()
				c.log.Debug("invalid viewport", "remote_addr", c.remoteAddr)
				continue
			}
			c.setViewport(b)
			c.metrics.ClientMessages.WithLabelValues(api.MsgViewport, "ok").Inc()
		case api.MsgPing:
			if !c.enqueueRide([]byte(pongMessage)) {
				c.closeSlow(websocket.StatusTryAgainLater, "ride_queue_full", "slow client")
				continue
			}
			c.metrics.ClientMessages.WithLabelValues(api.MsgPing, "ok").Inc()
		default:
			c.metrics.ClientMessages.WithLabelValues("unknown", "unknown").Inc()
		}
	}
}

// writeLoop is the only writer of data messages on the connection. It drains
// ride events first so they are never starved by positions.
func (c *Client) writeLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-c.rideQ:
			if !c.write(ctx, msg) {
				return
			}
		default:
			select {
			case <-ctx.Done():
				return
			case msg := <-c.rideQ:
				if !c.write(ctx, msg) {
					return
				}
			case msg := <-c.posSlot:
				if !c.write(ctx, msg) {
					return
				}
			}
		}
	}
}

// write sends one message with the contract write timeout.
func (c *Client) write(ctx context.Context, msg []byte) bool {
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	if err := c.conn.Write(wctx, websocket.MessageText, msg); err != nil {
		if errors.Is(wctx.Err(), context.DeadlineExceeded) {
			c.closeSlow(websocket.StatusPolicyViolation, "write_timeout", "write timeout")
		} else {
			_ = c.conn.CloseNow()
		}
		return false
	}
	c.metrics.MessagesSent.WithLabelValues(messageKind(msg)).Inc()
	return true
}

// keepalive sends WebSocket protocol pings and closes the connection when one
// fails. This is different from the protocol {"t":"ping"} message.
func (c *Client) keepalive(ctx context.Context) {
	t := time.NewTicker(keepalive)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, writeTimeout)
			err := c.conn.Ping(pctx)
			cancel()
			if err != nil {
				_ = c.conn.CloseNow()
				return
			}
		}
	}
}
