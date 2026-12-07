package dataplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/sirupsen/logrus"
)

var (
	ErrTunnelNotConnected = errors.New("BYOC data plane tunnel is not connected")
	ErrTunnelClosed       = errors.New("BYOC data plane tunnel closed before response")
	ErrTunnelTimeout      = errors.New("BYOC data plane request timed out")
)

const (
	defaultWriteWait       = 15 * time.Second
	defaultPongWait        = 60 * time.Second
	defaultPingInterval    = 25 * time.Second
	defaultRequestTimeout  = 45 * time.Second
	maxWebSocketFrameBytes = 32 * 1024 * 1024 // 32 MiB
)

type SessionKey struct {
	TeamID  uint
	Product entities.ProductSlug
}

type SessionInfo struct {
	Connected       bool
	AgentVersion    string
	UpstreamURL     string
	Region          string
	ConnectedAt     time.Time
	LastHeartbeatAt time.Time
}

type tunnelSession struct {
	id              string
	key             SessionKey
	conn            *websocket.Conn
	writeMu         sync.Mutex
	pendingMu       sync.Mutex
	pending         map[string]chan *HTTPResponseFrame
	metaMu          sync.RWMutex
	agentVersion    string
	upstreamURL     string
	region          string
	connectedAt     time.Time
	lastHeartbeatAt time.Time
	closed          chan struct{}
	closeOnce       sync.Once
}

func (s *tunnelSession) info() SessionInfo {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return SessionInfo{
		Connected:       true,
		AgentVersion:    s.agentVersion,
		UpstreamURL:     s.upstreamURL,
		Region:          s.region,
		ConnectedAt:     s.connectedAt,
		LastHeartbeatAt: s.lastHeartbeatAt,
	}
}

func (s *tunnelSession) writeJSON(env Envelope) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(defaultWriteWait))
	return s.conn.WriteJSON(env)
}

func (s *tunnelSession) writePing() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(defaultWriteWait))
	return s.conn.WriteMessage(websocket.PingMessage, nil)
}

func (s *tunnelSession) closeAllPending() {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	for id, ch := range s.pending {
		close(ch)
		delete(s.pending, id)
	}
}

func (s *tunnelSession) shutdown() {
	s.closeOnce.Do(func() {
		close(s.closed)
		s.closeAllPending()
		_ = s.conn.Close()
	})
}

// Broker maintains live outbound WebSocket reverse-tunnel sessions keyed by (teamID, product).
type Broker struct {
	mu          sync.RWMutex
	sessions    map[SessionKey]*tunnelSession
	logger      *logrus.Entry
	onStateHook func(key SessionKey, info SessionInfo, connected bool)
}

func NewBroker(logger *logrus.Entry) *Broker {
	if logger == nil {
		logger = logrus.NewEntry(logrus.New())
	}
	return &Broker{
		sessions: make(map[SessionKey]*tunnelSession),
		logger:   logger.WithField("component", "dataplane_broker"),
	}
}

func (b *Broker) SetStateHook(hook func(key SessionKey, info SessionInfo, connected bool)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.onStateHook = hook
}

// ServeSession registers a WebSocket tunnel and blocks until the connection closes.
func (b *Broker) ServeSession(teamID uint, product entities.ProductSlug, conn *websocket.Conn, initialMeta HelloFrame) {
	now := time.Now().UTC()
	key := SessionKey{TeamID: teamID, Product: product}
	sess := &tunnelSession{
		id:              uuid.NewString(),
		key:             key,
		conn:            conn,
		pending:         make(map[string]chan *HTTPResponseFrame),
		agentVersion:    initialMeta.AgentVersion,
		upstreamURL:     initialMeta.UpstreamURL,
		region:          initialMeta.Region,
		connectedAt:     now,
		lastHeartbeatAt: now,
		closed:          make(chan struct{}),
	}

	conn.SetReadLimit(maxWebSocketFrameBytes)
	_ = conn.SetReadDeadline(time.Now().Add(defaultPongWait))
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(defaultPongWait))
		sess.metaMu.Lock()
		sess.lastHeartbeatAt = time.Now().UTC()
		sess.metaMu.Unlock()
		return nil
	})

	b.mu.Lock()
	if prev, ok := b.sessions[key]; ok {
		prev.shutdown()
	}
	b.sessions[key] = sess
	hook := b.onStateHook
	b.mu.Unlock()

	if hook != nil {
		hook(key, sess.info(), true)
	}

	b.logger.WithFields(logrus.Fields{
		"teamId":       teamID,
		"product":      product,
		"sessionId":    sess.id,
		"agentVersion": initialMeta.AgentVersion,
	}).Info("BYOC reverse-tunnel agent connected")

	// Start periodic keepalive ping loop.
	go func() {
		ticker := time.NewTicker(defaultPingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-sess.closed:
				return
			case <-ticker.C:
				if err := sess.writePing(); err != nil {
					sess.shutdown()
					return
				}
			}
		}
	}()

	defer func() {
		sess.shutdown()
		b.mu.Lock()
		if cur, ok := b.sessions[key]; ok && cur.id == sess.id {
			delete(b.sessions, key)
		}
		hook := b.onStateHook
		b.mu.Unlock()

		if hook != nil {
			info := sess.info()
			info.Connected = false
			hook(key, info, false)
		}

		b.logger.WithFields(logrus.Fields{
			"teamId":    teamID,
			"product":   product,
			"sessionId": sess.id,
		}).Info("BYOC reverse-tunnel agent disconnected")
	}()

	for {
		_, payload, err := conn.ReadMessage()
		if err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(defaultPongWait))

		var env Envelope
		if err := json.Unmarshal(payload, &env); err != nil {
			b.logger.WithError(err).Warn("invalid frame from BYOC relay agent")
			continue
		}

		switch env.Type {
		case FrameTypeHello:
			if env.Hello != nil {
				sess.metaMu.Lock()
				if env.Hello.AgentVersion != "" {
					sess.agentVersion = env.Hello.AgentVersion
				}
				if env.Hello.UpstreamURL != "" {
					sess.upstreamURL = env.Hello.UpstreamURL
				}
				if env.Hello.Region != "" {
					sess.region = env.Hello.Region
				}
				sess.lastHeartbeatAt = time.Now().UTC()
				sess.metaMu.Unlock()

				b.mu.RLock()
				h := b.onStateHook
				b.mu.RUnlock()
				if h != nil {
					h(key, sess.info(), true)
				}
			}
		case FrameTypePing:
			sess.metaMu.Lock()
			sess.lastHeartbeatAt = time.Now().UTC()
			sess.metaMu.Unlock()
			_ = sess.writeJSON(Envelope{Type: FrameTypePong})
		case FrameTypePong:
			sess.metaMu.Lock()
			sess.lastHeartbeatAt = time.Now().UTC()
			sess.metaMu.Unlock()
		case FrameTypeHTTPResponse:
			if env.HTTPResponse == nil || env.HTTPResponse.ID == "" {
				continue
			}
			sess.pendingMu.Lock()
			ch, ok := sess.pending[env.HTTPResponse.ID]
			if ok {
				delete(sess.pending, env.HTTPResponse.ID)
			}
			sess.pendingMu.Unlock()
			if ok {
				ch <- env.HTTPResponse
				close(ch)
			}
		}
	}
}

// Disconnect forcefully terminates an active tunnel session (e.g. on token rotation or delete).
func (b *Broker) Disconnect(teamID uint, product entities.ProductSlug) {
	key := SessionKey{TeamID: teamID, Product: product}
	b.mu.Lock()
	sess, ok := b.sessions[key]
	if ok {
		delete(b.sessions, key)
	}
	b.mu.Unlock()
	if ok {
		sess.shutdown()
	}
}

// GetSessionInfo returns live connection status for a (teamID, product) tunnel.
func (b *Broker) GetSessionInfo(teamID uint, product entities.ProductSlug) SessionInfo {
	key := SessionKey{TeamID: teamID, Product: product}
	b.mu.RLock()
	sess, ok := b.sessions[key]
	b.mu.RUnlock()
	if !ok {
		return SessionInfo{Connected: false}
	}
	return sess.info()
}

// RoundTrip sends an HTTP request frame through the active reverse tunnel and awaits its response.
func (b *Broker) RoundTrip(ctx context.Context, teamID uint, product entities.ProductSlug, req *HTTPRequestFrame) (*HTTPResponseFrame, error) {
	if req == nil {
		return nil, fmt.Errorf("nil request frame")
	}
	key := SessionKey{TeamID: teamID, Product: product}
	b.mu.RLock()
	sess, ok := b.sessions[key]
	b.mu.RUnlock()
	if !ok {
		return nil, ErrTunnelNotConnected
	}

	if req.ID == "" {
		req.ID = uuid.NewString()
	}
	timeout := defaultRequestTimeout
	if req.TimeoutMs > 0 {
		timeout = time.Duration(req.TimeoutMs) * time.Millisecond
	} else {
		req.TimeoutMs = timeout.Milliseconds()
	}

	respCh := make(chan *HTTPResponseFrame, 1)
	sess.pendingMu.Lock()
	select {
	case <-sess.closed:
		sess.pendingMu.Unlock()
		return nil, ErrTunnelClosed
	default:
		sess.pending[req.ID] = respCh
	}
	sess.pendingMu.Unlock()

	cleanupPending := func() {
		sess.pendingMu.Lock()
		delete(sess.pending, req.ID)
		sess.pendingMu.Unlock()
	}

	if err := sess.writeJSON(Envelope{
		Type:        FrameTypeHTTPRequest,
		HTTPRequest: req,
	}); err != nil {
		cleanupPending()
		sess.shutdown()
		return nil, fmt.Errorf("failed to write request to BYOC tunnel: %w", err)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case resp, ok := <-respCh:
		if !ok || resp == nil {
			return nil, ErrTunnelClosed
		}
		return resp, nil
	case <-ctx.Done():
		cleanupPending()
		return nil, ctx.Err()
	case <-timer.C:
		cleanupPending()
		return nil, ErrTunnelTimeout
	case <-sess.closed:
		cleanupPending()
		return nil, ErrTunnelClosed
	}
}
