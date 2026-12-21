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

func TestForwardClientRFBCoalescesPointerMoves(t *testing.T) {
	var writable atomic.Bool
	writable.Store(true)

	var mu sync.Mutex
	var packets [][]byte
	writeServer := func(b []byte) error {
		mu.Lock()
		defer mu.Unlock()
		cp := make([]byte, len(b))
		copy(cp, b)
		packets = append(packets, cp)
		return nil
	}

	var stream bytes.Buffer
	stream.WriteString("RFB 003.008\n")
	stream.WriteByte(1) // None
	stream.WriteByte(1) // shared

	// Send 20 rapid hover pointer moves (mask=0) followed by a button-down click (mask=1)
	// and 5 more rapid drag moves (mask=1).
	for i := 0; i < 20; i++ {
		pkt := make([]byte, 6)
		pkt[0] = msgPointerEvent
		pkt[1] = 0
		binary.BigEndian.PutUint16(pkt[2:4], uint16(10+i))
		binary.BigEndian.PutUint16(pkt[4:6], uint16(20+i))
		stream.Write(pkt)
	}
	clickPkt := make([]byte, 6)
	clickPkt[0] = msgPointerEvent
	clickPkt[1] = 1
	binary.BigEndian.PutUint16(clickPkt[2:4], 300)
	binary.BigEndian.PutUint16(clickPkt[4:6], 400)
	stream.Write(clickPkt)

	for i := 0; i < 5; i++ {
		pkt := make([]byte, 6)
		pkt[0] = msgPointerEvent
		pkt[1] = 1
		binary.BigEndian.PutUint16(pkt[2:4], uint16(310+i))
		binary.BigEndian.PutUint16(pkt[4:6], uint16(410+i))
		stream.Write(pkt)
	}

	tracker := NewInputTracker()
	hsObs := NewHandshakeObserver()
	err := ForwardClientRFB(&stream, writeServer, writable.Load, tracker, hsObs, nil)
	if err != io.EOF {
		t.Fatalf("expected EOF, got %v", err)
	}

	// First 3 packets are handshake: version(12), secType(1), clientInit(1).
	// Remaining packets are coalesced PointerEvents — must be strictly fewer than 26 raw pointer events.
	ptrPackets := packets[3:]
	if len(ptrPackets) >= 26 {
		t.Fatalf("expected pointer events to be coalesced (<26), got %d", len(ptrPackets))
	}

	// Button-down packet (mask=1, x=300, y=400) must be delivered intact immediately.
	var sawClick bool
	for _, p := range ptrPackets {
		if len(p) == 6 && p[0] == msgPointerEvent && p[1] == 1 &&
			binary.BigEndian.Uint16(p[2:4]) == 300 &&
			binary.BigEndian.Uint16(p[4:6]) == 400 {
			sawClick = true
			break
		}
	}
	if !sawClick {
		t.Fatalf("expected button-down click packet (300, 400) to pass immediately, got %v", ptrPackets)
	}

	// Trailing move before EOF must flush the final coordinates (314, 414).
	last := ptrPackets[len(ptrPackets)-1]
	if binary.BigEndian.Uint16(last[2:4]) != 314 || binary.BigEndian.Uint16(last[4:6]) != 414 {
		t.Fatalf("expected final flushed coords (314, 414), got (%d, %d)",
			binary.BigEndian.Uint16(last[2:4]), binary.BigEndian.Uint16(last[4:6]))
	}
}

func TestForwardClientRFBHandlesTigerVNCExtensions(t *testing.T) {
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

	buildExtClip := func(actionFlags byte) []byte {
		// ExtendedClipboard uses negative int32 length (-8).
		pkt := make([]byte, 16)
		pkt[0] = msgClientCutText
		negLen := int32(-8)
		binary.BigEndian.PutUint32(pkt[4:8], uint32(negLen))
		pkt[8] = actionFlags
		pkt[11] = 0x01 // UTF-8 format bit
		return pkt
	}

	extCaps := buildExtClip(0x01)    // Caps only -> allowed in read-only
	extProvide := buildExtClip(0x10) // Provide -> blocked in read-only, forwarded when writable
	extPtr := []byte{msgPointerEvent, 0x80 | 0x01, 0x00, 50, 0x00, 60, 0x02}
	fbur := []byte{msgFramebufferUpdateRequest, 1, 0, 0, 0, 0, 0, 10, 0, 10}

	var roStream bytes.Buffer
	roStream.WriteString("RFB 003.008\n")
	roStream.WriteByte(1)
	roStream.WriteByte(1)
	roStream.Write(extCaps)
	roStream.Write(extProvide)
	roStream.Write(extPtr)
	roStream.Write(fbur)

	var blocked atomic.Int32
	err := ForwardClientRFB(&roStream, writeServer, writable.Load, NewInputTracker(), NewHandshakeObserver(), func(byte) {
		blocked.Add(1)
	})
	if err != io.EOF {
		t.Fatalf("expected clean EOF in read-only mode, got %v", err)
	}
	if blocked.Load() != 2 {
		t.Fatalf("expected 2 blocked messages (extProvide + extPtr), got %d", blocked.Load())
	}
	// Handshake(14) + extCaps(16) + FBUR(10) = 40 bytes.
	if forwarded.Len() != 40 {
		t.Fatalf("expected 40 forwarded bytes in read-only mode, got %d", forwarded.Len())
	}

	// Writable mode forwards both extProvide (16B) and 7-byte extPtr cleanly.
	writable.Store(true)
	forwarded.Reset()
	var rwStream bytes.Buffer
	rwStream.WriteString("RFB 003.008\n")
	rwStream.WriteByte(1)
	rwStream.WriteByte(1)
	rwStream.Write(extProvide)
	rwStream.Write(extPtr)

	if err := ForwardClientRFB(&rwStream, writeServer, writable.Load, NewInputTracker(), NewHandshakeObserver(), nil); err != io.EOF {
		t.Fatalf("expected clean EOF in writable mode, got %v", err)
	}
	if forwarded.Len() != 14+len(extProvide)+len(extPtr) {
		t.Fatalf("expected %d forwarded bytes in writable mode, got %d", 14+len(extProvide)+len(extPtr), forwarded.Len())
	}
}
