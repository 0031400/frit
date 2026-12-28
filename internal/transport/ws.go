package transport

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

	wsOpCont   = 0x0
	wsOpText   = 0x1
	wsOpBinary = 0x2
	wsOpClose  = 0x8
	wsOpPing   = 0x9
	wsOpPong   = 0xA

	// Max binary frame payload size (256 KiB; frit wire frames are <= 64 KiB + 17B).
	wsMaxFramePayload = 256 * 1024
	wsWriteChunkSize  = 64 * 1024
)

func computeWSAccept(key string) string {
	h := sha1.New()
	_, _ = io.WriteString(h, strings.TrimSpace(key))
	_, _ = io.WriteString(h, wsGUID)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func headerContainsToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// -- WebSocket server listener ---------------------------------------------

type wsListener struct {
	base   net.Listener
	path   string
	srv    *http.Server
	accept chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newWSListener(base net.Listener, reqPath string) *wsListener {
	if reqPath == "" {
		reqPath = "/"
	}
	l := &wsListener{
		base:   base,
		path:   reqPath,
		accept: make(chan net.Conn, 128),
		closed: make(chan struct{}),
	}
	l.srv = &http.Server{
		Handler:           http.HandlerFunc(l.handleUpgrade),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = l.srv.Serve(base)
		l.closeChan()
	}()
	return l
}

func (l *wsListener) closeChan() {
	l.once.Do(func() {
		close(l.closed)
	})
}

func (l *wsListener) handleUpgrade(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != l.path {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet ||
		!headerContainsToken(r.Header, "Connection", "upgrade") ||
		!strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		w.Header().Set("Upgrade", "websocket")
		w.Header().Set("Connection", "Upgrade")
		http.Error(w, "websocket upgrade required", http.StatusUpgradeRequired)
		return
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	rawConn, brw, err := hj.Hijack()
	if err != nil {
		return
	}

	acceptKey := computeWSAccept(key)
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + acceptKey + "\r\n\r\n"
	if _, err := brw.WriteString(resp); err != nil {
		_ = rawConn.Close()
		return
	}
	if err := brw.Flush(); err != nil {
		_ = rawConn.Close()
		return
	}

	wc := newWSConn(rawConn, brw.Reader, false)
	select {
	case l.accept <- wc:
	case <-l.closed:
		_ = wc.Close()
	}
}

func (l *wsListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.accept:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *wsListener) Close() error {
	l.closeChan()
	err := l.srv.Close()
	// Drain any queued unaccepted connections.
	for {
		select {
		case c := <-l.accept:
			_ = c.Close()
		default:
			return err
		}
	}
}

func (l *wsListener) Addr() net.Addr {
	return l.base.Addr()
}

// -- WebSocket client handshake --------------------------------------------

func dialWSHandshake(ctx context.Context, conn net.Conn, ep Endpoint, serverName string) (net.Conn, error) {
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
		defer func() { _ = conn.SetDeadline(time.Time{}) }()
	}

	var keyBytes [16]byte
	if _, err := rand.Read(keyBytes[:]); err != nil {
		return nil, fmt.Errorf("ws key: %w", err)
	}
	key := base64.StdEncoding.EncodeToString(keyBytes[:])

	hostHeader := ep.Host
	if ep.NeedsTLS() && serverName != "" {
		hostHeader = serverName
	}
	defaultPort := 80
	if ep.NeedsTLS() {
		defaultPort = 443
	}
	if ep.Port != defaultPort {
		hostHeader = net.JoinHostPort(hostHeader, strconv.Itoa(ep.Port))
	}

	reqText := fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		ep.RequestURI(), hostHeader, key,
	)
	if _, err := io.WriteString(conn, reqText); err != nil {
		return nil, fmt.Errorf("ws write upgrade: %w", err)
	}

	br := bufio.NewReaderSize(conn, 32*1024)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		return nil, fmt.Errorf("ws read upgrade response: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return nil, fmt.Errorf("ws upgrade failed: status %s", resp.Status)
	}
	expected := computeWSAccept(key)
	if strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")) != expected {
		return nil, errors.New("ws upgrade failed: invalid Sec-WebSocket-Accept")
	}

	return newWSConn(conn, br, true), nil
}

// -- RFC 6455 binary net.Conn adapter --------------------------------------

type wsConn struct {
	raw      net.Conn
	br       *bufio.Reader
	isClient bool

	readMu  sync.Mutex
	readBuf []byte

	writeMu sync.Mutex
}

func newWSConn(raw net.Conn, br *bufio.Reader, isClient bool) *wsConn {
	if br == nil {
		br = bufio.NewReaderSize(raw, 32*1024)
	}
	return &wsConn{
		raw:      raw,
		br:       br,
		isClient: isClient,
	}
}

func (c *wsConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()

	for len(c.readBuf) == 0 {
		opcode, payload, err := c.readFrame()
		if err != nil {
			return 0, err
		}
		switch opcode {
		case wsOpBinary, wsOpCont, wsOpText:
			c.readBuf = payload
		case wsOpPing:
			_ = c.writeFrame(wsOpPong, payload)
		case wsOpPong:
			// Ignore pong frames.
		case wsOpClose:
			_ = c.writeFrame(wsOpClose, nil)
			return 0, io.EOF
		default:
			return 0, fmt.Errorf("ws unsupported opcode: 0x%x", opcode)
		}
	}

	n := copy(p, c.readBuf)
	c.readBuf = c.readBuf[n:]
	return n, nil
}

func (c *wsConn) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > wsWriteChunkSize {
			chunk = p[:wsWriteChunkSize]
		}
		if err := c.writeFrame(wsOpBinary, chunk); err != nil {
			return total, err
		}
		total += len(chunk)
		p = p[len(chunk):]
	}
	return total, nil
}

func (c *wsConn) readFrame() (byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		return 0, nil, err
	}
	opcode := hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)

	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}

	if length > wsMaxFramePayload {
		return 0, nil, fmt.Errorf("ws frame too large: %d", length)
	}

	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(c.br, maskKey[:]); err != nil {
			return 0, nil, err
		}
	}

	payload := make([]byte, int(length))
	if length > 0 {
		if _, err := io.ReadFull(c.br, payload); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= maskKey[i&3]
			}
		}
	}
	return opcode, payload, nil
}

func (c *wsConn) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	var hdr [14]byte
	hdr[0] = 0x80 | (opcode & 0x0F) // FIN = 1
	n := 2
	length := len(payload)
	var maskBit byte
	if c.isClient {
		maskBit = 0x80
	}

	switch {
	case length < 126:
		hdr[1] = maskBit | byte(length)
	case length <= 65535:
		hdr[1] = maskBit | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(length))
		n = 4
	default:
		hdr[1] = maskBit | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(length))
		n = 10
	}

	if c.isClient {
		var maskKey [4]byte
		if _, err := rand.Read(maskKey[:]); err != nil {
			return err
		}
		copy(hdr[n:n+4], maskKey[:])
		n += 4

		frame := make([]byte, n+length)
		copy(frame[:n], hdr[:n])
		for i := range payload {
			frame[n+i] = payload[i] ^ maskKey[i&3]
		}
		_, err := c.raw.Write(frame)
		return err
	}

	if length == 0 {
		_, err := c.raw.Write(hdr[:n])
		return err
	}
	frame := make([]byte, n+length)
	copy(frame[:n], hdr[:n])
	copy(frame[n:], payload)
	_, err := c.raw.Write(frame)
	return err
}

func (c *wsConn) Close() error                       { return c.raw.Close() }
func (c *wsConn) LocalAddr() net.Addr                { return c.raw.LocalAddr() }
func (c *wsConn) RemoteAddr() net.Addr               { return c.raw.RemoteAddr() }
func (c *wsConn) SetDeadline(t time.Time) error      { return c.raw.SetDeadline(t) }
func (c *wsConn) SetReadDeadline(t time.Time) error  { return c.raw.SetReadDeadline(t) }
func (c *wsConn) SetWriteDeadline(t time.Time) error { return c.raw.SetWriteDeadline(t) }
