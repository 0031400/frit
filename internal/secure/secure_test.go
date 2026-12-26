package secure

import (
	"bytes"
	"errors"
	"net"
	"testing"
)

func TestHandshakeAndAEAD(t *testing.T) {
	cConn, sConn := net.Pipe()
	defer cConn.Close()
	defer sConn.Close()

	var (
		cSess, sSess *Session
		cErr, sErr   error
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		sSess, sErr = HandshakeServer(sConn, "top-secret-psk")
	}()
	cSess, cErr = HandshakeClient(cConn, "top-secret-psk")
	<-done

	if cErr != nil || sErr != nil {
		t.Fatalf("handshake failed: client=%v server=%v", cErr, sErr)
	}

	msg := []byte("hello aes-256-gcm")
	ct, err := cSess.Write.Seal(nil, msg)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	pt, err := sSess.Read.Open(nil, ct)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if !bytes.Equal(pt, msg) {
		t.Fatalf("got %q, want %q", pt, msg)
	}

	// Replaying the same ciphertext must fail because the read counter advanced.
	if _, err := sSess.Read.Open(nil, ct); err == nil {
		t.Fatal("expected replay to fail")
	}

	// Tampering with ciphertext must fail.
	ct2, _ := sSess.Write.Seal(nil, []byte("server reply"))
	ct2[0] ^= 0xff
	if _, err := cSess.Read.Open(nil, ct2); err == nil {
		t.Fatal("expected tampered ciphertext to fail")
	}
}

func TestHandshakeWrongPSK(t *testing.T) {
	cConn, sConn := net.Pipe()
	defer cConn.Close()
	defer sConn.Close()

	sErrCh := make(chan error, 1)
	go func() {
		_, err := HandshakeServer(sConn, "correct-psk")
		_ = sConn.Close()
		sErrCh <- err
	}()
	_, cErr := HandshakeClient(cConn, "wrong-psk")
	sErr := <-sErrCh

	if !errors.Is(sErr, ErrAuthFailed) {
		t.Fatalf("server err = %v, want ErrAuthFailed", sErr)
	}
	if cErr == nil {
		t.Fatal("expected client handshake error")
	}
}
