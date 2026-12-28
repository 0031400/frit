// Package config loads, validates, and atomically persists frit server
// and client JSON configuration files.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"frit/internal/protocol"
	"frit/internal/transport"
)

// ServerTLS configures server-side TLS certificates for tls:// and wss://.
type ServerTLS = transport.ServerTLS

// ClientTLS configures optional client-side TLS parameters for tls:// and wss://.
type ClientTLS = transport.ClientTLS

// Web configures the embedded HTTP API & React UI server with JWT authentication.
type Web struct {
	Listen    string `json:"listen"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	JWTSecret string `json:"jwtSecret,omitempty"`
}

// Server is the validated configuration of a server instance.
type Server struct {
	Path     string // source JSON file path for atomic persistence
	Listen   string
	PSK      string
	TLS      *ServerTLS
	Web      *Web
	Endpoint transport.Endpoint

	Host string
	Port int
}

// ClientServer is one validated remote server target inside a client config.
type ClientServer struct {
	ID         string // runtime-only "srv_xxxxxxxx"
	Server     string
	PSK        string
	TLS        *ClientTLS
	Enabled    bool
	Tunnels    []protocol.TunnelSpec
	Endpoint   transport.Endpoint
	ServerHost string
	ServerPort int
}

// Client is the validated configuration of a multi-server client instance.
type Client struct {
	Path    string // source JSON file path for atomic persistence
	Web     *Web
	Servers []ClientServer
}

type rawServer struct {
	Listen string     `json:"listen"`
	PSK    string     `json:"psk"`
	TLS    *ServerTLS `json:"tls,omitempty"`
	Web    *Web       `json:"web,omitempty"`
}

type rawTunnel struct {
	LocalIP    string `json:"localIP"`
	LocalPort  int    `json:"localPort"`
	RemoteIP   string `json:"remoteIP"`
	RemotePort int    `json:"remotePort"`
	Enabled    *bool  `json:"enabled,omitempty"`
}

type rawClientServer struct {
	Server  string      `json:"server"`
	PSK     string      `json:"psk"`
	TLS     *ClientTLS  `json:"tls,omitempty"`
	Enabled *bool       `json:"enabled,omitempty"`
	Tunnels []rawTunnel `json:"tunnels"`
}

type rawClient struct {
	Web     *Web              `json:"web,omitempty"`
	Servers []rawClientServer `json:"servers"`

	// Legacy single-server fields (accepted on load, never persisted on save).
	Server  string      `json:"server,omitempty"`
	PSK     string      `json:"psk,omitempty"`
	TLS     *ClientTLS  `json:"tls,omitempty"`
	Tunnels []rawTunnel `json:"tunnels,omitempty"`
}

// NewServerID generates a runtime-only server identifier like "srv_a1b2c3d4".
func NewServerID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "srv_" + hex.EncodeToString(b[:])
}

// NewTunnelID generates a runtime-only tunnel identifier like "tun_a1b2c3d4".
func NewTunnelID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "tun_" + hex.EncodeToString(b[:])
}

// NewJWTSecret generates a cryptographically random 256-bit hex JWT signing secret.
func NewJWTSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate jwt secret: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// ValidPort reports whether port is in the valid TCP range 1..65535.
func ValidPort(port int) bool { return port > 0 && port <= 65535 }

// ParseServerURL parses and validates a tcp://, tls://, ws://, or wss:// address.
func ParseServerURL(raw string) (transport.Endpoint, error) {
	return transport.ParseEndpoint(raw)
}

// ParseTCPURL parses and validates a "tcp://host:port" address (kept for compatibility).
func ParseTCPURL(raw string) (string, int, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", 0, fmt.Errorf("invalid address %q: %w", raw, err)
	}
	if u.Scheme != "tcp" {
		return "", 0, fmt.Errorf("only tcp scheme is supported, got %q", raw)
	}
	host, portText := u.Hostname(), u.Port()
	if host == "" || portText == "" {
		return "", 0, fmt.Errorf("invalid address (need host and port): %q", raw)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || !ValidPort(port) {
		return "", 0, fmt.Errorf("invalid port in address: %q", raw)
	}
	return host, port, nil
}

// NormalizeClientTLS trims fields and returns nil when no overrides are set.
func NormalizeClientTLS(c *ClientTLS) *ClientTLS {
	if c == nil {
		return nil
	}
	sn := strings.TrimSpace(c.ServerName)
	if sn == "" && !c.Insecure {
		return nil
	}
	return &ClientTLS{
		ServerName: sn,
		Insecure:   c.Insecure,
	}
}

// LoadServer reads and validates a server JSON config file.
// If web UI is enabled and web.jwtSecret is empty, a random secret is generated
// and atomically written back to the config file so browser sessions survive restarts.
func LoadServer(path string) (*Server, error) {
	var raw rawServer
	if err := readJSON(path, &raw); err != nil {
		return nil, err
	}
	if raw.Listen == "" {
		return nil, errors.New("server config: 'listen' is required")
	}
	if raw.PSK == "" {
		return nil, errors.New("server config: 'psk' is required")
	}
	ep, err := ParseServerURL(raw.Listen)
	if err != nil {
		return nil, fmt.Errorf("server config: %w", err)
	}
	if ep.NeedsTLS() {
		if raw.TLS == nil || strings.TrimSpace(raw.TLS.CertFile) == "" || strings.TrimSpace(raw.TLS.KeyFile) == "" {
			return nil, errors.New("server config: 'tls.certFile' and 'tls.keyFile' are required for tls:// and wss://")
		}
	}
	if err := validateWeb(raw.Web); err != nil {
		return nil, fmt.Errorf("server config: %w", err)
	}
	generated, err := ensureWebJWTSecret(raw.Web)
	if err != nil {
		return nil, fmt.Errorf("server config: %w", err)
	}
	if generated {
		if err := writeJSONAtomic(path, raw); err != nil {
			return nil, fmt.Errorf("server config: persist jwtSecret: %w", err)
		}
	}
	return &Server{
		Path:     path,
		Listen:   ep.Raw,
		PSK:      raw.PSK,
		TLS:      raw.TLS,
		Web:      raw.Web,
		Endpoint: ep,
		Host:     ep.Host,
		Port:     ep.Port,
	}, nil
}

// LoadClient reads and validates a client JSON config file.
// Supports both the multi-server "servers" format and legacy single-server
// ("server" + "psk" + "tunnels") files. If web UI is enabled and web.jwtSecret
// is empty, a random secret is generated and atomically written back to disk.
func LoadClient(path string) (*Client, error) {
	var raw rawClient
	if err := readJSON(path, &raw); err != nil {
		return nil, err
	}
	if err := validateWeb(raw.Web); err != nil {
		return nil, fmt.Errorf("client config: %w", err)
	}

	rawServers := raw.Servers
	if len(rawServers) == 0 && (raw.Server != "" || raw.PSK != "" || len(raw.Tunnels) > 0) {
		en := true
		rawServers = []rawClientServer{{
			Server:  raw.Server,
			PSK:     raw.PSK,
			TLS:     raw.TLS,
			Enabled: &en,
			Tunnels: raw.Tunnels,
		}}
	}

	servers := make([]ClientServer, 0, len(rawServers))
	for si, rs := range rawServers {
		serverAddr := strings.TrimSpace(rs.Server)
		if serverAddr == "" {
			return nil, fmt.Errorf("client config: server #%d 'server' is required", si+1)
		}
		if rs.PSK == "" {
			return nil, fmt.Errorf("client config: server #%d 'psk' is required", si+1)
		}
		ep, err := ParseServerURL(serverAddr)
		if err != nil {
			return nil, fmt.Errorf("client config: server #%d: %w", si+1, err)
		}
		enabled := true
		if rs.Enabled != nil {
			enabled = *rs.Enabled
		}

		tunnels := make([]protocol.TunnelSpec, 0, len(rs.Tunnels))
		for ti, rt := range rs.Tunnels {
			t := protocol.TunnelSpec{
				ID:         NewTunnelID(),
				LocalIP:    strings.TrimSpace(rt.LocalIP),
				LocalPort:  rt.LocalPort,
				RemoteIP:   strings.TrimSpace(rt.RemoteIP),
				RemotePort: rt.RemotePort,
				Enabled:    true,
			}
			if rt.Enabled != nil {
				t.Enabled = *rt.Enabled
			}
			if t.LocalIP == "" {
				t.LocalIP = "127.0.0.1"
			}
			if t.RemoteIP == "" {
				t.RemoteIP = "0.0.0.0"
			}
			if !ValidPort(t.LocalPort) || !ValidPort(t.RemotePort) {
				return nil, fmt.Errorf("client config: server #%d tunnel #%d has an invalid port", si+1, ti+1)
			}
			tunnels = append(tunnels, t)
		}

		servers = append(servers, ClientServer{
			ID:         NewServerID(),
			Server:     ep.Raw,
			PSK:        rs.PSK,
			TLS:        NormalizeClientTLS(rs.TLS),
			Enabled:    enabled,
			Tunnels:    tunnels,
			Endpoint:   ep,
			ServerHost: ep.Host,
			ServerPort: ep.Port,
		})
	}

	cfg := &Client{
		Path:    path,
		Web:     raw.Web,
		Servers: servers,
	}

	generated, err := ensureWebJWTSecret(cfg.Web)
	if err != nil {
		return nil, fmt.Errorf("client config: %w", err)
	}
	if generated {
		if err := SaveClient(*cfg, cfg.Servers); err != nil {
			return nil, fmt.Errorf("client config: persist jwtSecret: %w", err)
		}
	}

	return cfg, nil
}

// SaveClient atomically updates the client's JSON file on disk using the
// multi-server "servers" format (without persisting runtime IDs).
func SaveClient(cfg Client, servers []ClientServer) error {
	if cfg.Path == "" {
		return nil
	}
	rawServers := make([]rawClientServer, 0, len(servers))
	for _, s := range servers {
		srvEn := s.Enabled
		rawTunnels := make([]rawTunnel, 0, len(s.Tunnels))
		for _, t := range s.Tunnels {
			tunEn := t.Enabled
			rawTunnels = append(rawTunnels, rawTunnel{
				LocalIP:    t.LocalIP,
				LocalPort:  t.LocalPort,
				RemoteIP:   t.RemoteIP,
				RemotePort: t.RemotePort,
				Enabled:    &tunEn,
			})
		}
		rawServers = append(rawServers, rawClientServer{
			Server:  s.Server,
			PSK:     s.PSK,
			TLS:     NormalizeClientTLS(s.TLS),
			Enabled: &srvEn,
			Tunnels: rawTunnels,
		})
	}
	out := struct {
		Web     *Web              `json:"web,omitempty"`
		Servers []rawClientServer `json:"servers"`
	}{
		Web:     cfg.Web,
		Servers: rawServers,
	}
	return writeJSONAtomic(cfg.Path, out)
}

func ensureWebJWTSecret(w *Web) (bool, error) {
	if w == nil || strings.TrimSpace(w.Listen) == "" {
		return false, nil
	}
	w.JWTSecret = strings.TrimSpace(w.JWTSecret)
	if w.JWTSecret != "" {
		return false, nil
	}
	secret, err := NewJWTSecret()
	if err != nil {
		return false, err
	}
	w.JWTSecret = secret
	return true, nil
}

func writeJSONAtomic(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	data = append(data, '\n')

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace config: %w", err)
	}
	return nil
}

func validateWeb(w *Web) error {
	if w == nil || strings.TrimSpace(w.Listen) == "" {
		return nil
	}
	host, portStr, err := net.SplitHostPort(w.Listen)
	if err != nil {
		return fmt.Errorf("web.listen %q invalid: %w", w.Listen, err)
	}
	_ = host
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return fmt.Errorf("web.listen %q has invalid port", w.Listen)
	}
	if strings.TrimSpace(w.Username) == "" || w.Password == "" {
		return errors.New("web.username and web.password are required when web.listen is set")
	}
	return nil
}

func readJSON(path string, out any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("config file not found: %s", path)
		}
		return fmt.Errorf("read config %s: %w", path, err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("invalid json in %s: %w", path, err)
	}
	return nil
}
