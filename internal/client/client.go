// Package client implements the internal-side frit multi-server client with
// dynamic server/tunnel management, exponential-backoff reconnect, and live telemetry.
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

	"frit/internal/config"
	"frit/internal/protocol"
	"frit/internal/relay"
	"frit/internal/secure"
	"frit/internal/transport"
	"frit/internal/wire"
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

// ServerView is the live view of one remote server connection and its tunnels.
type ServerView struct {
	ID          string            `json:"id"`
	ServerAddr  string            `json:"serverAddr"`
	HasPSK      bool              `json:"hasPsk"`
	TLS         *config.ClientTLS `json:"tls,omitempty"`
	Enabled     bool              `json:"enabled"`
	State       string            `json:"state"` // connecting | connected | reconnecting | auth_failed | disabled
	LastError   string            `json:"lastError,omitempty"`
	SessionID   string            `json:"sessionId,omitempty"`
	ConnectedAt *time.Time        `json:"connectedAt,omitempty"`
	ActiveConns int64             `json:"activeConns"`
	TxBytes     int64             `json:"txBytes"`
	RxBytes     int64             `json:"rxBytes"`
	Tunnels     []TunnelView      `json:"tunnels"`
}

// StatusSnapshot is the full multi-server client status returned by the Web API and SSE.
type StatusSnapshot struct {
	Mode             string       `json:"mode"`
	ConnectedServers int          `json:"connectedServers"`
	TotalServers     int          `json:"totalServers"`
	ActiveConns      int64        `json:"activeConns"`
	TxBytes          int64        `json:"txBytes"`
	RxBytes          int64        `json:"rxBytes"`
	Servers          []ServerView `json:"servers"`
}

// ServerInput represents a create/update server request from the Web API.
type ServerInput struct {
	Server  string            `json:"server"`
	PSK     string            `json:"psk"`
	TLS     *config.ClientTLS `json:"tls,omitempty"`
	Enabled *bool             `json:"enabled,omitempty"`
}

// TunnelInput represents a create/update tunnel request from the Web API.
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

// Client manages concurrent connections to zero or more frit servers.
type Client struct {
	cfg config.Client
	log *slog.Logger

	mu      sync.Mutex
	runCtx  context.Context
	order   []string
	workers map[string]*serverWorker

	subMu sync.Mutex
	subs  map[chan struct{}]struct{}
}

// New builds a multi-server client from validated configuration.
func New(cfg config.Client, logger *slog.Logger) *Client {
	c := &Client{
		cfg:     cfg,
		log:     logger.With("component", "client"),
		order:   make([]string, 0, len(cfg.Servers)),
		workers: make(map[string]*serverWorker, len(cfg.Servers)),
		subs:    make(map[chan struct{}]struct{}),
	}
	for _, sc := range cfg.Servers {
		if sc.ID == "" {
			sc.ID = config.NewServerID()
		}
		w := newServerWorker(sc, c.log, c.notify)
		c.order = append(c.order, sc.ID)
		c.workers[sc.ID] = w
	}
	return c
}

// Run keeps all enabled server workers connected until ctx is cancelled.
func (c *Client) Run(ctx context.Context) error {
	c.mu.Lock()
	c.runCtx = ctx
	initial := make([]*serverWorker, 0, len(c.order))
	for _, id := range c.order {
		if w := c.workers[id]; w != nil {
			initial = append(initial, w)
		}
	}
	c.mu.Unlock()

	for _, w := range initial {
		if w.isEnabled() {
			w.start(ctx)
		}
	}

	<-ctx.Done()

	c.mu.Lock()
	c.runCtx = nil
	all := make([]*serverWorker, 0, len(c.order))
	for _, id := range c.order {
		if w := c.workers[id]; w != nil {
			all = append(all, w)
		}
	}
	c.mu.Unlock()

	var wg sync.WaitGroup
	for _, w := range all {
		wg.Add(1)
		go func(worker *serverWorker) {
			defer wg.Done()
			worker.stop()
		}(w)
	}
	wg.Wait()
	c.log.Info("client stopped")
	return nil
}

// Snapshot returns the live status of all configured servers and their tunnels.
func (c *Client) Snapshot() StatusSnapshot {
	c.mu.Lock()
	workers := make([]*serverWorker, 0, len(c.order))
	for _, id := range c.order {
		if w := c.workers[id]; w != nil {
			workers = append(workers, w)
		}
	}
	c.mu.Unlock()

	servers := make([]ServerView, 0, len(workers))
	var connectedCount int
	var totalActive, totalTx, totalRx int64
	for _, w := range workers {
		sv := w.snapshot()
		if sv.State == "connected" {
			connectedCount++
		}
		totalActive += sv.ActiveConns
		totalTx += sv.TxBytes
		totalRx += sv.RxBytes
		servers = append(servers, sv)
	}

	return StatusSnapshot{
		Mode:             "client",
		ConnectedServers: connectedCount,
		TotalServers:     len(servers),
		ActiveConns:      totalActive,
		TxBytes:          totalTx,
		RxBytes:          totalRx,
		Servers:          servers,
	}
}

// AddServer adds a new remote server dynamically and starts connecting if enabled.
func (c *Client) AddServer(in ServerInput) (ServerView, error) {
	addr := strings.TrimSpace(in.Server)
	if addr == "" {
		return ServerView{}, errors.New("server address is required")
	}
	ep, err := config.ParseServerURL(addr)
	if err != nil {
		return ServerView{}, err
	}
	if in.PSK == "" {
		return ServerView{}, errors.New("psk is required")
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}

	sc := config.ClientServer{
		ID:         config.NewServerID(),
		Server:     ep.Raw,
		PSK:        in.PSK,
		TLS:        config.NormalizeClientTLS(in.TLS),
		Enabled:    enabled,
		Endpoint:   ep,
		ServerHost: ep.Host,
		ServerPort: ep.Port,
	}
	w := newServerWorker(sc, c.log, c.notify)

	c.mu.Lock()
	c.order = append(c.order, sc.ID)
	c.workers[sc.ID] = w
	runCtx := c.runCtx
	c.mu.Unlock()

	c.persist()
	if enabled && runCtx != nil && runCtx.Err() == nil {
		w.start(runCtx)
	}
	c.notify()
	return w.snapshot(), nil
}

// UpdateServer edits an existing server's address, PSK, or enabled flag.
func (c *Client) UpdateServer(serverID string, in ServerInput) (ServerView, error) {
	w, err := c.getWorker(serverID)
	if err != nil {
		return ServerView{}, err
	}

	oldCfg := w.configCopy()
	newAddr := strings.TrimSpace(in.Server)
	if newAddr == "" {
		newAddr = oldCfg.Server
	}
	ep, err := config.ParseServerURL(newAddr)
	if err != nil {
		return ServerView{}, err
	}
	newPSK := in.PSK
	if newPSK == "" {
		newPSK = oldCfg.PSK
	}
	newTLS := oldCfg.TLS
	if in.TLS != nil {
		newTLS = config.NormalizeClientTLS(in.TLS)
	}
	if !ep.NeedsTLS() {
		newTLS = nil
	}
	newEnabled := oldCfg.Enabled
	if in.Enabled != nil {
		newEnabled = *in.Enabled
	}

	connChanged := ep.Raw != oldCfg.Server || newPSK != oldCfg.PSK || !newTLS.Equal(oldCfg.TLS)
	enabledChanged := newEnabled != oldCfg.Enabled

	if connChanged || !newEnabled {
		w.stop()
	}

	w.updateEndpoint(ep, newPSK, newTLS, newEnabled)
	c.persist()

	c.mu.Lock()
	runCtx := c.runCtx
	c.mu.Unlock()

	if newEnabled && (connChanged || enabledChanged) && runCtx != nil && runCtx.Err() == nil {
		w.start(runCtx)
	}
	c.notify()
	return w.snapshot(), nil
}

// RemoveServer stops and deletes a remote server and all its forwarding rules.
func (c *Client) RemoveServer(serverID string) error {
	c.mu.Lock()
	w, ok := c.workers[serverID]
	if !ok {
		c.mu.Unlock()
		return fmt.Errorf("server %q not found", serverID)
	}
	delete(c.workers, serverID)
	for i, oid := range c.order {
		if oid == serverID {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
	c.mu.Unlock()

	w.stop()
	c.persist()
	c.notify()
	return nil
}

// AddTunnel adds a new forwarding rule under a specific server and syncs it live.
func (c *Client) AddTunnel(serverID string, in TunnelInput) (TunnelView, error) {
	w, err := c.getWorker(serverID)
	if err != nil {
		return TunnelView{}, err
	}
	view, err := w.addTunnel(in, c.persist)
	if err != nil {
		return TunnelView{}, err
	}
	c.notify()
	return view, nil
}

// UpdateTunnel edits an existing tunnel under a specific server dynamically.
func (c *Client) UpdateTunnel(serverID, tunnelID string, in TunnelInput) (TunnelView, error) {
	w, err := c.getWorker(serverID)
	if err != nil {
		return TunnelView{}, err
	}
	view, err := w.updateTunnel(tunnelID, in, c.persist)
	if err != nil {
		return TunnelView{}, err
	}
	c.notify()
	return view, nil
}

// RemoveTunnel deletes a forwarding rule under a specific server dynamically.
func (c *Client) RemoveTunnel(serverID, tunnelID string) error {
	w, err := c.getWorker(serverID)
	if err != nil {
		return err
	}
	if err := w.removeTunnel(tunnelID, c.persist); err != nil {
		return err
	}
	c.notify()
	return nil
}

func (c *Client) getWorker(serverID string) (*serverWorker, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.workers[serverID]
	if w == nil {
		return nil, fmt.Errorf("server %q not found", serverID)
	}
	return w, nil
}

func (c *Client) persist() {
	c.mu.Lock()
	workers := make([]*serverWorker, 0, len(c.order))
	for _, id := range c.order {
		if w := c.workers[id]; w != nil {
			workers = append(workers, w)
		}
	}
	c.mu.Unlock()

	all := make([]config.ClientServer, 0, len(workers))
	for _, w := range workers {
		all = append(all, w.configCopy())
	}
	if err := config.SaveClient(c.cfg, all); err != nil {
		c.log.Warn("persist client config failed", "err", err)
	}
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

// -- per-server worker -----------------------------------------------------

type serverWorker struct {
	id     string
	log    *slog.Logger
	notify func()

	lifeMu sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}

	mu          sync.Mutex
	serverAddr  string
	endpoint    transport.Endpoint
	psk         string
	tlsCfg      *config.ClientTLS
	enabled     bool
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

	totalActive atomic.Int64
	totalTx     atomic.Int64
	totalRx     atomic.Int64

	wg sync.WaitGroup
}

func newServerWorker(sc config.ClientServer, baseLog *slog.Logger, notify func()) *serverWorker {
	initState := "connecting"
	if !sc.Enabled {
		initState = "disabled"
	}
	ep := sc.Endpoint
	if ep.Scheme == "" {
		if parsed, err := config.ParseServerURL(sc.Server); err == nil {
			ep = parsed
		} else {
			ep = transport.Endpoint{
				Scheme: "tcp",
				Host:   sc.ServerHost,
				Port:   sc.ServerPort,
				Raw:    sc.Server,
			}
		}
	}
	w := &serverWorker{
		id:         sc.ID,
		log:        baseLog.With("server", sc.Server),
		notify:     notify,
		serverAddr: sc.Server,
		endpoint:   ep,
		psk:        sc.PSK,
		tlsCfg:     config.NormalizeClientTLS(sc.TLS),
		enabled:    sc.Enabled,
		order:      make([]string, 0, len(sc.Tunnels)),
		tunnels:    make(map[string]*tunnelEntry, len(sc.Tunnels)),
		state:      initState,
		conns:      make(map[net.Conn]struct{}),
	}
	for _, t := range sc.Tunnels {
		if t.ID == "" {
			t.ID = config.NewTunnelID()
		}
		st := "disconnected"
		if !t.Enabled {
			st = "disabled"
		}
		w.order = append(w.order, t.ID)
		w.tunnels[t.ID] = &tunnelEntry{spec: t, status: st}
	}
	return w
}

func (w *serverWorker) isEnabled() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.enabled
}

func (w *serverWorker) configCopy() config.ClientServer {
	w.mu.Lock()
	defer w.mu.Unlock()
	tunnels := make([]protocol.TunnelSpec, 0, len(w.order))
	for _, id := range w.order {
		if e := w.tunnels[id]; e != nil {
			tunnels = append(tunnels, e.spec)
		}
	}
	return config.ClientServer{
		ID:         w.id,
		Server:     w.serverAddr,
		PSK:        w.psk,
		TLS:        config.NormalizeClientTLS(w.tlsCfg),
		Enabled:    w.enabled,
		Tunnels:    tunnels,
		Endpoint:   w.endpoint,
		ServerHost: w.endpoint.Host,
		ServerPort: w.endpoint.Port,
	}
}

func (w *serverWorker) updateEndpoint(ep transport.Endpoint, psk string, tlsCfg *config.ClientTLS, enabled bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.serverAddr = ep.Raw
	w.endpoint = ep
	w.psk = psk
	w.tlsCfg = config.NormalizeClientTLS(tlsCfg)
	w.enabled = enabled
	w.log = w.log.With("server", ep.Raw)
	if !enabled {
		w.state = "disabled"
		w.lastError = ""
		w.sessionID = ""
		w.connectedAt = nil
		for _, e := range w.tunnels {
			if e.spec.Enabled {
				e.status = "disconnected"
				e.errMsg = ""
			}
		}
	} else if w.state == "disabled" {
		w.state = "connecting"
		w.lastError = ""
	}
}

func (w *serverWorker) start(parentCtx context.Context) {
	w.lifeMu.Lock()
	if w.done != nil {
		w.lifeMu.Unlock()
		return
	}
	w.connMu.Lock()
	w.connClosed = false
	w.connMu.Unlock()

	ctx, cancel := context.WithCancel(parentCtx)
	done := make(chan struct{})
	w.cancel = cancel
	w.done = done
	w.lifeMu.Unlock()

	w.mu.Lock()
	w.state = "connecting"
	w.lastError = ""
	w.mu.Unlock()
	w.notify()

	go func() {
		defer close(done)
		w.runLoop(ctx)
	}()
}

func (w *serverWorker) stop() {
	w.lifeMu.Lock()
	cancel := w.cancel
	done := w.done
	w.cancel = nil
	w.done = nil
	w.lifeMu.Unlock()

	if cancel != nil {
		cancel()
	}
	w.closeAllConns()
	if done != nil {
		<-done
	}
}

func (w *serverWorker) runLoop(ctx context.Context) {
	watchDone := make(chan struct{})
	defer close(watchDone)
	go func() {
		select {
		case <-ctx.Done():
			w.closeAllConns()
		case <-watchDone:
		}
	}()

	backoff := minReconnectDelay
	for ctx.Err() == nil {
		connected, err := w.session(ctx)
		if ctx.Err() != nil {
			break
		}
		if connected {
			backoff = minReconnectDelay
		}
		if err != nil {
			w.log.Warn("session ended", "err", err)
			w.mu.Lock()
			if errors.Is(err, secure.ErrAuthFailed) {
				w.state = "auth_failed"
			} else {
				w.state = "reconnecting"
			}
			w.lastError = err.Error()
			w.sessionID = ""
			w.connectedAt = nil
			for _, e := range w.tunnels {
				if e.spec.Enabled {
					e.status = "disconnected"
					e.errMsg = ""
				}
			}
			w.mu.Unlock()
			w.notify()
		}

		w.log.Info("reconnecting", "delay", backoff.String())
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

	w.closeAllConns()
	w.wg.Wait()
}

func (w *serverWorker) snapshot() ServerView {
	w.mu.Lock()
	defer w.mu.Unlock()

	tunnels := make([]TunnelView, 0, len(w.order))
	for _, id := range w.order {
		e := w.tunnels[id]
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
	if w.connectedAt != nil {
		t := *w.connectedAt
		connAt = &t
	}
	return ServerView{
		ID:          w.id,
		ServerAddr:  w.serverAddr,
		HasPSK:      w.psk != "",
		TLS:         config.NormalizeClientTLS(w.tlsCfg),
		Enabled:     w.enabled,
		State:       w.state,
		LastError:   w.lastError,
		SessionID:   w.sessionID,
		ConnectedAt: connAt,
		ActiveConns: w.totalActive.Load(),
		TxBytes:     w.totalTx.Load(),
		RxBytes:     w.totalRx.Load(),
		Tunnels:     tunnels,
	}
}

func (w *serverWorker) addTunnel(in TunnelInput, persist func()) (TunnelView, error) {
	spec, err := normalizeInput(config.NewTunnelID(), in, true)
	if err != nil {
		return TunnelView{}, err
	}

	w.mu.Lock()
	if spec.Enabled {
		for _, e := range w.tunnels {
			if e.spec.Enabled && e.spec.RemoteIP == spec.RemoteIP && e.spec.RemotePort == spec.RemotePort {
				w.mu.Unlock()
				return TunnelView{}, fmt.Errorf("remote %s:%d is already configured on this server", spec.RemoteIP, spec.RemotePort)
			}
		}
	}
	entry := &tunnelEntry{spec: spec}
	if !spec.Enabled {
		entry.status = "disabled"
	} else if w.active != nil {
		entry.status = "pending"
	} else {
		entry.status = "disconnected"
	}
	w.order = append(w.order, spec.ID)
	w.tunnels[spec.ID] = entry
	active := w.active
	w.mu.Unlock()

	persist()

	if spec.Enabled && active != nil {
		w.syncAdd(active, spec)
	}
	return w.tunnelView(spec.ID)
}

func (w *serverWorker) removeTunnel(id string, persist func()) error {
	w.mu.Lock()
	entry, ok := w.tunnels[id]
	if !ok {
		w.mu.Unlock()
		return fmt.Errorf("tunnel %q not found", id)
	}
	wasEnabled := entry.spec.Enabled
	delete(w.tunnels, id)
	for i, oid := range w.order {
		if oid == id {
			w.order = append(w.order[:i], w.order[i+1:]...)
			break
		}
	}
	active := w.active
	w.mu.Unlock()

	persist()

	if wasEnabled && active != nil {
		_, err := active.request(func(reqID int) protocol.Message {
			return &protocol.RemoveTunnelReq{Type: protocol.KindRemoveTunnelReq, ReqID: reqID, ID: id}
		}, rpcTimeout)
		if err != nil {
			w.log.Warn("removeTunnel rpc failed", "tunnel", id, "err", err)
		}
	}
	return nil
}

func (w *serverWorker) updateTunnel(id string, in TunnelInput, persist func()) (TunnelView, error) {
	w.mu.Lock()
	entry, ok := w.tunnels[id]
	if !ok {
		w.mu.Unlock()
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
		w.mu.Unlock()
		return TunnelView{}, err
	}
	if spec.Enabled {
		for otherID, e := range w.tunnels {
			if otherID != id && e.spec.Enabled && e.spec.RemoteIP == spec.RemoteIP && e.spec.RemotePort == spec.RemotePort {
				w.mu.Unlock()
				return TunnelView{}, fmt.Errorf("remote %s:%d is already configured on this server", spec.RemoteIP, spec.RemotePort)
			}
		}
	}

	entry.spec = spec
	if !spec.Enabled {
		entry.status = "disabled"
		entry.errMsg = ""
	} else if w.active == nil {
		entry.status = "disconnected"
		entry.errMsg = ""
	} else {
		entry.status = "pending"
		entry.errMsg = ""
	}
	active := w.active
	w.mu.Unlock()

	persist()

	if active != nil {
		remoteChanged := oldSpec.RemoteIP != spec.RemoteIP || oldSpec.RemotePort != spec.RemotePort
		if oldSpec.Enabled && (!spec.Enabled || remoteChanged) {
			_, _ = active.request(func(reqID int) protocol.Message {
				return &protocol.RemoveTunnelReq{Type: protocol.KindRemoveTunnelReq, ReqID: reqID, ID: id}
			}, rpcTimeout)
		}
		if spec.Enabled && (!oldSpec.Enabled || remoteChanged) {
			w.syncAdd(active, spec)
		} else if spec.Enabled && oldSpec.Enabled && !remoteChanged {
			w.mu.Lock()
			if e := w.tunnels[id]; e != nil {
				e.status = "listening"
				e.errMsg = ""
			}
			w.mu.Unlock()
		}
	}
	return w.tunnelView(id)
}

func (w *serverWorker) syncAdd(active *activeControl, spec protocol.TunnelSpec) {
	msg, err := active.request(func(reqID int) protocol.Message {
		return &protocol.AddTunnelReq{Type: protocol.KindAddTunnelReq, ReqID: reqID, Tunnel: spec}
	}, rpcTimeout)

	w.mu.Lock()
	defer w.mu.Unlock()
	e := w.tunnels[spec.ID]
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

func (w *serverWorker) tunnelView(id string) (TunnelView, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	e := w.tunnels[id]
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

// -- connection tracking ---------------------------------------------------

func (w *serverWorker) closeAllConns() {
	w.connMu.Lock()
	w.connClosed = true
	conns := make([]net.Conn, 0, len(w.conns))
	for conn := range w.conns {
		conns = append(conns, conn)
	}
	w.conns = make(map[net.Conn]struct{})
	w.connMu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

func (w *serverWorker) track(conn net.Conn) bool {
	w.connMu.Lock()
	if w.connClosed {
		w.connMu.Unlock()
		_ = conn.Close()
		return false
	}
	w.conns[conn] = struct{}{}
	w.connMu.Unlock()
	return true
}

func (w *serverWorker) closeConn(conn net.Conn) {
	_ = conn.Close()
	w.connMu.Lock()
	delete(w.conns, conn)
	w.connMu.Unlock()
}

// -- session lifecycle -----------------------------------------------------

func (w *serverWorker) session(ctx context.Context) (bool, error) {
	w.mu.Lock()
	addr, ep, psk, tlsCfg := w.serverAddr, w.endpoint, w.psk, config.NormalizeClientTLS(w.tlsCfg)
	w.mu.Unlock()

	raw, err := w.dialServer(ctx, ep, tlsCfg, serverConnectTimeout)
	if err != nil {
		return false, fmt.Errorf("connect server %s: %w", addr, err)
	}
	defer w.closeConn(raw)

	ctrl, err := wire.HandshakeClient(raw, psk, handshakeTimeout)
	if err != nil {
		return false, fmt.Errorf("handshake: %w", err)
	}

	w.mu.Lock()
	enabledTunnels := make([]protocol.TunnelSpec, 0, len(w.order))
	for _, id := range w.order {
		if e := w.tunnels[id]; e != nil && e.spec.Enabled {
			enabledTunnels = append(enabledTunnels, e.spec)
		}
	}
	w.mu.Unlock()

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
	w.mu.Lock()
	w.active = act
	w.state = "connected"
	w.lastError = ""
	w.sessionID = res.SessionID
	w.connectedAt = &now
	for _, r := range res.Results {
		if e := w.tunnels[r.ID]; e != nil {
			if r.OK {
				e.status = "listening"
				e.errMsg = ""
			} else {
				e.status = "error"
				e.errMsg = r.Error
			}
		}
	}
	w.mu.Unlock()
	defer func() {
		act.markClosed()
		w.mu.Lock()
		if w.active == act {
			w.active = nil
		}
		w.mu.Unlock()
	}()

	w.log.Info("connected", "session", res.SessionID, "tunnels", len(enabledTunnels))
	w.notify()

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
			w.wg.Add(1)
			go func() {
				defer w.wg.Done()
				w.handleConnectReq(ctx, res.SessionID, m)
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
			w.log.Debug("ignored control message", "type", msg.Kind())
		}
	}
}

func (w *serverWorker) handleConnectReq(ctx context.Context, sessionID string, req *protocol.ConnectReq) {
	w.mu.Lock()
	entry := w.tunnels[req.TunnelID]
	var spec protocol.TunnelSpec
	if entry != nil {
		spec = entry.spec
	}
	ep, psk, tlsCfg := w.endpoint, w.psk, config.NormalizeClientTLS(w.tlsCfg)
	w.mu.Unlock()

	if entry == nil || !spec.Enabled {
		w.log.Warn("connectReq for unknown or disabled tunnel", "tunnel", req.TunnelID, "task", req.TaskID)
		return
	}

	dataRaw, err := w.dialServer(ctx, ep, tlsCfg, dataConnectTimeout)
	if err != nil {
		w.log.Error("connect data channel failed", "tunnel", req.TunnelID, "task", req.TaskID, "err", err)
		return
	}
	defer w.closeConn(dataRaw)

	data, err := wire.HandshakeClient(dataRaw, psk, handshakeTimeout)
	if err != nil {
		w.log.Error("data handshake failed", "tunnel", req.TunnelID, "task", req.TaskID, "err", err)
		return
	}

	localRaw, err := w.dial(ctx, spec.LocalIP, spec.LocalPort, localConnectTimeout)
	if err != nil {
		w.log.Error("connect local service failed",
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
	defer w.closeConn(localRaw)

	if err := data.WriteControlTimeout(&protocol.ConnectRes{
		Type:      protocol.KindConnectRes,
		OK:        true,
		SessionID: sessionID,
		TunnelID:  req.TunnelID,
		TaskID:    req.TaskID,
	}, controlWriteTimeout); err != nil {
		w.log.Error("send connectRes failed", "tunnel", req.TunnelID, "task", req.TaskID, "err", err)
		return
	}

	entry.activeConns.Add(1)
	w.totalActive.Add(1)
	w.notify()

	relay.Bridge(localRaw, data, relay.Counters{
		OnPlainToFramed: func(n int64) {
			entry.txBytes.Add(n)
			w.totalTx.Add(n)
		},
		OnFramedToPlain: func(n int64) {
			entry.rxBytes.Add(n)
			w.totalRx.Add(n)
		},
	})

	entry.activeConns.Add(-1)
	w.totalActive.Add(-1)
	w.notify()
}

func (w *serverWorker) dialServer(ctx context.Context, ep transport.Endpoint, tlsCfg *config.ClientTLS, timeout time.Duration) (net.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := transport.Dial(dialCtx, ep, tlsCfg)
	if err != nil {
		return nil, err
	}
	if !w.track(conn) {
		return nil, errors.New("client shutting down")
	}
	return conn, nil
}

func (w *serverWorker) dial(ctx context.Context, host string, port int, timeout time.Duration) (net.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(dialCtx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	if !w.track(conn) {
		return nil, errors.New("client shutting down")
	}
	return conn, nil
}
