// Package transport provides unified net.Listener and net.Conn dialing across
// tcp://, tls://, ws://, and wss:// using only the Go standard library.
package transport

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Endpoint is a parsed frit server listen or dial URL.
type Endpoint struct {
	Scheme string // "tcp" | "tls" | "ws" | "wss"
	Host   string
	Port   int
	Path   string // WebSocket request path (always starts with "/" for ws/wss)
	Query  string // Optional raw query string for ws/wss
	Raw    string
}

// HostPort returns "host:port" suitable for net.Dial / net.Listen.
func (e Endpoint) HostPort() string {
	return net.JoinHostPort(e.Host, strconv.Itoa(e.Port))
}

// NeedsTLS reports whether this endpoint wraps the connection in TLS.
func (e Endpoint) NeedsTLS() bool {
	return e.Scheme == "tls" || e.Scheme == "wss"
}

// IsWS reports whether this endpoint uses WebSocket framing.
func (e Endpoint) IsWS() bool {
	return e.Scheme == "ws" || e.Scheme == "wss"
}

// RequestURI returns the HTTP request target for WebSocket Upgrade.
func (e Endpoint) RequestURI() string {
	p := e.Path
	if p == "" {
		p = "/"
	}
	if e.Query != "" {
		return p + "?" + e.Query
	}
	return p
}

// ServerTLS configures server-side TLS certificates for tls:// and wss://.
type ServerTLS struct {
	CertFile string `json:"certFile,omitempty"`
	KeyFile  string `json:"keyFile,omitempty"`
}

// ClientTLS configures optional client-side TLS parameters for tls:// and wss://.
type ClientTLS struct {
	ServerName string `json:"serverName,omitempty"`
	Insecure   bool   `json:"insecure,omitempty"`
}

// IsZero reports whether no client TLS overrides are set.
func (c *ClientTLS) IsZero() bool {
	return c == nil || (strings.TrimSpace(c.ServerName) == "" && !c.Insecure)
}

// Equal reports whether two ClientTLS pointers represent identical settings.
func (c *ClientTLS) Equal(other *ClientTLS) bool {
	var aSN, bSN string
	var aIn, bIn bool
	if c != nil {
		aSN = strings.TrimSpace(c.ServerName)
		aIn = c.Insecure
	}
	if other != nil {
		bSN = strings.TrimSpace(other.ServerName)
		bIn = other.Insecure
	}
	return aSN == bSN && aIn == bIn
}

// ParseEndpoint validates and parses a tcp://, tls://, ws://, or wss:// URL.
func ParseEndpoint(raw string) (Endpoint, error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil {
		return Endpoint{}, fmt.Errorf("invalid address %q: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "tcp", "tls", "ws", "wss":
	default:
		return Endpoint{}, fmt.Errorf("unsupported scheme %q (expected tcp, tls, ws, or wss)", raw)
	}
	host := u.Hostname()
	if host == "" {
		return Endpoint{}, fmt.Errorf("invalid address (missing host): %q", raw)
	}

	portText := u.Port()
	var port int
	if portText == "" {
		switch scheme {
		case "ws":
			port = 80
		case "tls", "wss":
			port = 443
		default:
			return Endpoint{}, fmt.Errorf("invalid address (port is required for tcp): %q", raw)
		}
	} else {
		p, err := strconv.Atoi(portText)
		if err != nil || p <= 0 || p > 65535 {
			return Endpoint{}, fmt.Errorf("invalid port in address: %q", raw)
		}
		port = p
	}

	reqPath := ""
	if scheme == "ws" || scheme == "wss" {
		reqPath = u.Path
		if reqPath == "" {
			reqPath = "/"
		} else if !strings.HasPrefix(reqPath, "/") {
			reqPath = "/" + reqPath
		}
	}

	return Endpoint{
		Scheme: scheme,
		Host:   host,
		Port:   port,
		Path:   reqPath,
		Query:  u.RawQuery,
		Raw:    trimmed,
	}, nil
}

// Listen creates a net.Listener for tcp://, tls://, ws://, or wss://.
func Listen(ctx context.Context, lc *net.ListenConfig, ep Endpoint, tlsCfg *ServerTLS) (net.Listener, error) {
	if lc == nil {
		lc = &net.ListenConfig{}
	}
	baseLn, err := lc.Listen(ctx, "tcp", ep.HostPort())
	if err != nil {
		return nil, err
	}

	ln := baseLn
	if ep.NeedsTLS() {
		if tlsCfg == nil || strings.TrimSpace(tlsCfg.CertFile) == "" || strings.TrimSpace(tlsCfg.KeyFile) == "" {
			_ = baseLn.Close()
			return nil, errors.New("tls.certFile and tls.keyFile are required for tls:// and wss://")
		}
		cert, err := tls.LoadX509KeyPair(tlsCfg.CertFile, tlsCfg.KeyFile)
		if err != nil {
			_ = baseLn.Close()
			return nil, fmt.Errorf("load tls certificate: %w", err)
		}
		ln = tls.NewListener(baseLn, &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		})
	}

	if ep.IsWS() {
		return newWSListener(ln, ep.Path), nil
	}
	return ln, nil
}

// Dial connects to a tcp://, tls://, ws://, or wss:// frit server.
func Dial(ctx context.Context, ep Endpoint, tlsCfg *ClientTLS) (net.Conn, error) {
	var dialer net.Dialer
	rawConn, err := dialer.DialContext(ctx, "tcp", ep.HostPort())
	if err != nil {
		return nil, err
	}

	conn := rawConn
	serverName := ep.Host
	insecure := false
	if tlsCfg != nil {
		if sn := strings.TrimSpace(tlsCfg.ServerName); sn != "" {
			serverName = sn
		}
		insecure = tlsCfg.Insecure
	}

	if ep.NeedsTLS() {
		tc := tls.Client(conn, &tls.Config{
			ServerName:         serverName,
			InsecureSkipVerify: insecure,
			MinVersion:         tls.VersionTLS12,
		})
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("tls handshake: %w", err)
		}
		conn = tc
	}

	if ep.IsWS() {
		wsConn, err := dialWSHandshake(ctx, conn, ep, serverName)
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		return wsConn, nil
	}
	return conn, nil
}
