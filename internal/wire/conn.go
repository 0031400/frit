// Package wire turns a net.Conn into an authenticated, AES-256-GCM framed
// frit-new connection with reused read/write buffers.
//
//	wire frame : [4-byte big-endian ciphertext length][AEAD ciphertext]
//	plaintext  : [1-byte frameType][payload]
package wire

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"frit-new/internal/protocol"
	"frit-new/internal/secure"
)

const (
	// maxCipherFrameLen bounds the 4-byte length prefix: 1B type + MaxPayloadSize + 16B GCM tag.
	maxCipherFrameLen = 1 + protocol.MaxPayloadSize + 16
)

// Conn reads and writes encrypted frit-new frames.
// Reads must come from a single goroutine; writes may be concurrent.
type Conn struct {
	netConn net.Conn
	reader  *bufio.Reader
	sess    *secure.Session

	// Single-reader scratch buffers (reused across frames).
	readCipher []byte
	readPlain  []byte

	// Serialized writer scratch buffers (reused across frames).
	writeMu    sync.Mutex
	writePlain []byte
	writeWire  []byte
}

// New wraps an already-handshaked net.Conn.
func New(c net.Conn, sess *secure.Session) *Conn {
	return &Conn{
		netConn: c,
		reader:  bufio.NewReaderSize(c, 32*1024),
		sess:    sess,
	}
}

// HandshakeClient performs the client handshake and returns a framed Conn.
func HandshakeClient(c net.Conn, psk string, timeout time.Duration) (*Conn, error) {
	if timeout > 0 {
		_ = c.SetDeadline(time.Now().Add(timeout))
		defer func() { _ = c.SetDeadline(time.Time{}) }()
	}
	sess, err := secure.HandshakeClient(c, psk)
	if err != nil {
		return nil, err
	}
	return New(c, sess), nil
}

// HandshakeServer performs the server handshake and returns a framed Conn.
func HandshakeServer(c net.Conn, psk string, timeout time.Duration) (*Conn, error) {
	if timeout > 0 {
		_ = c.SetDeadline(time.Now().Add(timeout))
		defer func() { _ = c.SetDeadline(time.Time{}) }()
	}
	sess, err := secure.HandshakeServer(c, psk)
	if err != nil {
		return nil, err
	}
	return New(c, sess), nil
}

func (c *Conn) Net() net.Conn        { return c.netConn }
func (c *Conn) RemoteAddr() net.Addr { return c.netConn.RemoteAddr() }
func (c *Conn) Close() error         { return c.netConn.Close() }

func (c *Conn) SetReadDeadline(t time.Time) error { return c.netConn.SetReadDeadline(t) }
func (c *Conn) SetDeadline(t time.Time) error     { return c.netConn.SetDeadline(t) }

// ReadTyped reads and decrypts one frame. The returned payload slice is valid
// until the next call to ReadTyped / ReadControl on this Conn.
func (c *Conn) ReadTyped() (byte, []byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(c.reader, header[:]); err != nil {
		return 0, nil, err
	}
	n := int(binary.BigEndian.Uint32(header[:]))
	if n < 1+c.sess.Read.Overhead() || n > maxCipherFrameLen {
		return 0, nil, fmt.Errorf("wire: invalid frame length %d", n)
	}
	if cap(c.readCipher) < n {
		c.readCipher = make([]byte, n)
	} else {
		c.readCipher = c.readCipher[:n]
	}
	if _, err := io.ReadFull(c.reader, c.readCipher); err != nil {
		return 0, nil, err
	}
	plain, err := c.sess.Read.Open(c.readPlain[:0], c.readCipher)
	if err != nil {
		return 0, nil, err
	}
	c.readPlain = plain
	if len(plain) < 1 {
		return 0, nil, protocol.ErrFrameTooShort
	}
	frameType := plain[0]
	if !protocol.ValidFrameType(frameType) {
		return 0, nil, fmt.Errorf("wire: unknown frame type %#02x", frameType)
	}
	return frameType, plain[1:], nil
}

// ReadControl reads one frame and decodes it as a control message.
func (c *Conn) ReadControl() (protocol.Message, error) {
	frameType, payload, err := c.ReadTyped()
	if err != nil {
		return nil, err
	}
	if frameType != protocol.FrameTypeCtrl {
		return nil, fmt.Errorf("wire: expected control frame, got %#02x", frameType)
	}
	return protocol.DecodeControl(payload)
}

func (c *Conn) writeTyped(frameType byte, payload []byte, timeout time.Duration) error {
	if len(payload) > protocol.MaxPayloadSize {
		return protocol.ErrPayloadTooLarge
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	plainLen := 1 + len(payload)
	if cap(c.writePlain) < plainLen {
		c.writePlain = make([]byte, plainLen)
	} else {
		c.writePlain = c.writePlain[:plainLen]
	}
	c.writePlain[0] = frameType
	copy(c.writePlain[1:], payload)

	needWire := 4 + plainLen + c.sess.Write.Overhead()
	if cap(c.writeWire) < needWire {
		c.writeWire = make([]byte, 4, needWire)
	} else {
		c.writeWire = c.writeWire[:4]
	}

	sealed, err := c.sess.Write.Seal(c.writeWire, c.writePlain)
	if err != nil {
		return err
	}
	c.writeWire = sealed
	cipherLen := len(sealed) - 4
	binary.BigEndian.PutUint32(sealed[:4], uint32(cipherLen))

	if timeout > 0 {
		if err := c.netConn.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
			return err
		}
		defer func() { _ = c.netConn.SetWriteDeadline(time.Time{}) }()
	}
	_, err = c.netConn.Write(sealed)
	return err
}

// WriteControl encodes m as a CTRL frame and writes it.
func (c *Conn) WriteControl(m protocol.Message) error {
	return c.WriteControlTimeout(m, 0)
}

// WriteControlTimeout encodes m as a CTRL frame and writes it with a write deadline.
func (c *Conn) WriteControlTimeout(m protocol.Message, timeout time.Duration) error {
	payload, err := protocol.MarshalControl(m)
	if err != nil {
		return err
	}
	return c.writeTyped(protocol.FrameTypeCtrl, payload, timeout)
}

// WriteData writes a DATA frame. A zero-length payload signals TCP half-close (EOF).
func (c *Conn) WriteData(payload []byte) error {
	return c.writeTyped(protocol.FrameTypeData, payload, 0)
}
