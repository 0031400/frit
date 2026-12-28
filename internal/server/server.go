// Package server implements the public-side frit server: one control/data
// port plus dynamically managed proxy listeners per anonymous client session.
package server

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"frit/internal/config"
	"frit/internal/protocol"
	"frit/internal/relay"
	"frit/internal/transport"
	"frit/internal/wire"
)

const (
	handshakeTimeout      = 15 * time.Second
	firstFrameTimeout     = 15 * time.Second
	controlWriteTimeout   = 10 * time.Second
	pendingConnectTimeout = 5 * time.Second
	pingInterval          = 30 * time.Second
	pingJitter            = 0.1
	pongTimeout           = 5 * time.Second
	taskIDMax             = 0x7FFFFFFF
	maxTotalConns         = 4096
	maxPendingPerService  = 1024
)

// BindError reports that the main listen address could not be bound.
type BindError struct {
	Addr string
	Err  error
}

func (e *BindError) Error() string { return fmt.Sprintf("cannot bind %s: %v", e.Addr, e.Err) }
func (e *BindError) Unwrap() error { return e.Err }

// TunnelInfo is the read-only view of one active remote listener for the Web API.
type TunnelInfo struct {
	ID          string `json:"id"`
	LocalIP     string `json:"localIP"`
	LocalPort   int    `json:"localPort"`
	RemoteIP    string `json:"remoteIP"`
	RemotePort  int    `json:"remotePort"`
	ListenAddr  string `json:"listenAddr"`
	ActiveConns int64  `json:"activeConns"`
	TxBytes     int64  `json:"txBytes"`
	RxBytes     int64  `json:"rxBytes"`
}

// SessionInfo is the read-only view of one connected client session for the Web API.
type SessionInfo struct {
	ID          string       `json:"id"`
	RemoteAddr  string       `json:"remoteAddr"`
	ConnectedAt time.Time    `json:"connectedAt"`
	RTTMs       int64        `json:"rttMs"`
	ActiveConns int64        `json:"activeConns"`
	TxBytes     int64        `json:"txBytes"`
	RxBytes     int64        `json:"rxBytes"`
	Tunnels     []TunnelInfo `json:"tunnels"`
}

// StatusSnapshot is the full server status returned by the Web API and SSE.
type StatusSnapshot struct {
	Mode        string        `json:"mode"`
	ListenAddr  string        `json:"listenAddr"`
	StartedAt   time.Time     `json:"startedAt"`
	Sessions    []SessionInfo `json:"sessions"`
	TotalConns  int64         `json:"activeConns"`
	TotalTx     int64         `json:"txBytes"`
	TotalRx     int64         `json:"rxBytes"`
	TunnelCount int           `json:"tunnelCount"`
}

// Server is a frit server instance.
type Server struct {
	cfg       config.Server
	log       *slog.Logger
	startedAt time.Time

	lnMu sync.Mutex
	ln   net.Listener

	mu       sync.Mutex
	sessions map[string]*session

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

// New builds a server from validated configuration.
func New(cfg config.Server, logger *slog.Logger) *Server {
	return &Server{
		cfg:       cfg,
		log:       logger.With("component", "server"),
		startedAt: time.Now(),
		sessions:  make(map[string]*session),
		conns:     make(map[net.Conn]struct{}),
		subs:      make(map[chan struct{}]struct{}),
	}
}

// Run serves until ctx is cancelled or the listener fails.
func (s *Server) Run(ctx context.Context) error {
	ep := s.cfg.Endpoint
	if ep.Scheme == "" {
		if s.cfg.Listen != "" {
			parsed, err := transport.ParseEndpoint(s.cfg.Listen)
			if err != nil {
				return &BindError{Addr: s.cfg.Listen, Err: err}
			}
			ep = parsed
		} else {
			ep = transport.Endpoint{
				Scheme: "tcp",
				Host:   s.cfg.Host,
				Port:   s.cfg.Port,
				Raw:    "tcp://" + net.JoinHostPort(s.cfg.Host, strconv.Itoa(s.cfg.Port)),
			}
		}
	}
	ln, err := transport.Listen(ctx, listenConfig(), ep, s.cfg.TLS)
	if err != nil {
		s.log.Error("cannot bind listen address", "addr", ep.Raw, "err", err)
		return &BindError{Addr: ep.Raw, Err: err}
	}
	s.lnMu.Lock()
	s.ln = ln
	s.lnMu.Unlock()
	s.log.Info("listening", "addr", ep.Raw)

	watchDone := make(chan struct{})
	defer close(watchDone)
	go func() {
		select {
		case <-ctx.Done():
			s.shutdown()
		case <-watchDone:
		}
	}()

	for {
		raw, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				break
			}
			s.log.Warn("accept failed", "err", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if !s.track(raw) {
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.handleConn(ctx, raw)
		}()
	}

	s.shutdown()
	s.wg.Wait()
	s.log.Info("server stopped")
	return nil
}

// Snapshot returns a thread-safe view of server metrics and active sessions.
func (s *Server) Snapshot() StatusSnapshot {
	s.mu.Lock()
	list := make([]*session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		list = append(list, sess)
	}
	s.mu.Unlock()

	sort.Slice(list, func(i, j int) bool {
		return list[i].connectedAt.Before(list[j].connectedAt)
	})

	sessions := make([]SessionInfo, 0, len(list))
	tunnelCount := 0
	for _, sess := range list {
		svcs := sess.serviceList()
		sort.Slice(svcs, func(i, j int) bool {
			return svcs[i].spec.RemotePort < svcs[j].spec.RemotePort
		})
		tunnels := make([]TunnelInfo, 0, len(svcs))
		for _, svc := range svcs {
			tunnels = append(tunnels, TunnelInfo{
				ID:          svc.spec.ID,
				LocalIP:     svc.spec.LocalIP,
				LocalPort:   svc.spec.LocalPort,
				RemoteIP:    svc.spec.RemoteIP,
				RemotePort:  svc.spec.RemotePort,
				ListenAddr:  svc.ln.Addr().String(),
				ActiveConns: svc.activeConns.Load(),
				TxBytes:     svc.txBytes.Load(),
				RxBytes:     svc.rxBytes.Load(),
			})
		}
		tunnelCount += len(tunnels)
		sessions = append(sessions, SessionInfo{
			ID:          sess.id,
			RemoteAddr:  sess.remoteAddr,
			ConnectedAt: sess.connectedAt,
			RTTMs:       sess.rttMs.Load(),
			ActiveConns: sess.activeConns.Load(),
			TxBytes:     sess.txBytes.Load(),
			RxBytes:     sess.rxBytes.Load(),
			Tunnels:     tunnels,
		})
	}

	return StatusSnapshot{
		Mode:        "server",
		ListenAddr:  s.cfg.Listen,
		StartedAt:   s.startedAt,
		Sessions:    sessions,
		TotalConns:  s.totalActive.Load(),
		TotalTx:     s.totalTx.Load(),
		TotalRx:     s.totalRx.Load(),
		TunnelCount: tunnelCount,
	}
}

// KickSession forcibly disconnects an active client session.
func (s *Server) KickSession(id string) bool {
	sess := s.getSession(id)
	if sess == nil {
		return false
	}
	s.log.Info("kicking session via web api", "session", id)
	s.removeSession(sess)
	return true
}

// Subscribe registers a channel that is notified (non-blocking) on state changes.
func (s *Server) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.subMu.Lock()
	s.subs[ch] = struct{}{}
	s.subMu.Unlock()
	return ch, func() {
		s.subMu.Lock()
		delete(s.subs, ch)
		s.subMu.Unlock()
	}
}

func (s *Server) notify() {
	s.subMu.Lock()
	for ch := range s.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	s.subMu.Unlock()
}

func (s *Server) shutdown() {
	s.shutdownOnce.Do(func() {
		s.lnMu.Lock()
		ln := s.ln
		s.lnMu.Unlock()
		if ln != nil {
			_ = ln.Close()
		}

		s.mu.Lock()
		sessions := make([]*session, 0, len(s.sessions))
		for _, sess := range s.sessions {
			sessions = append(sessions, sess)
		}
		s.mu.Unlock()
		for _, sess := range sessions {
			sess.close()
		}

		s.connMu.Lock()
		s.connClosed = true
		conns := make([]net.Conn, 0, len(s.conns))
		for c := range s.conns {
			conns = append(conns, c)
		}
		s.conns = make(map[net.Conn]struct{})
		s.connMu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
}

// -- connection tracking ---------------------------------------------------

func (s *Server) track(c net.Conn) bool {
	s.connMu.Lock()
	if s.connClosed || len(s.conns) >= maxTotalConns {
		s.connMu.Unlock()
		_ = c.Close()
		return false
	}
	s.conns[c] = struct{}{}
	s.connMu.Unlock()
	return true
}

func (s *Server) closeConn(c net.Conn) {
	_ = c.Close()
	s.connMu.Lock()
	delete(s.conns, c)
	s.connMu.Unlock()
}

// -- handshake & first-frame dispatch --------------------------------------

func (s *Server) handleConn(ctx context.Context, raw net.Conn) {
	wc, err := wire.HandshakeServer(raw, s.cfg.PSK, handshakeTimeout)
	if err != nil {
		s.log.Warn("handshake failed", "peer", raw.RemoteAddr().String(), "err", err)
		s.closeConn(raw)
		return
	}

	_ = wc.SetReadDeadline(time.Now().Add(firstFrameTimeout))
	msg, err := wc.ReadControl()
	if err != nil {
		s.log.Warn("first control frame failed", "peer", raw.RemoteAddr().String(), "err", err)
		s.closeConn(raw)
		return
	}
	_ = wc.SetReadDeadline(time.Time{})

	switch m := msg.(type) {
	case *protocol.LoginReq:
		s.handleLogin(ctx, wc, m)
	case *protocol.ConnectRes:
		s.handleConnectRes(wc, m)
	default:
		s.log.Warn("unexpected first message", "peer", raw.RemoteAddr().String(), "type", msg.Kind())
		s.closeConn(raw)
	}
}

// -- login / control loop --------------------------------------------------

func newSessionID() string {
	var b [6]byte
	_, _ = crand.Read(b[:])
	return "sess_" + hex.EncodeToString(b[:])
}

func (s *Server) handleLogin(ctx context.Context, wc *wire.Conn, req *protocol.LoginReq) {
	defer s.closeConn(wc.Net())

	sess := &session{
		id:          newSessionID(),
		remoteAddr:  wc.RemoteAddr().String(),
		connectedAt: time.Now(),
		ctrl:        wc,
		done:        make(chan struct{}),
		services:    make(map[string]*service),
		pongs:       make(map[int]chan struct{}),
	}
	sess.log = s.log.With("session", sess.id)

	s.mu.Lock()
	s.sessions[sess.id] = sess
	s.mu.Unlock()

	results := make([]protocol.TunnelResult, 0, len(req.Tunnels))
	seenID := make(map[string]struct{}, len(req.Tunnels))
	for _, spec := range req.Tunnels {
		if spec.ID == "" {
			results = append(results, protocol.TunnelResult{ID: spec.ID, OK: false, Error: "empty tunnel id"})
			continue
		}
		if _, dup := seenID[spec.ID]; dup {
			results = append(results, protocol.TunnelResult{ID: spec.ID, OK: false, Error: "duplicate tunnel id"})
			continue
		}
		seenID[spec.ID] = struct{}{}
		if !config.ValidPort(spec.RemotePort) {
			results = append(results, protocol.TunnelResult{ID: spec.ID, OK: false, Error: "invalid remote port"})
			continue
		}
		svc, err := s.openService(ctx, sess, spec)
		if err != nil {
			results = append(results, protocol.TunnelResult{ID: spec.ID, OK: false, Error: err.Error()})
			continue
		}
		sess.addService(svc)
		results = append(results, protocol.TunnelResult{ID: spec.ID, OK: true})
	}

	res := &protocol.LoginRes{
		Type:      protocol.KindLoginRes,
		OK:        true,
		SessionID: sess.id,
		Results:   results,
	}
	if err := wc.WriteControlTimeout(res, controlWriteTimeout); err != nil {
		sess.log.Error("send loginRes failed", "err", err)
		s.removeSession(sess)
		return
	}
	sess.log.Info("session logged in", "peer", sess.remoteAddr, "tunnels", len(sess.serviceList()))
	s.notify()

	for _, svc := range sess.serviceList() {
		s.startAcceptService(ctx, sess, svc)
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.watchSession(ctx, sess)
	}()

	for {
		msg, err := wc.ReadControl()
		if err != nil {
			if ctx.Err() == nil && !sess.closed.Load() {
				sess.log.Info("control connection closed", "err", err)
			}
			break
		}
		switch m := msg.(type) {
		case *protocol.Pong:
			sess.onPong(m.ID)
		case *protocol.AddTunnelReq:
			s.handleAddTunnel(ctx, sess, m)
		case *protocol.RemoveTunnelReq:
			s.handleRemoveTunnel(sess, m)
		default:
			sess.log.Debug("ignored control message", "type", msg.Kind())
		}
	}
	s.removeSession(sess)
}

func (s *Server) handleAddTunnel(ctx context.Context, sess *session, req *protocol.AddTunnelReq) {
	spec := req.Tunnel
	res := &protocol.AddTunnelRes{
		Type:  protocol.KindAddTunnelRes,
		ReqID: req.ReqID,
		ID:    spec.ID,
	}
	switch {
	case spec.ID == "":
		res.Error = "empty tunnel id"
	case !config.ValidPort(spec.RemotePort):
		res.Error = "invalid remote port"
	case sess.service(spec.ID) != nil:
		res.Error = "tunnel id already active"
	default:
		svc, err := s.openService(ctx, sess, spec)
		if err != nil {
			res.Error = err.Error()
		} else {
			sess.addService(svc)
			s.startAcceptService(ctx, sess, svc)
			res.OK = true
			s.notify()
		}
	}
	if err := sess.send(res); err != nil {
		sess.log.Error("send addTunnelRes failed", "err", err)
		s.removeSession(sess)
	}
}

func (s *Server) handleRemoveTunnel(sess *session, req *protocol.RemoveTunnelReq) {
	svc := sess.removeService(req.ID)
	if svc != nil {
		svc.close()
		sess.log.Info("tunnel removed", "tunnel", req.ID, "remotePort", svc.spec.RemotePort)
		s.notify()
	}
	res := &protocol.RemoveTunnelRes{
		Type:  protocol.KindRemoveTunnelRes,
		ReqID: req.ReqID,
		ID:    req.ID,
		OK:    true,
	}
	if err := sess.send(res); err != nil {
		sess.log.Error("send removeTunnelRes failed", "err", err)
		s.removeSession(sess)
	}
}

func (s *Server) getSession(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

func (s *Server) removeSession(sess *session) {
	s.mu.Lock()
	current := s.sessions[sess.id]
	if current == sess {
		delete(s.sessions, sess.id)
	}
	s.mu.Unlock()
	sess.close()
	if current == sess {
		sess.log.Info("session removed")
		s.notify()
	}
}

func (s *Server) isCurrent(sess *session) bool {
	return s.getSession(sess.id) == sess
}

// -- proxy listeners -------------------------------------------------------

func (s *Server) openService(ctx context.Context, sess *session, spec protocol.TunnelSpec) (*service, error) {
	remoteIP := spec.RemoteIP
	if remoteIP == "" {
		remoteIP = "0.0.0.0"
	}
	spec.RemoteIP = remoteIP
	addr := net.JoinHostPort(remoteIP, strconv.Itoa(spec.RemotePort))
	ln, err := listenConfig().Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	sess.log.Info("tunnel listening", "tunnel", spec.ID, "addr", addr)
	return &service{
		spec:    spec,
		ln:      ln,
		pending: make(map[int]*pending),
	}, nil
}

func (s *Server) startAcceptService(ctx context.Context, sess *session, svc *service) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.acceptService(ctx, sess, svc)
	}()
}

func (s *Server) acceptService(ctx context.Context, sess *session, svc *service) {
	for {
		raw, err := svc.ln.Accept()
		if err != nil {
			if ctx.Err() != nil || svc.isClosed() || errors.Is(err, net.ErrClosed) {
				return
			}
			sess.log.Warn("tunnel accept failed", "tunnel", svc.spec.ID, "err", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if !s.track(raw) {
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.handleExternal(ctx, sess, svc, raw)
		}()
	}
}

func (s *Server) handleExternal(ctx context.Context, sess *session, svc *service, external net.Conn) {
	if sess.suspect() {
		sess.log.Warn("session is being probed, rejecting external connection",
			"tunnel", svc.spec.ID, "peer", external.RemoteAddr().String())
		s.closeConn(external)
		return
	}

	taskID, p, ok := svc.addPending(external)
	if !ok {
		sess.log.Warn("tunnel pending limit reached or closed", "tunnel", svc.spec.ID)
		s.closeConn(external)
		return
	}

	sess.log.Debug("external connection", "tunnel", svc.spec.ID, "task", taskID, "peer", external.RemoteAddr().String())

	if err := sess.send(&protocol.ConnectReq{
		Type:     protocol.KindConnectReq,
		TunnelID: svc.spec.ID,
		TaskID:   taskID,
	}); err != nil {
		sess.log.Error("send connectReq failed; removing session", "task", taskID, "err", err)
		if svc.popPending(taskID) != nil {
			s.closeConn(external)
		}
		s.removeSession(sess)
		return
	}

	timer := time.NewTimer(pendingConnectTimeout)
	defer timer.Stop()

	select {
	case res := <-p.result:
		if res.err != nil {
			sess.log.Warn("pairing rejected", "tunnel", svc.spec.ID, "task", taskID, "err", res.err)
			s.closeConn(external)
		}
		// On success, handleConnectRes owns external (including s.closeConn).
	case <-timer.C:
		if svc.popPending(taskID) != nil {
			sess.log.Warn("pairing timed out, dropping external connection",
				"tunnel", svc.spec.ID, "task", taskID, "peer", external.RemoteAddr().String())
			s.closeConn(external)
			s.probeOrRemove(sess)
		}
	case <-sess.done:
		if svc.popPending(taskID) != nil {
			s.closeConn(external)
		}
	case <-ctx.Done():
		if svc.popPending(taskID) != nil {
			s.closeConn(external)
		}
	}
}

// -- pairing / relay -------------------------------------------------------

func (s *Server) handleConnectRes(wc *wire.Conn, res *protocol.ConnectRes) {
	sess := s.getSession(res.SessionID)
	if sess == nil {
		s.log.Warn("connectRes for unknown session", "session", res.SessionID, "task", res.TaskID)
		s.closeConn(wc.Net())
		return
	}
	svc := sess.service(res.TunnelID)
	if svc == nil {
		sess.log.Warn("connectRes for unknown tunnel", "tunnel", res.TunnelID, "task", res.TaskID)
		s.closeConn(wc.Net())
		return
	}
	p := svc.popPending(res.TaskID)
	if p == nil {
		sess.log.Warn("connectRes for unknown or expired task", "tunnel", res.TunnelID, "task", res.TaskID)
		s.closeConn(wc.Net())
		return
	}

	if !res.OK {
		errMsg := res.Error
		if errMsg == "" {
			errMsg = "client rejected connection"
		}
		p.result <- pairResult{err: errors.New(errMsg)}
		s.closeConn(wc.Net())
		return
	}

	p.result <- pairResult{}
	sess.log.Debug("task paired, relaying", "tunnel", res.TunnelID, "task", res.TaskID)

	svc.activeConns.Add(1)
	sess.activeConns.Add(1)
	s.totalActive.Add(1)
	s.notify()

	relay.Bridge(p.external, wc, relay.Counters{
		OnPlainToFramed: func(n int64) {
			svc.rxBytes.Add(n)
			sess.rxBytes.Add(n)
			s.totalRx.Add(n)
		},
		OnFramedToPlain: func(n int64) {
			svc.txBytes.Add(n)
			sess.txBytes.Add(n)
			s.totalTx.Add(n)
		},
	})

	svc.activeConns.Add(-1)
	sess.activeConns.Add(-1)
	s.totalActive.Add(-1)
	s.closeConn(p.external)
	s.closeConn(wc.Net())
	s.notify()
}

// -- liveness --------------------------------------------------------------

func (s *Server) watchSession(ctx context.Context, sess *session) {
	for {
		delay := time.Duration(float64(pingInterval) * (1 + (rand.Float64()*2-1)*pingJitter))
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-sess.done:
			timer.Stop()
			return
		case <-ctx.Done():
			timer.Stop()
			return
		}
		if !s.isCurrent(sess) {
			return
		}
		if sess.probe(pongTimeout) {
			continue
		}
		if !s.isCurrent(sess) {
			return
		}
		sess.log.Warn("session did not answer ping; removing", "timeout", pongTimeout.String())
		s.removeSession(sess)
		return
	}
}

func (s *Server) probeOrRemove(sess *session) {
	// Coalesce concurrent probes so a burst of timeouts only triggers one ping.
	if !sess.probing.CompareAndSwap(false, true) {
		return
	}
	defer sess.probing.Store(false)

	alive := sess.probe(pongTimeout)
	if !s.isCurrent(sess) {
		return
	}
	if alive {
		sess.log.Info("session answered ping after a pairing timeout")
		return
	}
	sess.log.Warn("session did not answer ping after a pairing timeout; removing")
	s.removeSession(sess)
}

// -- internal state models -------------------------------------------------

type pairResult struct {
	err error
}

type pending struct {
	external net.Conn
	result   chan pairResult
}

type service struct {
	spec protocol.TunnelSpec
	ln   net.Listener

	activeConns atomic.Int64
	txBytes     atomic.Int64
	rxBytes     atomic.Int64

	mu      sync.Mutex
	closed  bool
	nextID  int
	pending map[int]*pending
}

func (svc *service) addPending(external net.Conn) (int, *pending, bool) {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if svc.closed || len(svc.pending) >= maxPendingPerService {
		return 0, nil, false
	}
	for i := 0; i <= len(svc.pending); i++ {
		svc.nextID = svc.nextID%taskIDMax + 1
		if _, busy := svc.pending[svc.nextID]; !busy {
			p := &pending{external: external, result: make(chan pairResult, 1)}
			svc.pending[svc.nextID] = p
			return svc.nextID, p, true
		}
	}
	return 0, nil, false
}

func (svc *service) popPending(taskID int) *pending {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	p := svc.pending[taskID]
	delete(svc.pending, taskID)
	return p
}

func (svc *service) isClosed() bool {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	return svc.closed
}

func (svc *service) close() {
	svc.mu.Lock()
	if svc.closed {
		svc.mu.Unlock()
		return
	}
	svc.closed = true
	pendingMap := svc.pending
	svc.pending = nil
	svc.mu.Unlock()

	_ = svc.ln.Close()
	for _, p := range pendingMap {
		_ = p.external.Close()
	}
}

type session struct {
	id          string
	remoteAddr  string
	connectedAt time.Time
	ctrl        *wire.Conn
	log         *slog.Logger
	done        chan struct{}

	activeConns atomic.Int64
	txBytes     atomic.Int64
	rxBytes     atomic.Int64
	rttMs       atomic.Int64

	mu       sync.Mutex
	services map[string]*service

	probeMu sync.Mutex
	pongMu  sync.Mutex
	pingID  int
	pongs   map[int]chan struct{}

	probing   atomic.Bool
	closed    atomic.Bool
	closeOnce sync.Once
}

func (s *session) addService(svc *service) {
	s.mu.Lock()
	s.services[svc.spec.ID] = svc
	s.mu.Unlock()
}

func (s *session) removeService(id string) *service {
	s.mu.Lock()
	defer s.mu.Unlock()
	svc := s.services[id]
	delete(s.services, id)
	return svc
}

func (s *session) service(id string) *service {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.services[id]
}

func (s *session) serviceList() []*service {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*service, 0, len(s.services))
	for _, svc := range s.services {
		out = append(out, svc)
	}
	return out
}

func (s *session) send(m protocol.Message) error {
	return s.ctrl.WriteControlTimeout(m, controlWriteTimeout)
}

func (s *session) suspect() bool { return s.probing.Load() }

func (s *session) probe(timeout time.Duration) bool {
	if s.closed.Load() {
		return false
	}
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	if s.closed.Load() {
		return false
	}

	s.pongMu.Lock()
	s.pingID++
	id := s.pingID
	waiter := make(chan struct{}, 1)
	s.pongs[id] = waiter
	s.pongMu.Unlock()
	defer func() {
		s.pongMu.Lock()
		delete(s.pongs, id)
		s.pongMu.Unlock()
	}()

	start := time.Now()
	if err := s.ctrl.WriteControlTimeout(&protocol.Ping{Type: protocol.KindPing, ID: id}, timeout); err != nil {
		return false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-waiter:
		s.rttMs.Store(time.Since(start).Milliseconds())
		return true
	case <-timer.C:
		return false
	case <-s.done:
		return false
	}
}

func (s *session) onPong(id int) {
	s.pongMu.Lock()
	waiter := s.pongs[id]
	s.pongMu.Unlock()
	if waiter != nil {
		select {
		case waiter <- struct{}{}:
		default:
		}
	}
}

func (s *session) close() {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		close(s.done)
		for _, svc := range s.serviceList() {
			svc.close()
		}
		_ = s.ctrl.Close()
	})
}
