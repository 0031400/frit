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

	// Verify it was written back to disk.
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

	// Reloading must keep the exact same secret.
	cfg2, err := LoadServer(path)
	if err != nil {
		t.Fatalf("LoadServer #2: %v", err)
	}
	if cfg2.Web.JWTSecret != cfg1.Web.JWTSecret {
		t.Fatalf("jwtSecret changed across reload: %q vs %q", cfg1.Web.JWTSecret, cfg2.Web.JWTSecret)
	}
}

func TestLoadClientAutoPersistsJWTSecret(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "client.json")

	initial := `{
  "server": "tcp://127.0.0.1:40000",
  "psk": "secret",
  "web": {
    "listen": "127.0.0.1:40002",
    "username": "admin",
    "password": "change-me"
  },
  "tunnels": [
    {
      "localIP": "127.0.0.1",
      "localPort": 8080,
      "remoteIP": "0.0.0.0",
      "remotePort": 9090,
      "enabled": true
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

	cfg2, err := LoadClient(path)
	if err != nil {
		t.Fatalf("LoadClient #2: %v", err)
	}
	if cfg2.Web.JWTSecret != cfg1.Web.JWTSecret {
		t.Fatalf("jwtSecret changed across reload: %q vs %q", cfg1.Web.JWTSecret, cfg2.Web.JWTSecret)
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
