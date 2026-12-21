package proxy

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"sync"
	"testing"
)

func TestRFBInputSessionHandshakeInjectsWithoutFramebufferRequests(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()

	var mu sync.Mutex
	var received bytes.Buffer
	serverDone := make(chan error, 1)

	go func() {
		// RFB 3.8 Server Handshake
		if _, err := serverConn.Write([]byte("RFB 003.008\n")); err != nil {
			serverDone <- err
			return
		}
		var cliVer [12]byte
		if _, err := io.ReadFull(serverConn, cliVer[:]); err != nil {
			serverDone <- err
			return
		}
		// 1 security type: None (1)
		if _, err := serverConn.Write([]byte{1, 1}); err != nil {
			serverDone <- err
			return
		}
		var chosen [1]byte
		if _, err := io.ReadFull(serverConn, chosen[:]); err != nil {
			serverDone <- err
			return
		}
		// SecurityResult = 0 (OK)
		if _, err := serverConn.Write([]byte{0, 0, 0, 0}); err != nil {
			serverDone <- err
			return
		}
		var cliInit [1]byte
		if _, err := io.ReadFull(serverConn, cliInit[:]); err != nil {
			serverDone <- err
			return
		}
		// ServerInit: 1280x720 + 16B pixelFormat + 4B nameLen(3) + "rfb"
		var srvInit [24]byte
		binary.BigEndian.PutUint16(srvInit[0:2], 1280)
		binary.BigEndian.PutUint16(srvInit[2:4], 720)
		binary.BigEndian.PutUint32(srvInit[20:24], 3)
		if _, err := serverConn.Write(srvInit[:]); err != nil {
			serverDone <- err
			return
		}
		if _, err := serverConn.Write([]byte("rfb")); err != nil {
			serverDone <- err
			return
		}

		buf := make([]byte, 256)
		for {
			n, err := serverConn.Read(buf)
			if n > 0 {
				mu.Lock()
				received.Write(buf[:n])
				mu.Unlock()
			}
			if err != nil {
				serverDone <- err
				return
			}
		}
	}()

	sess, w, h, err := NewRFBInputSession(clientConn, "dev-1", "tab-1")
	if err != nil {
		t.Fatalf("NewRFBInputSession failed: %v", err)
	}
	if w != 1280 || h != 720 {
		t.Fatalf("expected 1280x720, got %dx%d", w, h)
	}

	if err := sess.SendPointer(1, 320, 240); err != nil {
		t.Fatalf("SendPointer failed: %v", err)
	}
	if err := sess.SendKey('a', true); err != nil {
		t.Fatalf("SendKey failed: %v", err)
	}
	// Closing while key 'a' and button 1 are held down must emit release packets.
	sess.Close()
	<-serverDone

	mu.Lock()
	data := append([]byte(nil), received.Bytes()...)
	mu.Unlock()

	// Expect: PointerDown(6) + KeyDown(8) + ReleaseKey(8) + ReleasePointer(6) = 28 bytes (or ReleasePointer + ReleaseKey).
	if len(data) != 28 {
		t.Fatalf("expected 28 bytes of RFB input + release packets, got %d (%x)", len(data), data)
	}
	// Verify zero FramebufferUpdateRequest (opcode 3) was sent.
	offset := 0
	for offset < len(data) {
		op := data[offset]
		switch op {
		case msgPointerEvent:
			offset += 6
		case msgKeyEvent:
			offset += 8
		default:
			t.Fatalf("unexpected RFB opcode %d at offset %d (must never send FBUR=3)", op, offset)
		}
	}
}
