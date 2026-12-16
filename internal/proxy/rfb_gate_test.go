package proxy

import (
	"bytes"
	"encoding/binary"
	"io"
	"sync"
	"sync/atomic"
	"testing"
)

func TestForwardClientRFBEnforcesReadOnlyAndReleasesInputs(t *testing.T) {
	var writable atomic.Bool
	writable.Store(false)

	var mu sync.Mutex
	var forwarded bytes.Buffer
	writeServer := func(b []byte) error {
		mu.Lock()
		defer mu.Unlock()
		forwarded.Write(b)
		return nil
	}

	var blockedCount atomic.Int32
	tracker := NewInputTracker()
	hsObs := NewHandshakeObserver()

	// Build raw client RFB stream bypassing frontend viewOnly:
	// Handshake RFB 3.8 + SecType None(1) + ClientInit(1)
	var clientStream bytes.Buffer
	clientStream.WriteString("RFB 003.008\n")
	clientStream.WriteByte(1) // None
	clientStream.WriteByte(1) // shared=true

	// FramebufferUpdateRequest (type 3, 10 bytes) -> MUST pass even when read-only.
	fbur := []byte{3, 0, 0, 0, 0, 0, 0, 10, 0, 10}
	clientStream.Write(fbur)

	// KeyEvent (type 4, 8 bytes) while read-only -> MUST be blocked!
	keyDown := []byte{4, 1, 0, 0, 0, 0, 0, 'a'}
	clientStream.Write(keyDown)

	// PointerEvent (type 5, 6 bytes) while read-only -> MUST be blocked!
	ptrDown := []byte{5, 1, 0, 100, 0, 200}
	clientStream.Write(ptrDown)

	// ClientCutText (type 6, 8 + 4 bytes) while read-only -> MUST be blocked!
	cut := []byte{6, 0, 0, 0, 0, 0, 0, 4, 't', 'e', 's', 't'}
	clientStream.Write(cut)

	err := ForwardClientRFB(&clientStream, writeServer, writable.Load, tracker, hsObs, func(byte) {
		blockedCount.Add(1)
	})
	if err != io.EOF {
		t.Fatalf("expected clean EOF, got %v", err)
	}
	if blockedCount.Load() != 3 {
		t.Fatalf("expected 3 blocked input messages, got %d", blockedCount.Load())
	}

	// Forwarded bytes must ONLY contain handshake (14 bytes) + FBUR (10 bytes) = 24 bytes.
	if forwarded.Len() != 24 {
		t.Fatalf("expected 24 forwarded bytes (no input leakage), got %d", forwarded.Len())
	}

	// Now test writable session + held key/button tracking + release generation!
	writable.Store(true)
	forwarded.Reset()
	var writableStream bytes.Buffer
	writableStream.WriteString("RFB 003.008\n")
	writableStream.WriteByte(1)
	writableStream.WriteByte(1)
	writableStream.Write(keyDown)
	writableStream.Write(ptrDown)

	tracker2 := NewInputTracker()
	err = ForwardClientRFB(&writableStream, writeServer, writable.Load, tracker2, hsObs, nil)
	if err != io.EOF {
		t.Fatalf("expected EOF, got %v", err)
	}
	if forwarded.Len() != 14+8+6 {
		t.Fatalf("expected 28 forwarded bytes when writable, got %d", forwarded.Len())
	}

	releases := tracker2.BuildReleaseMessages()
	if len(releases) != 2 {
		t.Fatalf("expected 2 release packets (key up + pointer up), got %d", len(releases))
	}
	for _, r := range releases {
		switch r[0] {
		case msgKeyEvent:
			if r[1] != 0 || binary.BigEndian.Uint32(r[4:8]) != 'a' {
				t.Fatalf("unexpected key release packet: %v", r)
			}
		case msgPointerEvent:
			if r[1] != 0 {
				t.Fatalf("unexpected pointer release mask: %v", r)
			}
		default:
			t.Fatalf("unexpected release packet type %d", r[0])
		}
	}

	// Unknown opcode must fail-closed.
	var badStream bytes.Buffer
	badStream.WriteString("RFB 003.008\n")
	badStream.WriteByte(1)
	badStream.WriteByte(1)
	badStream.WriteByte(99)
	if err := ForwardClientRFB(&badStream, writeServer, writable.Load, tracker2, hsObs, nil); err == nil {
		t.Fatal("expected unknown RFB opcode to fail-closed")
	}
}
