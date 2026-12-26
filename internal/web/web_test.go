package web

import (
	"testing"
	"time"
)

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
