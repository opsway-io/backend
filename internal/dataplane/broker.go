package dataplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/redis/go-redis/v9"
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
	redisOwnerTTL          = 90 * time.Second
	redisDisconnectChannel = "relay:disconnect"
)

type redisSessionMeta struct {
	PodID           string    `json:"podId"`
	SessionID       string    `json:"sessionId"`
	AgentVersion    string    `json:"agentVersion,omitempty"`
	UpstreamURL     string    `json:"upstreamUrl,omitempty"`
	Region          string    `json:"region,omitempty"`
	ConnectedAt     time.Time `json:"connectedAt"`
	LastHeartbeatAt time.Time `json:"lastHeartbeatAt"`
}

type redisRPCRequest struct {
	ReplyChannel string               `json:"replyChannel"`
	TeamID       uint                 `json:"teamId"`
	Product      entities.ProductSlug `json:"product"`
	Frame        *HTTPRequestFrame    `json:"frame"`
}

type redisRPCResponse struct {
	Frame *HTTPResponseFrame `json:"frame,omitempty"`
	Error string             `json:"error,omitempty"`
}

type redisDisconnectMsg struct {
	TeamID      uint                 `json:"teamId"`
	Product     entities.ProductSlug `json:"product"`
	ExceptPodID string               `json:"exceptPodId,omitempty"`
}

func redisOwnerKey(teamID uint, product entities.ProductSlug) string {
	return fmt.Sprintf("relay:owner:%d:%s", teamID, product)
}

func redisRPCChannel(podID string) string {
	return "relay:rpc:" + podID
}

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
// When Redis is attached via SetRedis, sessions are discoverable and routable across multiple Hub replicas.
type Broker struct {
	mu          sync.RWMutex
	podID       string
	rdb         *redis.Client
	sessions    map[SessionKey]*tunnelSession
	logger      *logrus.Entry
	onStateHook func(key SessionKey, info SessionInfo, connected bool)
}

func NewBroker(logger *logrus.Entry) *Broker {
	if logger == nil {
		logger = logrus.NewEntry(logrus.New())
	}
	host, _ := os.Hostname()
	if strings.TrimSpace(host) == "" {
		host = "hub"
	}
	return &Broker{
		podID:    fmt.Sprintf("%s-%s", host, uuid.NewString()[:8]),
		sessions: make(map[SessionKey]*tunnelSession),
		logger:   logger.WithField("component", "dataplane_broker"),
	}
}

// SetRedis enables multi-replica tunnel ownership tracking, cross-pod HTTP RPC forwarding,
// and cluster-wide disconnect broadcasts.
func (b *Broker) SetRedis(ctx context.Context, rdb *redis.Client) {
	if rdb == nil {
		return
	}
	b.mu.Lock()
	b.rdb = rdb
	podID := b.podID
	b.mu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	go b.runRedisSubscriber(ctx, rdb, podID)
}

func (b *Broker) runRedisSubscriber(ctx context.Context, rdb *redis.Client, podID string) {
	rpcChan := redisRPCChannel(podID)
	for {
		if ctx.Err() != nil {
			return
		}
		ps := rdb.Subscribe(ctx, rpcChan, redisDisconnectChannel)
		ch := ps.Channel()
		for {
			select {
			case <-ctx.Done():
				_ = ps.Close()
				return
			case msg, ok := <-ch:
				if !ok {
					_ = ps.Close()
					goto reconnect
				}
				switch msg.Channel {
				case redisDisconnectChannel:
					var dm redisDisconnectMsg
					if err := json.Unmarshal([]byte(msg.Payload), &dm); err == nil {
						if dm.ExceptPodID == "" || dm.ExceptPodID != podID {
							b.disconnectLocal(dm.TeamID, dm.Product)
						}
					}
				case rpcChan:
					var req redisRPCRequest
					if err := json.Unmarshal([]byte(msg.Payload), &req); err == nil && req.ReplyChannel != "" && req.Frame != nil {
						go b.handleRemoteRPC(ctx, rdb, req)
					}
				}
			}
		}
	reconnect:
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func (b *Broker) handleRemoteRPC(ctx context.Context, rdb *redis.Client, req redisRPCRequest) {
	timeout := defaultRequestTimeout
	if req.Frame.TimeoutMs > 0 {
		timeout = time.Duration(req.Frame.TimeoutMs) * time.Millisecond
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	resp, err := b.roundTripLocal(callCtx, req.TeamID, req.Product, req.Frame)
	out := redisRPCResponse{Frame: resp}
	if err != nil {
		out.Error = err.Error()
	}
	raw, _ := json.Marshal(out)
	_ = rdb.Publish(context.Background(), req.ReplyChannel, string(raw)).Err()
}

func (b *Broker) publishOwnerMeta(key SessionKey, sess *tunnelSession) {
	b.mu.RLock()
	rdb := b.rdb
	podID := b.podID
	b.mu.RUnlock()
	if rdb == nil {
		return
	}
	info := sess.info()
	meta := redisSessionMeta{
		PodID:           podID,
		SessionID:       sess.id,
		AgentVersion:    info.AgentVersion,
		UpstreamURL:     info.UpstreamURL,
		Region:          info.Region,
		ConnectedAt:     info.ConnectedAt,
		LastHeartbeatAt: info.LastHeartbeatAt,
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = rdb.Set(ctx, redisOwnerKey(key.TeamID, key.Product), string(raw), redisOwnerTTL).Err()
}

func (b *Broker) readOwnerMeta(key SessionKey) (*redisSessionMeta, bool) {
	b.mu.RLock()
	rdb := b.rdb
	b.mu.RUnlock()
	if rdb == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	raw, err := rdb.Get(ctx, redisOwnerKey(key.TeamID, key.Product)).Result()
	if err != nil || raw == "" {
		return nil, false
	}
	var meta redisSessionMeta
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		return nil, false
	}
	return &meta, true
}

func (b *Broker) clearOwnerMetaIfOwned(key SessionKey, sessionID string) bool {
	b.mu.RLock()
	rdb := b.rdb
	b.mu.RUnlock()
	if rdb == nil {
		return true
	}
	meta, ok := b.readOwnerMeta(key)
	if !ok {
		return true
	}
	if meta.SessionID != sessionID {
		// Another replica already owns a newer tunnel for this (team, product).
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = rdb.Del(ctx, redisOwnerKey(key.TeamID, key.Product)).Err()
	return true
}

func (b *Broker) broadcastDisconnect(teamID uint, product entities.ProductSlug, exceptPodID string) {
	b.mu.RLock()
	rdb := b.rdb
	b.mu.RUnlock()
	if rdb == nil {
		return
	}
	raw, _ := json.Marshal(redisDisconnectMsg{
		TeamID:      teamID,
		Product:     product,
		ExceptPodID: exceptPodID,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = rdb.Publish(ctx, redisDisconnectChannel, string(raw)).Err()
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
		b.publishOwnerMeta(key, sess)
		return nil
	})

	b.mu.Lock()
	if prev, ok := b.sessions[key]; ok {
		prev.shutdown()
	}
	b.sessions[key] = sess
	hook := b.onStateHook
	podID := b.podID
	b.mu.Unlock()

	b.publishOwnerMeta(key, sess)
	b.broadcastDisconnect(teamID, product, podID)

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

		stillOwner := b.clearOwnerMetaIfOwned(key, sess.id)
		if hook != nil && stillOwner {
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

// Disconnect forcefully terminates an active tunnel session across all Hub replicas
// (e.g. on token rotation, delete, or switch to managed_saas).
func (b *Broker) Disconnect(teamID uint, product entities.ProductSlug) {
	b.disconnectLocal(teamID, product)
	b.mu.RLock()
	rdb := b.rdb
	podID := b.podID
	b.mu.RUnlock()
	if rdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = rdb.Del(ctx, redisOwnerKey(teamID, product)).Err()
		cancel()
		b.broadcastDisconnect(teamID, product, podID)
	}
}

func (b *Broker) disconnectLocal(teamID uint, product entities.ProductSlug) {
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

// GetSessionInfo returns live connection status for a (teamID, product) tunnel across replicas.
func (b *Broker) GetSessionInfo(teamID uint, product entities.ProductSlug) SessionInfo {
	key := SessionKey{TeamID: teamID, Product: product}
	b.mu.RLock()
	sess, ok := b.sessions[key]
	b.mu.RUnlock()
	if ok {
		return sess.info()
	}
	if meta, ok := b.readOwnerMeta(key); ok {
		return SessionInfo{
			Connected:       true,
			AgentVersion:    meta.AgentVersion,
			UpstreamURL:     meta.UpstreamURL,
			Region:          meta.Region,
			ConnectedAt:     meta.ConnectedAt,
			LastHeartbeatAt: meta.LastHeartbeatAt,
		}
	}
	return SessionInfo{Connected: false}
}

// RoundTrip sends an HTTP request frame through the active reverse tunnel (local or remote replica)
// and awaits its response.
func (b *Broker) RoundTrip(ctx context.Context, teamID uint, product entities.ProductSlug, req *HTTPRequestFrame) (*HTTPResponseFrame, error) {
	if req == nil {
		return nil, fmt.Errorf("nil request frame")
	}
	if req.ID == "" {
		req.ID = uuid.NewString()
	}
	if req.TimeoutMs <= 0 {
		timeout := defaultRequestTimeout
		if deadline, ok := ctx.Deadline(); ok {
			if rem := time.Until(deadline); rem > 0 {
				timeout = rem
			}
		}
		req.TimeoutMs = timeout.Milliseconds()
	}

	resp, err := b.roundTripLocal(ctx, teamID, product, req)
	if !errors.Is(err, ErrTunnelNotConnected) {
		return resp, err
	}

	// Cross-replica RPC via Redis Pub/Sub if another Hub pod owns the tunnel.
	b.mu.RLock()
	rdb := b.rdb
	podID := b.podID
	b.mu.RUnlock()
	if rdb == nil {
		return nil, ErrTunnelNotConnected
	}

	meta, ok := b.readOwnerMeta(SessionKey{TeamID: teamID, Product: product})
	if !ok || meta.PodID == "" || meta.PodID == podID {
		return nil, ErrTunnelNotConnected
	}

	replyChan := "relay:resp:" + req.ID
	ps := rdb.Subscribe(ctx, replyChan)
	defer ps.Close()
	if _, err := ps.Receive(ctx); err != nil {
		return nil, fmt.Errorf("failed subscribing to BYOC RPC reply channel: %w", err)
	}

	rpcPayload, err := json.Marshal(redisRPCRequest{
		ReplyChannel: replyChan,
		TeamID:       teamID,
		Product:      product,
		Frame:        req,
	})
	if err != nil {
		return nil, err
	}
	if err := rdb.Publish(ctx, redisRPCChannel(meta.PodID), string(rpcPayload)).Err(); err != nil {
		return nil, fmt.Errorf("failed forwarding BYOC request to owning replica: %w", err)
	}

	timeout := time.Duration(req.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = defaultRequestTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case msg, ok := <-ps.Channel():
		if !ok || msg == nil {
			return nil, ErrTunnelClosed
		}
		var rpcResp redisRPCResponse
		if err := json.Unmarshal([]byte(msg.Payload), &rpcResp); err != nil {
			return nil, fmt.Errorf("invalid BYOC RPC response: %w", err)
		}
		if rpcResp.Error != "" {
			switch rpcResp.Error {
			case ErrTunnelNotConnected.Error():
				return nil, ErrTunnelNotConnected
			case ErrTunnelClosed.Error():
				return nil, ErrTunnelClosed
			case ErrTunnelTimeout.Error():
				return nil, ErrTunnelTimeout
			default:
				return nil, errors.New(rpcResp.Error)
			}
		}
		return rpcResp.Frame, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, ErrTunnelTimeout
	}
}

func (b *Broker) roundTripLocal(ctx context.Context, teamID uint, product entities.ProductSlug, req *HTTPRequestFrame) (*HTTPResponseFrame, error) {
	key := SessionKey{TeamID: teamID, Product: product}
	b.mu.RLock()
	sess, ok := b.sessions[key]
	b.mu.RUnlock()
	if !ok {
		return nil, ErrTunnelNotConnected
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
