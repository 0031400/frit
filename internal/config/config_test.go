package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadServerAutoPersistsJWTSecret(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.json")

	initial := `{
  "listen": "tcp://0.0.0.0:40000",
  "psk": "secret",
  "web": {
    "listen": "127.0.0.1:40001",
    "username": "admin",
    "password": "change-me"
  }
}
`
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatalf("write initial server.json: %v", err)
	}

	cfg1, err := LoadServer(path)
	if err != nil {
		t.Fatalf("LoadServer #1: %v", err)
	}
	if len(cfg1.Web.JWTSecret) != 64 {
		t.Fatalf("expected 64-char hex jwtSecret, got %q", cfg1.Web.JWTSecret)
	}

	var onDisk map[string]any
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read persisted server.json: %v", err)
	}
	if err := json.Unmarshal(rawBytes, &onDisk); err != nil {
		t.Fatalf("unmarshal persisted server.json: %v", err)
	}
	webMap, _ := onDisk["web"].(map[string]any)
	if got, _ := webMap["jwtSecret"].(string); got != cfg1.Web.JWTSecret {
		t.Fatalf("disk jwtSecret mismatch: got %q, want %q", got, cfg1.Web.JWTSecret)
	}

	cfg2, err := LoadServer(path)
	if err != nil {
		t.Fatalf("LoadServer #2: %v", err)
	}
	if cfg2.Web.JWTSecret != cfg1.Web.JWTSecret {
		t.Fatalf("jwtSecret changed across reload: %q vs %q", cfg1.Web.JWTSecret, cfg2.Web.JWTSecret)
	}
}

func TestLoadClientMultiServerAndJWTSecret(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "client.json")

	initial := `{
  "web": {
    "listen": "127.0.0.1:40002",
    "username": "admin",
    "password": "change-me"
  },
  "servers": [
    {
      "server": "tcp://127.0.0.1:40000",
      "psk": "secret-a",
      "enabled": true,
      "tunnels": [
        {
          "localIP": "127.0.0.1",
          "localPort": 8080,
          "remoteIP": "0.0.0.0",
          "remotePort": 9090,
          "enabled": true
        }
      ]
    },
    {
      "server": "tcp://127.0.0.1:40010",
      "psk": "secret-b",
      "enabled": false,
      "tunnels": []
    }
  ]
}
`
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatalf("write initial client.json: %v", err)
	}

	cfg1, err := LoadClient(path)
	if err != nil {
		t.Fatalf("LoadClient #1: %v", err)
	}
	if len(cfg1.Web.JWTSecret) != 64 {
		t.Fatalf("expected 64-char hex jwtSecret, got %q", cfg1.Web.JWTSecret)
	}
	if len(cfg1.Servers) != 2 {
		t.Fatalf("expected 2 servers, got %d", len(cfg1.Servers))
	}
	if !cfg1.Servers[0].Enabled || cfg1.Servers[1].Enabled {
		t.Fatalf("unexpected enabled flags: %+v", cfg1.Servers)
	}

	cfg2, err := LoadClient(path)
	if err != nil {
		t.Fatalf("LoadClient #2: %v", err)
	}
	if cfg2.Web.JWTSecret != cfg1.Web.JWTSecret {
		t.Fatalf("jwtSecret changed across reload: %q vs %q", cfg1.Web.JWTSecret, cfg2.Web.JWTSecret)
	}
}

func TestLoadClientLegacySingleServerFallback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.json")

	legacy := `{
  "server": "tcp://127.0.0.1:40000",
  "psk": "legacy-secret",
  "tunnels": [
    {
      "localIP": "127.0.0.1",
      "localPort": 8000,
      "remoteIP": "0.0.0.0",
      "remotePort": 8080,
      "enabled": true
    }
  ]
}
`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatalf("write legacy.json: %v", err)
	}

	cfg, err := LoadClient(path)
	if err != nil {
		t.Fatalf("LoadClient legacy: %v", err)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].Server != "tcp://127.0.0.1:40000" || len(cfg.Servers[0].Tunnels) != 1 {
		t.Fatalf("unexpected migrated config: %+v", cfg.Servers)
	}
}

func TestLoadServerPreservesExplicitJWTSecret(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.json")

	initial := `{
  "listen": "tcp://0.0.0.0:40000",
  "psk": "secret",
  "web": {
    "listen": "127.0.0.1:40001",
    "username": "admin",
    "password": "change-me",
    "jwtSecret": "my-fixed-jwt-secret"
  }
}
`
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatalf("write server.json: %v", err)
	}

	cfg, err := LoadServer(path)
	if err != nil {
		t.Fatalf("LoadServer: %v", err)
	}
	if cfg.Web.JWTSecret != "my-fixed-jwt-secret" {
		t.Fatalf("expected preserved jwtSecret, got %q", cfg.Web.JWTSecret)
	}
}

func TestValidateWebRandomPort(t *testing.T) {
	if err := validateWeb(&Web{Listen: "127.0.0.1:0", Username: "admin", Password: "pw"}); err != nil {
		t.Fatalf("expected 127.0.0.1:0 to be valid, got %v", err)
	}
	if err := validateWeb(&Web{Listen: ":0", Username: "admin", Password: "pw"}); err != nil {
		t.Fatalf("expected :0 to be valid, got %v", err)
	}
	if err := validateWeb(&Web{Listen: "127.0.0.1:-1", Username: "admin", Password: "pw"}); err == nil {
		t.Fatal("expected negative port to fail")
	}
	if err := validateWeb(&Web{Listen: "127.0.0.1:65536", Username: "admin", Password: "pw"}); err == nil {
		t.Fatal("expected port > 65535 to fail")
	}
}
