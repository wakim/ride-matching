package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"ridematching/internal/contracts/api"
)

// Server serves GET /ws.
type Server struct {
	hub             *Hub
	pod             string
	skipOriginCheck bool
	originPatterns  []string
	log             *slog.Logger
}

// ServerConfig configures Server.
type ServerConfig struct {
	Hub            *Hub
	PodName        string
	AllowedOrigins string // "*", comma-separated hosts, or "" for same-origin only
	Log            *slog.Logger
}

// NewServer builds the WebSocket handler. AllowedOrigins follows
// GATEWAY_ALLOWED_ORIGINS (config.md, C20).
func NewServer(cfg ServerConfig) *Server {
	s := &Server{hub: cfg.Hub, pod: cfg.PodName, log: cfg.Log}
	for _, origin := range strings.Split(cfg.AllowedOrigins, ",") {
		origin = strings.TrimSpace(origin)
		if origin == "" {
			continue
		}
		if origin == "*" {
			s.skipOriginCheck = true
			s.originPatterns = nil
			break
		}
		s.originPatterns = append(s.originPatterns, origin)
	}
	return s
}

// ServeWS accepts the WebSocket, registers the client and blocks until the
// connection ends. The handler owns the connection lifetime; the hub closes
// it on shutdown because http.Server.Shutdown does not.
func (s *Server) ServeWS(w http.ResponseWriter, r *http.Request) {
	opts := websocket.AcceptOptions{}
	if s.skipOriginCheck {
		opts.InsecureSkipVerify = true
	} else if len(s.originPatterns) > 0 {
		opts.OriginPatterns = s.originPatterns
	}
	conn, err := websocket.Accept(w, r, &opts)
	if err != nil {
		s.log.Warn("websocket accept failed", "remote_addr", r.RemoteAddr, "error", err)
		return
	}
	conn.SetReadLimit(readLimit)

	c := newClient(conn, r.RemoteAddr, s.hub.metrics, s.log)
	s.hub.Register(c)
	start := time.Now()
	s.log.Info("websocket connected", "remote_addr", r.RemoteAddr, "pod", s.pod)

	hello, err := json.Marshal(api.HelloMessage{
		T:            api.MsgHello,
		Pod:          s.pod,
		ServerTimeMs: time.Now().UnixMilli(),
	})
	if err == nil {
		c.rideQ <- hello
	}

	// The request context is documented as unsafe after websocket.Accept, so
	// the connection goroutines use their own context, canceled on return.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.writeLoop(ctx)
	go c.keepalive(ctx)

	readErr := c.readLoop(ctx)
	s.hub.Unregister(c)
	_ = conn.CloseNow()
	close(c.done)
	s.log.Info("websocket disconnected",
		"remote_addr", r.RemoteAddr,
		"duration_ms", time.Since(start).Milliseconds(),
		"reason", closeReason(readErr),
	)
}

// closeReason summarizes why the connection ended for the disconnect log.
func closeReason(err error) string {
	if err == nil {
		return "closed"
	}
	return err.Error()
}
