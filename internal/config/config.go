// Package config loads, validates, and atomically persists frit-new server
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

	"frit-new/internal/protocol"
)

// Web configures the embedded HTTP API & React UI server with JWT authentication.
type Web struct {
	Listen    string `json:"listen"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	JWTSecret string `json:"jwtSecret,omitempty"`
}

// Server is the validated configuration of a server instance.
type Server struct {
	Path   string // source JSON file path for atomic persistence
	Listen string
	PSK    string
	Debug  bool
	Web    *Web

	Host string
	Port int
}

// Client is the validated configuration of a client instance.
type Client struct {
	Path    string // source JSON file path for atomic persistence
	Server  string
	PSK     string
	Debug   bool
	Web     *Web
	Tunnels []protocol.TunnelSpec

	ServerHost string
	ServerPort int
}

type rawServer struct {
	Listen string `json:"listen"`
	PSK    string `json:"psk"`
	Debug  bool   `json:"debug"`
	Web    *Web   `json:"web,omitempty"`
}

type rawTunnel struct {
	LocalIP    string `json:"localIP"`
	LocalPort  int    `json:"localPort"`
	RemoteIP   string `json:"remoteIP"`
	RemotePort int    `json:"remotePort"`
	Enabled    *bool  `json:"enabled,omitempty"`
}

type rawClient struct {
	Server  string      `json:"server"`
	PSK     string      `json:"psk"`
	Debug   bool        `json:"debug"`
	Web     *Web        `json:"web,omitempty"`
	Tunnels []rawTunnel `json:"tunnels"`
}

// NewTunnelID generates a random tunnel identifier like "tun_a1b2c3d4".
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
	host, port, err := parseTCPURL(raw.Listen)
	if err != nil {
		return nil, fmt.Errorf("server config: %w", err)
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
		Path:   path,
		Listen: raw.Listen,
		PSK:    raw.PSK,
		Debug:  raw.Debug,
		Web:    raw.Web,
		Host:   host,
		Port:   port,
	}, nil
}

// LoadClient reads and validates a client JSON config file.
// If web UI is enabled and web.jwtSecret is empty, a random secret is generated
// and atomically written back to the config file so browser sessions survive restarts.
func LoadClient(path string) (*Client, error) {
	var raw rawClient
	if err := readJSON(path, &raw); err != nil {
		return nil, err
	}
	if raw.Server == "" {
		return nil, errors.New("client config: 'server' is required")
	}
	if raw.PSK == "" {
		return nil, errors.New("client config: 'psk' is required")
	}
	host, port, err := parseTCPURL(raw.Server)
	if err != nil {
		return nil, fmt.Errorf("client config: %w", err)
	}
	if err := validateWeb(raw.Web); err != nil {
		return nil, fmt.Errorf("client config: %w", err)
	}

	tunnels := make([]protocol.TunnelSpec, 0, len(raw.Tunnels))
	for i, rt := range raw.Tunnels {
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
			return nil, fmt.Errorf("client config: tunnel #%d has an invalid port", i+1)
		}
		tunnels = append(tunnels, t)
	}

	generated, err := ensureWebJWTSecret(raw.Web)
	if err != nil {
		return nil, fmt.Errorf("client config: %w", err)
	}
	if generated {
		if err := writeJSONAtomic(path, raw); err != nil {
			return nil, fmt.Errorf("client config: persist jwtSecret: %w", err)
		}
	}

	return &Client{
		Path:       path,
		Server:     raw.Server,
		PSK:        raw.PSK,
		Debug:      raw.Debug,
		Web:        raw.Web,
		Tunnels:    tunnels,
		ServerHost: host,
		ServerPort: port,
	}, nil
}

// SaveClientTunnels atomically updates the client's JSON file on disk.
func SaveClientTunnels(cfg Client, tunnels []protocol.TunnelSpec) error {
	if cfg.Path == "" {
		return nil
	}
	rawTunnels := make([]rawTunnel, 0, len(tunnels))
	for _, t := range tunnels {
		en := t.Enabled
		rawTunnels = append(rawTunnels, rawTunnel{
			LocalIP:    t.LocalIP,
			LocalPort:  t.LocalPort,
			RemoteIP:   t.RemoteIP,
			RemotePort: t.RemotePort,
			Enabled:    &en,
		})
	}
	out := rawClient{
		Server:  cfg.Server,
		PSK:     cfg.PSK,
		Debug:   cfg.Debug,
		Web:     cfg.Web,
		Tunnels: rawTunnels,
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

func parseTCPURL(raw string) (string, int, error) {
	u, err := url.Parse(raw)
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
