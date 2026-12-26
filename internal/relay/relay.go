// Package relay bridges a plaintext TCP connection with a framed frit-new
// data connection, preserving TCP half-close (CloseWrite) and reporting byte counts.
package relay

import (
	"errors"
	"fmt"
	"io"
	"net"
	"sync"

	"frit-new/internal/protocol"
	"frit-new/internal/wire"
)

const chunkSize = 32 * 1024

// Counters optionally records bytes flowing through a bridge.
// PlainToFramed counts bytes read from the plaintext peer and sent into the tunnel;
// FramedToPlain counts bytes read from the tunnel and written to the plaintext peer.
type Counters struct {
	OnPlainToFramed func(n int64)
	OnFramedToPlain func(n int64)
}

type closeWriter interface {
	CloseWrite() error
}

// Bridge copies bytes in both directions with TCP half-close support.
// Clean EOF on one side propagates half-close (empty DATA frame / CloseWrite)
// while allowing the reverse direction to finish draining; any I/O error
// immediately tears down both connections.
func Bridge(plain net.Conn, framed *wire.Conn, c Counters) {
	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			_ = plain.Close()
			_ = framed.Close()
		})
	}

	errCh := make(chan error, 2)
	go func() {
		errCh <- plainToFramed(plain, framed, c.OnPlainToFramed)
	}()
	go func() {
		errCh <- framedToPlain(framed, plain, c.OnFramedToPlain)
	}()

	firstErr := <-errCh
	if firstErr != nil {
		closeBoth()
	}
	<-errCh
	closeBoth()
}

func plainToFramed(plain net.Conn, framed *wire.Conn, onBytes func(int64)) error {
	buf := make([]byte, chunkSize)
	for {
		n, err := plain.Read(buf)
		if n > 0 {
			if werr := framed.WriteData(buf[:n]); werr != nil {
				return werr
			}
			if onBytes != nil {
				onBytes(int64(n))
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				// Signal clean half-close to the peer.
				return framed.WriteData(nil)
			}
			return err
		}
	}
}

func framedToPlain(framed *wire.Conn, plain net.Conn, onBytes func(int64)) error {
	for {
		frameType, payload, err := framed.ReadTyped()
		if err != nil {
			if errors.Is(err, io.EOF) {
				if cw, ok := plain.(closeWriter); ok {
					_ = cw.CloseWrite()
				}
				return nil
			}
			return err
		}
		if frameType != protocol.FrameTypeData {
			return fmt.Errorf("relay: unexpected frame type %#02x on data connection", frameType)
		}
		if len(payload) == 0 {
			// Peer signaled clean half-close.
			if cw, ok := plain.(closeWriter); ok {
				_ = cw.CloseWrite()
			}
			return nil
		}
		n, err := plain.Write(payload)
		if n > 0 && onBytes != nil {
			onBytes(int64(n))
		}
		if err != nil {
			return err
		}
	}
}
