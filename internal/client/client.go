// Package client implements the internal-side frit-new client with dynamic
// tunnel management, exponential-backoff reconnect, and live telemetry.
package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"frit-new/internal/config"
	"frit-new/internal/protocol"
	"frit-new/internal/relay"
	"frit-new/internal/secure"
	"frit-new/internal/wire"
)

const (
	minReconnectDelay    = 2 * time.Second
	maxReconnectDelay    = 30 * time.Second
	handshakeTimeout     = 10 * time.Second
	controlReadTimeout   = 90 * time.Second
	controlWriteTimeout  = 10 * time.Second
	rpcTimeout           = 8 * time.Second
	loginTimeout         = 15 * time.Second
	serverConnectTimeout = 10 * time.Second
	dataConnectTimeout   = 5 * time.Second
	localConnectTimeout  = 3 * time.Second
)

// TunnelView is the live view of one tunnel rule returned by the Client Web API.
type TunnelView struct {
	ID          string `json:"id"`
	LocalIP     string `json:"localIP"`
	LocalPort   int    `json:"localPort"`
	RemoteIP    string `json:"remoteIP"`
	RemotePort  int    `json:"remotePort"`
	Enabled     bool   `json:"enabled"`
	Status      string `json:"status"` // listening | error | disabled | pending | disconnected
	Error       string `json:"error,omitempty"`
	ActiveConns int64  `json:"activeConns"`
	TxBytes     int64  `json:"txBytes"`
	RxBytes     int64  `json:"rxBytes"`
}

// StatusSnapshot is the full client status returned by the Web API and SSE.
type StatusSnapshot struct {
	Mode        string       `json:"mode"`
	ServerAddr  string       `json:"serverAddr"`
	State       string       `json:"state"` // connecting | connected | reconnecting | auth_failed
	LastError   string       `json:"lastError,omitempty"`
	SessionID   string       `json:"sessionId,omitempty"`
	ConnectedAt *time.Time   `json:"connectedAt,omitempty"`
	ActiveConns int64        `json:"activeConns"`
	TxBytes     int64        `json:"txBytes"`
	RxBytes     int64        `json:"rxBytes"`
	Tunnels     []TunnelView `json:"tunnels"`
}

// TunnelInput represents a create/update request from the Web API.
type TunnelInput struct {
	LocalIP    string `json:"localIP"`
	LocalPort  int    `json:"localPort"`
	RemoteIP   string `json:"remoteIP"`
	RemotePort int    `json:"remotePort"`
	Enabled    *bool  `json:"enabled,omitempty"`
}

type tunnelEntry struct {
	spec        protocol.TunnelSpec
	status      string
	errMsg      string
	activeConns atomic.Int64
	txBytes     atomic.Int64
	rxBytes     atomic.Int64
}

type activeControl struct {
	sessionID string
	ctrl      *wire.Conn

	mu      sync.Mutex
	nextReq int
	waiters map[int]chan protocol.Message
	closed  bool
}

func (a *activeControl) request(build func(reqID int) protocol.Message, timeout time.Duration) (protocol.Message, error) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil, errors.New("control connection closed")
	}
	a.nextReq++
	id := a.nextReq
	ch := make(chan protocol.Message, 1)
	a.waiters[id] = ch
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		delete(a.waiters, id)
		a.mu.Unlock()
	}()

	if err := a.ctrl.WriteControlTimeout(build(id), controlWriteTimeout); err != nil {
		return nil, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case msg := <-ch:
		return msg, nil
	case <-timer.C:
		return nil, errors.New("server response timed out")
	}
}

func (a *activeControl) resolve(reqID int, msg protocol.Message) {
	a.mu.Lock()
	ch := a.waiters[reqID]
	a.mu.Unlock()
	if ch != nil {
		select {
		case ch <- msg:
		default:
		}
	}
}

func (a *activeControl) markClosed() {
	a.mu.Lock()
	a.closed = true
	a.mu.Unlock()
}

// Client is a frit-new client instance.
type Client struct {
	cfg config.Client
	log *slog.Logger

	mu          sync.Mutex
	order       []string
	tunnels     map[string]*tunnelEntry
	state       string
	lastError   string
	sessionID   string
	connectedAt *time.Time
	active      *activeControl

	connMu     sync.Mutex
	connClosed bool
	conns      map[net.Conn]struct{}

	subMu sync.Mutex
	subs  map[chan struct{}]struct{}

	totalActive atomic.Int64
	totalTx     atomic.Int64
	totalRx     atomic.Int64

	wg           sync.WaitGroup
	shutdownOnce sync.Once
}

// New builds a client from validated configuration.
func New(cfg config.Client, logger *slog.Logger) *Client {
	c := &Client{
		cfg:     cfg,
		log:     logger.With("component", "client"),
		order:   make([]string, 0, len(cfg.Tunnels)),
		tunnels: make(map[string]*tunnelEntry, len(cfg.Tunnels)),
		state:   "connecting",
		conns:   make(map[net.Conn]struct{}),
		subs:    make(map[chan struct{}]struct{}),
	}
	for _, t := range cfg.Tunnels {
		st := "disconnected"
		if !t.Enabled {
			st = "disabled"
		}
		c.order = append(c.order, t.ID)
		c.tunnels[t.ID] = &tunnelEntry{spec: t, status: st}
	}
	return c
}

// Run keeps the client connected to the server until ctx is cancelled.
func (c *Client) Run(ctx context.Context) error {
	watchDone := make(chan struct{})
	defer close(watchDone)
	go func() {
		select {
		case <-ctx.Done():
			c.closeAll()
		case <-watchDone:
		}
	}()

	backoff := minReconnectDelay
	for ctx.Err() == nil {
		connected, err := c.session(ctx)
		if ctx.Err() != nil {
			break
		}
		if connected {
			backoff = minReconnectDelay
		}
		if err != nil {
			c.log.Warn("session ended", "err", err)
			c.mu.Lock()
			if errors.Is(err, secure.ErrAuthFailed) {
				c.state = "auth_failed"
			} else {
				c.state = "reconnecting"
			}
			c.lastError = err.Error()
			c.sessionID = ""
			c.connectedAt = nil
			for _, e := range c.tunnels {
				if e.spec.Enabled {
					e.status = "disconnected"
					e.errMsg = ""
				}
			}
			c.mu.Unlock()
			c.notify()
		}

		c.log.Info("reconnecting", "delay", backoff.String())
		timer := time.NewTimer(backoff)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
		}
		backoff *= 2
		if backoff > maxReconnectDelay {
			backoff = maxReconnectDelay
		}
	}

	c.closeAll()
	c.wg.Wait()
	c.log.Info("client stopped")
	return nil
}

// Snapshot returns the current client status and tunnel list for the Web API.
func (c *Client) Snapshot() StatusSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()

	tunnels := make([]TunnelView, 0, len(c.order))
	for _, id := range c.order {
		e := c.tunnels[id]
		if e == nil {
			continue
		}
		tunnels = append(tunnels, TunnelView{
			ID:          e.spec.ID,
			LocalIP:     e.spec.LocalIP,
			LocalPort:   e.spec.LocalPort,
			RemoteIP:    e.spec.RemoteIP,
			RemotePort:  e.spec.RemotePort,
			Enabled:     e.spec.Enabled,
			Status:      e.status,
			Error:       e.errMsg,
			ActiveConns: e.activeConns.Load(),
			TxBytes:     e.txBytes.Load(),
			RxBytes:     e.rxBytes.Load(),
		})
	}
	var connAt *time.Time
	if c.connectedAt != nil {
		t := *c.connectedAt
		connAt = &t
	}
	return StatusSnapshot{
		Mode:        "client",
		ServerAddr:  c.cfg.Server,
		State:       c.state,
		LastError:   c.lastError,
		SessionID:   c.sessionID,
		ConnectedAt: connAt,
		ActiveConns: c.totalActive.Load(),
		TxBytes:     c.totalTx.Load(),
		RxBytes:     c.totalRx.Load(),
		Tunnels:     tunnels,
	}
}

// AddTunnel adds a new forwarding rule dynamically and syncs it with the server.
func (c *Client) AddTunnel(in TunnelInput) (TunnelView, error) {
	spec, err := normalizeInput(config.NewTunnelID(), in, true)
	if err != nil {
		return TunnelView{}, err
	}

	c.mu.Lock()
	if spec.Enabled {
		for _, e := range c.tunnels {
			if e.spec.Enabled && e.spec.RemoteIP == spec.RemoteIP && e.spec.RemotePort == spec.RemotePort {
				c.mu.Unlock()
				return TunnelView{}, fmt.Errorf("remote %s:%d is already configured", spec.RemoteIP, spec.RemotePort)
			}
		}
	}
	entry := &tunnelEntry{spec: spec}
	if !spec.Enabled {
		entry.status = "disabled"
	} else if c.active != nil {
		entry.status = "pending"
	} else {
		entry.status = "disconnected"
	}
	c.order = append(c.order, spec.ID)
	c.tunnels[spec.ID] = entry
	active := c.active
	allSpecs := c.collectSpecsLocked()
	c.mu.Unlock()

	if err := config.SaveClientTunnels(c.cfg, allSpecs); err != nil {
		c.log.Warn("persist client config failed", "err", err)
	}

	if spec.Enabled && active != nil {
		c.syncAdd(active, spec)
	}
	c.notify()
	return c.tunnelView(spec.ID)
}

// RemoveTunnel deletes a forwarding rule dynamically and closes its remote listener.
func (c *Client) RemoveTunnel(id string) error {
	c.mu.Lock()
	entry, ok := c.tunnels[id]
	if !ok {
		c.mu.Unlock()
		return fmt.Errorf("tunnel %q not found", id)
	}
	wasEnabled := entry.spec.Enabled
	delete(c.tunnels, id)
	for i, oid := range c.order {
		if oid == id {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
	active := c.active
	allSpecs := c.collectSpecsLocked()
	c.mu.Unlock()

	if err := config.SaveClientTunnels(c.cfg, allSpecs); err != nil {
		c.log.Warn("persist client config failed", "err", err)
	}

	if wasEnabled && active != nil {
		_, err := active.request(func(reqID int) protocol.Message {
			return &protocol.RemoveTunnelReq{Type: protocol.KindRemoveTunnelReq, ReqID: reqID, ID: id}
		}, rpcTimeout)
		if err != nil {
			c.log.Warn("removeTunnel rpc failed", "tunnel", id, "err", err)
		}
	}
	c.notify()
	return nil
}

// UpdateTunnel edits an existing tunnel's endpoints or enabled flag dynamically.
func (c *Client) UpdateTunnel(id string, in TunnelInput) (TunnelView, error) {
	c.mu.Lock()
	entry, ok := c.tunnels[id]
	if !ok {
		c.mu.Unlock()
		return TunnelView{}, fmt.Errorf("tunnel %q not found", id)
	}
	oldSpec := entry.spec
	merged := TunnelInput{
		LocalIP:    in.LocalIP,
		LocalPort:  in.LocalPort,
		RemoteIP:   in.RemoteIP,
		RemotePort: in.RemotePort,
		Enabled:    in.Enabled,
	}
	if strings.TrimSpace(merged.LocalIP) == "" {
		merged.LocalIP = oldSpec.LocalIP
	}
	if merged.LocalPort == 0 {
		merged.LocalPort = oldSpec.LocalPort
	}
	if strings.TrimSpace(merged.RemoteIP) == "" {
		merged.RemoteIP = oldSpec.RemoteIP
	}
	if merged.RemotePort == 0 {
		merged.RemotePort = oldSpec.RemotePort
	}
	spec, err := normalizeInput(id, merged, oldSpec.Enabled)
	if err != nil {
		c.mu.Unlock()
		return TunnelView{}, err
	}
	if spec.Enabled {
		for otherID, e := range c.tunnels {
			if otherID != id && e.spec.Enabled && e.spec.RemoteIP == spec.RemoteIP && e.spec.RemotePort == spec.RemotePort {
				c.mu.Unlock()
				return TunnelView{}, fmt.Errorf("remote %s:%d is already configured", spec.RemoteIP, spec.RemotePort)
			}
		}
	}

	entry.spec = spec
	if !spec.Enabled {
		entry.status = "disabled"
		entry.errMsg = ""
	} else if c.active == nil {
		entry.status = "disconnected"
		entry.errMsg = ""
	} else {
		entry.status = "pending"
		entry.errMsg = ""
	}
	active := c.active
	allSpecs := c.collectSpecsLocked()
	c.mu.Unlock()

	if err := config.SaveClientTunnels(c.cfg, allSpecs); err != nil {
		c.log.Warn("persist client config failed", "err", err)
	}

	if active != nil {
		remoteChanged := oldSpec.RemoteIP != spec.RemoteIP || oldSpec.RemotePort != spec.RemotePort
		if oldSpec.Enabled && (!spec.Enabled || remoteChanged) {
			_, _ = active.request(func(reqID int) protocol.Message {
				return &protocol.RemoveTunnelReq{Type: protocol.KindRemoveTunnelReq, ReqID: reqID, ID: id}
			}, rpcTimeout)
		}
		if spec.Enabled && (!oldSpec.Enabled || remoteChanged) {
			c.syncAdd(active, spec)
		} else if spec.Enabled && oldSpec.Enabled && !remoteChanged {
			// Only local target changed; remote listener stays active.
			c.mu.Lock()
			if e := c.tunnels[id]; e != nil {
				e.status = "listening"
				e.errMsg = ""
			}
			c.mu.Unlock()
		}
	}

	c.notify()
	return c.tunnelView(id)
}

func (c *Client) syncAdd(active *activeControl, spec protocol.TunnelSpec) {
	msg, err := active.request(func(reqID int) protocol.Message {
		return &protocol.AddTunnelReq{Type: protocol.KindAddTunnelReq, ReqID: reqID, Tunnel: spec}
	}, rpcTimeout)

	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.tunnels[spec.ID]
	if e == nil {
		return
	}
	if err != nil {
		e.status = "error"
		e.errMsg = err.Error()
		return
	}
	if res, ok := msg.(*protocol.AddTunnelRes); ok {
		if res.OK {
			e.status = "listening"
			e.errMsg = ""
		} else {
			e.status = "error"
			e.errMsg = res.Error
		}
	}
}

func (c *Client) tunnelView(id string) (TunnelView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.tunnels[id]
	if e == nil {
		return TunnelView{}, fmt.Errorf("tunnel %q not found", id)
	}
	return TunnelView{
		ID:          e.spec.ID,
		LocalIP:     e.spec.LocalIP,
		LocalPort:   e.spec.LocalPort,
		RemoteIP:    e.spec.RemoteIP,
		RemotePort:  e.spec.RemotePort,
		Enabled:     e.spec.Enabled,
		Status:      e.status,
		Error:       e.errMsg,
		ActiveConns: e.activeConns.Load(),
		TxBytes:     e.txBytes.Load(),
		RxBytes:     e.rxBytes.Load(),
	}, nil
}

func (c *Client) collectSpecsLocked() []protocol.TunnelSpec {
	out := make([]protocol.TunnelSpec, 0, len(c.order))
	for _, id := range c.order {
		if e := c.tunnels[id]; e != nil {
			out = append(out, e.spec)
		}
	}
	return out
}

func normalizeInput(id string, in TunnelInput, defaultEnabled bool) (protocol.TunnelSpec, error) {
	localIP := strings.TrimSpace(in.LocalIP)
	if localIP == "" {
		localIP = "127.0.0.1"
	}
	remoteIP := strings.TrimSpace(in.RemoteIP)
	if remoteIP == "" {
		remoteIP = "0.0.0.0"
	}
	if !config.ValidPort(in.LocalPort) {
		return protocol.TunnelSpec{}, fmt.Errorf("invalid localPort: %d", in.LocalPort)
	}
	if !config.ValidPort(in.RemotePort) {
		return protocol.TunnelSpec{}, fmt.Errorf("invalid remotePort: %d", in.RemotePort)
	}
	enabled := defaultEnabled
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	return protocol.TunnelSpec{
		ID:         id,
		LocalIP:    localIP,
		LocalPort:  in.LocalPort,
		RemoteIP:   remoteIP,
		RemotePort: in.RemotePort,
		Enabled:    enabled,
	}, nil
}

// Subscribe registers a non-blocking notification channel for SSE.
func (c *Client) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	c.subMu.Lock()
	c.subs[ch] = struct{}{}
	c.subMu.Unlock()
	return ch, func() {
		c.subMu.Lock()
		delete(c.subs, ch)
		c.subMu.Unlock()
	}
}

func (c *Client) notify() {
	c.subMu.Lock()
	for ch := range c.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	c.subMu.Unlock()
}

// -- connection tracking ---------------------------------------------------

func (c *Client) closeAll() {
	c.shutdownOnce.Do(func() {
		c.connMu.Lock()
		c.connClosed = true
		conns := make([]net.Conn, 0, len(c.conns))
		for conn := range c.conns {
			conns = append(conns, conn)
		}
		c.conns = make(map[net.Conn]struct{})
		c.connMu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
}

func (c *Client) track(conn net.Conn) bool {
	c.connMu.Lock()
	if c.connClosed {
		c.connMu.Unlock()
		_ = conn.Close()
		return false
	}
	c.conns[conn] = struct{}{}
	c.connMu.Unlock()
	return true
}

func (c *Client) closeConn(conn net.Conn) {
	_ = conn.Close()
	c.connMu.Lock()
	delete(c.conns, conn)
	c.connMu.Unlock()
}

// -- session lifecycle -----------------------------------------------------

func (c *Client) session(ctx context.Context) (bool, error) {
	raw, err := c.dial(ctx, c.cfg.ServerHost, c.cfg.ServerPort, serverConnectTimeout)
	if err != nil {
		return false, fmt.Errorf("connect server %s: %w", c.cfg.Server, err)
	}
	defer c.closeConn(raw)

	ctrl, err := wire.HandshakeClient(raw, c.cfg.PSK, handshakeTimeout)
	if err != nil {
		return false, fmt.Errorf("handshake: %w", err)
	}

	c.mu.Lock()
	enabledTunnels := make([]protocol.TunnelSpec, 0, len(c.order))
	for _, id := range c.order {
		if e := c.tunnels[id]; e != nil && e.spec.Enabled {
			enabledTunnels = append(enabledTunnels, e.spec)
		}
	}
	c.mu.Unlock()

	if err := ctrl.WriteControlTimeout(protocol.NewLoginReq(enabledTunnels), controlWriteTimeout); err != nil {
		return false, fmt.Errorf("send loginReq: %w", err)
	}

	_ = ctrl.SetReadDeadline(time.Now().Add(loginTimeout))
	msg, err := ctrl.ReadControl()
	if err != nil {
		return false, fmt.Errorf("read loginRes: %w", err)
	}
	res, ok := msg.(*protocol.LoginRes)
	if !ok {
		return false, fmt.Errorf("unexpected login response %q", msg.Kind())
	}
	if !res.OK {
		return false, fmt.Errorf("login rejected: %s", res.Error)
	}

	act := &activeControl{
		sessionID: res.SessionID,
		ctrl:      ctrl,
		waiters:   make(map[int]chan protocol.Message),
	}
	now := time.Now()
	c.mu.Lock()
	c.active = act
	c.state = "connected"
	c.lastError = ""
	c.sessionID = res.SessionID
	c.connectedAt = &now
	for _, r := range res.Results {
		if e := c.tunnels[r.ID]; e != nil {
			if r.OK {
				e.status = "listening"
				e.errMsg = ""
			} else {
				e.status = "error"
				e.errMsg = r.Error
			}
		}
	}
	c.mu.Unlock()
	defer func() {
		act.markClosed()
		c.mu.Lock()
		if c.active == act {
			c.active = nil
		}
		c.mu.Unlock()
	}()

	c.log.Info("connected", "session", res.SessionID, "tunnels", len(enabledTunnels))
	c.notify()

	for {
		if err := ctrl.SetReadDeadline(time.Now().Add(controlReadTimeout)); err != nil {
			return true, err
		}
		msg, err := ctrl.ReadControl()
		if err != nil {
			if ctx.Err() != nil {
				return true, ctx.Err()
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				return true, fmt.Errorf("no control message for %s", controlReadTimeout)
			}
			return true, err
		}
		switch m := msg.(type) {
		case *protocol.ConnectReq:
			c.wg.Add(1)
			go func() {
				defer c.wg.Done()
				c.handleConnectReq(ctx, res.SessionID, m)
			}()
		case *protocol.Ping:
			if err := ctrl.WriteControlTimeout(&protocol.Pong{Type: protocol.KindPong, ID: m.ID}, controlWriteTimeout); err != nil {
				return true, fmt.Errorf("send pong: %w", err)
			}
		case *protocol.AddTunnelRes:
			act.resolve(m.ReqID, m)
		case *protocol.RemoveTunnelRes:
			act.resolve(m.ReqID, m)
		default:
			c.log.Debug("ignored control message", "type", msg.Kind())
		}
	}
}

func (c *Client) handleConnectReq(ctx context.Context, sessionID string, req *protocol.ConnectReq) {
	c.mu.Lock()
	entry := c.tunnels[req.TunnelID]
	var spec protocol.TunnelSpec
	if entry != nil {
		spec = entry.spec
	}
	c.mu.Unlock()

	if entry == nil || !spec.Enabled {
		c.log.Warn("connectReq for unknown or disabled tunnel", "tunnel", req.TunnelID, "task", req.TaskID)
		return
	}

	dataRaw, err := c.dial(ctx, c.cfg.ServerHost, c.cfg.ServerPort, dataConnectTimeout)
	if err != nil {
		c.log.Error("connect data channel failed", "tunnel", req.TunnelID, "task", req.TaskID, "err", err)
		return
	}
	defer c.closeConn(dataRaw)

	data, err := wire.HandshakeClient(dataRaw, c.cfg.PSK, handshakeTimeout)
	if err != nil {
		c.log.Error("data handshake failed", "tunnel", req.TunnelID, "task", req.TaskID, "err", err)
		return
	}

	localRaw, err := c.dial(ctx, spec.LocalIP, spec.LocalPort, localConnectTimeout)
	if err != nil {
		c.log.Error("connect local service failed",
			"target", net.JoinHostPort(spec.LocalIP, strconv.Itoa(spec.LocalPort)),
			"tunnel", req.TunnelID, "task", req.TaskID, "err", err)
		_ = data.WriteControlTimeout(&protocol.ConnectRes{
			Type:      protocol.KindConnectRes,
			OK:        false,
			SessionID: sessionID,
			TunnelID:  req.TunnelID,
			TaskID:    req.TaskID,
			Error:     err.Error(),
		}, controlWriteTimeout)
		return
	}
	defer c.closeConn(localRaw)

	if err := data.WriteControlTimeout(&protocol.ConnectRes{
		Type:      protocol.KindConnectRes,
		OK:        true,
		SessionID: sessionID,
		TunnelID:  req.TunnelID,
		TaskID:    req.TaskID,
	}, controlWriteTimeout); err != nil {
		c.log.Error("send connectRes failed", "tunnel", req.TunnelID, "task", req.TaskID, "err", err)
		return
	}

	entry.activeConns.Add(1)
	c.totalActive.Add(1)
	c.notify()

	relay.Bridge(localRaw, data, relay.Counters{
		OnPlainToFramed: func(n int64) {
			entry.txBytes.Add(n)
			c.totalTx.Add(n)
		},
		OnFramedToPlain: func(n int64) {
			entry.rxBytes.Add(n)
			c.totalRx.Add(n)
		},
	})

	entry.activeConns.Add(-1)
	c.totalActive.Add(-1)
	c.notify()
}

func (c *Client) dial(ctx context.Context, host string, port int, timeout time.Duration) (net.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(dialCtx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	if !c.track(conn) {
		return nil, errors.New("client shutting down")
	}
	return conn, nil
}
