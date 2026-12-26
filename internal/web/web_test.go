package web

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"frit-new/internal/config"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestWebRandomPortLogsActualAddr(t *testing.T) {
	var buf syncBuffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	srv := NewForServer(config.Web{
		Listen:    "127.0.0.1:0",
		Username:  "admin",
		Password:  "pass",
		JWTSecret: "test-secret",
	}, nil, logger)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.Run(ctx)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(buf.String(), "web ui listening") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run returned error: %v", err)
	}

	logged := buf.String()
	if !strings.Contains(logged, "addr=http://127.0.0.1:") {
		t.Fatalf("expected actual bound address in log, got: %s", logged)
	}
	if strings.Contains(logged, "addr=http://127.0.0.1:0") {
		t.Fatalf("expected resolved non-zero port in log, got: %s", logged)
	}
}

func TestJWTSignVerify(t *testing.T) {
	signer := newJWTSigner("test-secret")
	now := time.Now().Truncate(time.Second)

	tok, _, err := signer.sign("admin", "client", now)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	claims, err := signer.verify(tok, "client", now.Add(time.Hour))
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if claims.Sub != "admin" || claims.Mode != "client" {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	// Mode mismatch must fail.
	if _, err := signer.verify(tok, "server", now.Add(time.Hour)); err == nil {
		t.Fatal("expected mode mismatch to fail")
	}

	// Expired token must fail.
	if _, err := signer.verify(tok, "client", now.Add(tokenTTL+time.Second)); err == nil {
		t.Fatal("expected expired token to fail")
	}

	// Wrong secret must fail.
	other := newJWTSigner("different-secret")
	if _, err := other.verify(tok, "client", now.Add(time.Hour)); err == nil {
		t.Fatal("expected wrong secret to fail")
	}
}
