// Package secure implements frit-new's authenticated 1-RTT handshake and
// per-connection AES-256-GCM AEAD stream cipher using only the Go standard library.
//
// Handshake (mutual PSK authentication + per-connection key derivation):
//
//	Client -> Server: [version: 1B = 0x01][clientNonce: 32B][clientTag: 32B]
//	                  clientTag = HMAC-SHA256(psk, "frit-v2-c2s" || clientNonce)
//	Server -> Client: [version: 1B = 0x01][serverNonce: 32B][serverTag: 32B]
//	                  serverTag = HMAC-SHA256(psk, "frit-v2-s2c" || clientNonce || serverNonce)
//
// Both ends then derive independent directional AES-256-GCM keys and 4-byte
// nonce prefixes via HKDF-SHA256(ikm=psk, salt=clientNonce||serverNonce).
// Each encrypted frame uses a strictly monotonic 64-bit counter in its 12-byte
// GCM nonce ([4B prefix][8B counter]), preventing replay and reordering.
package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	ProtocolVersion byte = 0x01
	nonceSize            = 32
	tagSize              = 32
	handshakeMsgLen      = 1 + nonceSize + tagSize // 65 bytes
	keySize              = 32                      // AES-256
	noncePrefixSize      = 4                       // 4B prefix + 8B counter = 12B GCM nonce
	gcmNonceSize         = 12
)

var (
	ErrVersionMismatch = errors.New("secure: unsupported protocol version")
	ErrAuthFailed      = errors.New("secure: authentication failed")
	ErrCounterOverflow = errors.New("secure: frame counter overflow")
)

// Direction holds one directional AES-256-GCM cipher and monotonic frame counter.
type Direction struct {
	aead   cipher.AEAD
	prefix [noncePrefixSize]byte
	seq    uint64
	nonce  [gcmNonceSize]byte
}

func newDirection(key, prefix []byte) (*Direction, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	d := &Direction{aead: aead}
	copy(d.prefix[:], prefix)
	copy(d.nonce[:noncePrefixSize], prefix)
	return d, nil
}

// Overhead returns the AEAD tag length in bytes (16 for AES-GCM).
func (d *Direction) Overhead() int { return d.aead.Overhead() }

// Seal appends the encrypted and authenticated ciphertext of plaintext to dst.
func (d *Direction) Seal(dst, plaintext []byte) ([]byte, error) {
	if d.seq == ^uint64(0) {
		return nil, ErrCounterOverflow
	}
	binary.BigEndian.PutUint64(d.nonce[noncePrefixSize:], d.seq)
	d.seq++
	return d.aead.Seal(dst, d.nonce[:], plaintext, nil), nil
}

// Open decrypts and authenticates ciphertext, appending plaintext to dst.
func (d *Direction) Open(dst, ciphertext []byte) ([]byte, error) {
	if d.seq == ^uint64(0) {
		return nil, ErrCounterOverflow
	}
	binary.BigEndian.PutUint64(d.nonce[noncePrefixSize:], d.seq)
	d.seq++
	plain, err := d.aead.Open(dst, d.nonce[:], ciphertext, nil)
	if err != nil {
		return nil, fmt.Errorf("secure: decrypt failed: %w", err)
	}
	return plain, nil
}

// Session holds the bidirectional ciphers derived from one handshake.
type Session struct {
	Read  *Direction
	Write *Direction
}

// HandshakeClient runs the client side of the 1-RTT mutual PSK handshake.
func HandshakeClient(rw io.ReadWriter, psk string) (*Session, error) {
	var clientNonce [nonceSize]byte
	if _, err := io.ReadFull(rand.Reader, clientNonce[:]); err != nil {
		return nil, fmt.Errorf("secure: rand: %w", err)
	}

	var out [handshakeMsgLen]byte
	out[0] = ProtocolVersion
	copy(out[1:1+nonceSize], clientNonce[:])
	copy(out[1+nonceSize:], computeTag(psk, "frit-v2-c2s", clientNonce[:], nil))

	if _, err := rw.Write(out[:]); err != nil {
		return nil, fmt.Errorf("secure: write client hello: %w", err)
	}

	var in [handshakeMsgLen]byte
	if _, err := io.ReadFull(rw, in[:]); err != nil {
		return nil, fmt.Errorf("secure: read server hello: %w", err)
	}
	if in[0] != ProtocolVersion {
		return nil, ErrVersionMismatch
	}
	serverNonce := in[1 : 1+nonceSize]
	serverTag := in[1+nonceSize:]
	expected := computeTag(psk, "frit-v2-s2c", clientNonce[:], serverNonce)
	if !hmac.Equal(serverTag, expected) {
		return nil, ErrAuthFailed
	}

	return deriveSession(psk, clientNonce[:], serverNonce, true)
}

// HandshakeServer runs the server side of the 1-RTT mutual PSK handshake.
func HandshakeServer(rw io.ReadWriter, psk string) (*Session, error) {
	var in [handshakeMsgLen]byte
	if _, err := io.ReadFull(rw, in[:]); err != nil {
		return nil, fmt.Errorf("secure: read client hello: %w", err)
	}
	if in[0] != ProtocolVersion {
		return nil, ErrVersionMismatch
	}
	clientNonce := in[1 : 1+nonceSize]
	clientTag := in[1+nonceSize:]
	expected := computeTag(psk, "frit-v2-c2s", clientNonce, nil)
	if !hmac.Equal(clientTag, expected) {
		return nil, ErrAuthFailed
	}

	var serverNonce [nonceSize]byte
	if _, err := io.ReadFull(rand.Reader, serverNonce[:]); err != nil {
		return nil, fmt.Errorf("secure: rand: %w", err)
	}

	var out [handshakeMsgLen]byte
	out[0] = ProtocolVersion
	copy(out[1:1+nonceSize], serverNonce[:])
	copy(out[1+nonceSize:], computeTag(psk, "frit-v2-s2c", clientNonce, serverNonce[:]))

	if _, err := rw.Write(out[:]); err != nil {
		return nil, fmt.Errorf("secure: write server hello: %w", err)
	}

	return deriveSession(psk, clientNonce, serverNonce[:], false)
}

func computeTag(psk, label string, a, b []byte) []byte {
	mac := hmac.New(sha256.New, []byte(psk))
	mac.Write([]byte(label))
	mac.Write(a)
	if len(b) > 0 {
		mac.Write(b)
	}
	return mac.Sum(nil)
}

func deriveSession(psk string, clientNonce, serverNonce []byte, isClient bool) (*Session, error) {
	salt := make([]byte, len(clientNonce)+len(serverNonce))
	copy(salt, clientNonce)
	copy(salt[len(clientNonce):], serverNonce)

	materialLen := 2 * (keySize + noncePrefixSize)
	mat, err := hkdf.Key(sha256.New, []byte(psk), salt, "frit-v2-session-keys", materialLen)
	if err != nil {
		return nil, fmt.Errorf("secure: hkdf: %w", err)
	}

	c2sKey := mat[0:keySize]
	c2sPrefix := mat[keySize : keySize+noncePrefixSize]
	s2cKey := mat[keySize+noncePrefixSize : 2*keySize+noncePrefixSize]
	s2cPrefix := mat[2*keySize+noncePrefixSize : materialLen]

	c2s, err := newDirection(c2sKey, c2sPrefix)
	if err != nil {
		return nil, err
	}
	s2c, err := newDirection(s2cKey, s2cPrefix)
	if err != nil {
		return nil, err
	}

	if isClient {
		return &Session{Write: c2s, Read: s2c}, nil
	}
	return &Session{Write: s2c, Read: c2s}, nil
}
