package transport_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"frit/internal/client"
	"frit/internal/config"
	"frit/internal/protocol"
	"frit/internal/server"
	"frit/internal/transport"
)

func TestParseEndpoint(t *testing.T) {
	cases := []struct {
		raw      string
		scheme   string
		host     string
		port     int
		path     string
		wantFail bool
	}{
		{"tcp://127.0.0.1:40000", "tcp", "127.0.0.1", 40000, "", false},
		{"tls://example.com", "tls", "example.com", 443, "", false},
		{"tls://example.com:8443", "tls", "example.com", 8443, "", false},
		{"ws://example.com", "ws", "example.com", 80, "/", false},
		{"ws://127.0.0.1:40000/frit", "ws", "127.0.0.1", 40000, "/frit", false},
		{"wss://tunnel.example.com/ws/frit", "wss", "tunnel.example.com", 443, "/ws/frit", false},
		{"tcp://127.0.0.1", "", "", 0, "", true},
		{"http://127.0.0.1:80", "", "", 0, "", true},
	}
	for _, tc := range cases {
		ep, err := transport.ParseEndpoint(tc.raw)
		if tc.wantFail {
			if err == nil {
				t.Fatalf("ParseEndpoint(%q) expected error, got %+v", tc.raw, ep)
			}
			continue
		}
		if err != nil {
			t.Fatalf("ParseEndpoint(%q) unexpected error: %v", tc.raw, err)
		}
		if ep.Scheme != tc.scheme || ep.Host != tc.host || ep.Port != tc.port || ep.Path != tc.path {
			t.Fatalf("ParseEndpoint(%q) = %+v, want scheme=%s host=%s port=%d path=%s",
				tc.raw, ep, tc.scheme, tc.host, tc.port, tc.path)
		}
	}
}

func generateSelfSignedCert(t *testing.T) (string, string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost", "frit.test"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	dir := t.TempDir()
	certFile := filepath.Join(dir, "cert.pem")
	keyFile := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func startEchoServer(t *testing.T) (int, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, func() { _ = ln.Close() }
}

func TestTransportsEndToEnd(t *testing.T) {
	certFile, keyFile := generateSelfSignedCert(t)
	echoPort, stopEcho := startEchoServer(t)
	defer stopEcho()

	cases := []struct {
		name      string
		makeURL   func(port int) string
		serverTLS *config.ServerTLS
		clientTLS *config.ClientTLS
	}{
		{
			name:      "tls",
			makeURL:   func(p int) string { return fmt.Sprintf("tls://127.0.0.1:%d", p) },
			serverTLS: &config.ServerTLS{CertFile: certFile, KeyFile: keyFile},
			clientTLS: &config.ClientTLS{ServerName: "frit.test", Insecure: true},
		},
		{
			name:    "ws",
			makeURL: func(p int) string { return fmt.Sprintf("ws://127.0.0.1:%d/frit-tunnel", p) },
		},
		{
			name:      "wss",
			makeURL:   func(p int) string { return fmt.Sprintf("wss://127.0.0.1:%d/frit-ws", p) },
			serverTLS: &config.ServerTLS{CertFile: certFile, KeyFile: keyFile},
			clientTLS: &config.ClientTLS{ServerName: "frit.test", Insecure: true},
		},
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srvPort := freePort(t)
			remotePort := freePort(t)
			rawURL := tc.makeURL(srvPort)
			ep, err := config.ParseServerURL(rawURL)
			if err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			srv := server.New(config.Server{
				Listen:   rawURL,
				PSK:      "test-secret-" + tc.name,
				TLS:      tc.serverTLS,
				Endpoint: ep,
				Host:     ep.Host,
				Port:     ep.Port,
			}, logger)
			srvDone := make(chan error, 1)
			go func() { srvDone <- srv.Run(ctx) }()

			cli := client.New(config.Client{
				Servers: []config.ClientServer{{
					ID:         config.NewServerID(),
					Server:     rawURL,
					PSK:        "test-secret-" + tc.name,
					TLS:        tc.clientTLS,
					Enabled:    true,
					Endpoint:   ep,
					ServerHost: ep.Host,
					ServerPort: ep.Port,
					Tunnels: []protocol.TunnelSpec{{
						ID:         config.NewTunnelID(),
						LocalIP:    "127.0.0.1",
						LocalPort:  echoPort,
						RemoteIP:   "127.0.0.1",
						RemotePort: remotePort,
						Enabled:    true,
					}},
				}},
			}, logger)
			cliDone := make(chan error, 1)
			go func() { cliDone <- cli.Run(ctx) }()

			// Wait until tunnel is listening
			deadline := time.Now().Add(8 * time.Second)
			ready := false
			for time.Now().Before(deadline) {
				snap := cli.Snapshot()
				if len(snap.Servers) == 1 && snap.Servers[0].State == "connected" &&
					len(snap.Servers[0].Tunnels) == 1 && snap.Servers[0].Tunnels[0].Status == "listening" {
					ready = true
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			if !ready {
				t.Fatalf("client did not become ready for %s: %+v", tc.name, cli.Snapshot())
			}

			// Send payload + half-close through forwarded port
			conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", remotePort), 3*time.Second)
			if err != nil {
				t.Fatalf("dial remote port: %v", err)
			}
			msg := "hello over " + tc.name + " transport!"
			if _, err := io.WriteString(conn, msg); err != nil {
				t.Fatalf("write: %v", err)
			}
			_ = conn.(*net.TCPConn).CloseWrite()
			got, err := io.ReadAll(conn)
			_ = conn.Close()
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if string(got) != msg {
				t.Fatalf("echo mismatch: got %q, want %q", string(got), msg)
			}

			cancel()
			<-cliDone
			<-srvDone
		})
	}
}
