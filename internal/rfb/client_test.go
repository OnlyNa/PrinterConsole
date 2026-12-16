package rfb

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image/png"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

type recordedEvent struct {
	Type       byte
	Down       byte
	Key        uint32
	ButtonMask byte
	X, Y       uint16
}

type fakeRFBServer struct {
	w, h   uint16
	mu     sync.Mutex
	color  [3]byte // RGB
	events []recordedEvent
}

func (s *fakeRFBServer) serve(c net.Conn) {
	defer c.Close()
	// 1. Server ProtocolVersion (RFB 003.008)
	_, _ = c.Write([]byte("RFB 003.008\n"))
	var cliVer [12]byte
	if _, err := io.ReadFull(c, cliVer[:]); err != nil {
		return
	}
	// 2. Security types: 1 type = None(1)
	_, _ = c.Write([]byte{1, 1})
	var chosenSec [1]byte
	if _, err := io.ReadFull(c, chosenSec[:]); err != nil {
		return
	}
	// 3. SecurityResult = 0
	_, _ = c.Write([]byte{0, 0, 0, 0})
	// 4. ClientInit (1 byte)
	var shared [1]byte
	if _, err := io.ReadFull(c, shared[:]); err != nil {
		return
	}
	// 5. ServerInit (24 bytes + desktop name)
	var initBuf bytes.Buffer
	_ = binary.Write(&initBuf, binary.BigEndian, s.w)
	_ = binary.Write(&initBuf, binary.BigEndian, s.h)
	// PixelFormat: 32bpp, depth 24, little-endian, truecolor, max 255, shifts 0/8/16
	initBuf.Write([]byte{32, 24, 0, 1})
	_ = binary.Write(&initBuf, binary.BigEndian, uint16(255))
	_ = binary.Write(&initBuf, binary.BigEndian, uint16(255))
	_ = binary.Write(&initBuf, binary.BigEndian, uint16(255))
	initBuf.Write([]byte{0, 8, 16, 0, 0, 0})
	name := []byte("SK3-Mock")
	_ = binary.Write(&initBuf, binary.BigEndian, uint32(len(name)))
	initBuf.Write(name)
	_, _ = c.Write(initBuf.Bytes())

	// 6. Client message loop
	var msgType [1]byte
	for {
		if _, err := io.ReadFull(c, msgType[:]); err != nil {
			return
		}
		switch msgType[0] {
		case 0: // SetPixelFormat (19 remaining)
			var rest [19]byte
			if _, err := io.ReadFull(c, rest[:]); err != nil {
				return
			}
		case 2: // SetEncodings
			var hdr [3]byte
			if _, err := io.ReadFull(c, hdr[:]); err != nil {
				return
			}
			n := int(binary.BigEndian.Uint16(hdr[1:3]))
			rest := make([]byte, 4*n)
			if _, err := io.ReadFull(c, rest); err != nil {
				return
			}
		case 3: // FramebufferUpdateRequest
			var rest [9]byte
			if _, err := io.ReadFull(c, rest[:]); err != nil {
				return
			}
			s.sendFramebuffer(c)
		case 4: // KeyEvent
			var rest [7]byte
			if _, err := io.ReadFull(c, rest[:]); err != nil {
				return
			}
			s.mu.Lock()
			s.events = append(s.events, recordedEvent{
				Type: 4,
				Down: rest[0],
				Key:  binary.BigEndian.Uint32(rest[3:7]),
			})
			s.mu.Unlock()
		case 5: // PointerEvent
			var rest [5]byte
			if _, err := io.ReadFull(c, rest[:]); err != nil {
				return
			}
			s.mu.Lock()
			s.events = append(s.events, recordedEvent{
				Type:       5,
				ButtonMask: rest[0],
				X:          binary.BigEndian.Uint16(rest[1:3]),
				Y:          binary.BigEndian.Uint16(rest[3:5]),
			})
			s.mu.Unlock()
		}
	}
}

func (s *fakeRFBServer) sendFramebuffer(c net.Conn) {
	s.mu.Lock()
	col := s.color
	s.mu.Unlock()

	var hdr bytes.Buffer
	hdr.Write([]byte{0, 0}) // FramebufferUpdate + padding
	_ = binary.Write(&hdr, binary.BigEndian, uint16(1))
	_ = binary.Write(&hdr, binary.BigEndian, uint16(0))
	_ = binary.Write(&hdr, binary.BigEndian, uint16(0))
	_ = binary.Write(&hdr, binary.BigEndian, s.w)
	_ = binary.Write(&hdr, binary.BigEndian, s.h)
	_ = binary.Write(&hdr, binary.BigEndian, int32(0)) // Raw encoding

	pixels := make([]byte, int(s.w)*int(s.h)*4)
	for i := 0; i < int(s.w)*int(s.h); i++ {
		pixels[i*4+0] = col[0]
		pixels[i*4+1] = col[1]
		pixels[i*4+2] = col[2]
		pixels[i*4+3] = 255
	}
	_, _ = c.Write(hdr.Bytes())
	_, _ = c.Write(pixels)
}

func TestRFBClientScreenshotAndInputValidation(t *testing.T) {
	srv := &fakeRFBServer{w: 64, h: 48, color: [3]byte{220, 40, 80}}

	mgr := NewManager(func(ctx context.Context, deviceID string) (net.Conn, string, error) {
		c1, c2 := net.Pipe()
		go srv.serve(c2)
		return c1, "", nil
	}, 30*time.Second)
	defer mgr.Close()

	ctx := context.Background()
	shot, err := mgr.CaptureScreenshot(ctx, "dev-1", "png")
	if err != nil {
		t.Fatal(err)
	}
	if shot.Width != 64 || shot.Height != 48 || shot.FrameID == "" {
		t.Fatalf("unexpected screenshot metadata: %+v", shot)
	}

	img, err := png.Decode(bytes.NewReader(shot.Data))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := img.At(10, 10).RGBA()
	if uint8(r>>8) != 220 || uint8(g>>8) != 40 || uint8(b>>8) != 80 {
		t.Fatalf("pixel mismatch: got (%d,%d,%d)", uint8(r>>8), uint8(g>>8), uint8(b>>8))
	}

	// Out-of-bounds coordinates must fail.
	if err := mgr.Click(ctx, "dev-1", shot.FrameID, 999, 10, "left"); !errors.Is(err, ErrOutOfBounds) {
		t.Fatalf("expected ErrOutOfBounds, got %v", err)
	}

	// Stale frame_id must fail.
	if err := mgr.Click(ctx, "dev-1", "frame-stale", 10, 10, "left"); !errors.Is(err, ErrStaleFrame) {
		t.Fatalf("expected ErrStaleFrame, got %v", err)
	}

	// Valid click + swipe + press_key + type_text
	if err := mgr.Click(ctx, "dev-1", shot.FrameID, 20, 15, "left"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.DragOrSwipe(ctx, "dev-1", shot.FrameID, 5, 5, 50, 30, 80); err != nil {
		t.Fatal(err)
	}
	if err := mgr.PressKey(ctx, "dev-1", "Enter"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.TypeText(ctx, "dev-1", "OK1"); err != nil {
		t.Fatal(err)
	}

	// Unsupported Unicode character must fail cleanly before sending any events.
	beforeCount := len(srv.events)
	if err := mgr.TypeText(ctx, "dev-1", "A中"); !errors.Is(err, ErrUnsupportedKey) {
		t.Fatalf("expected ErrUnsupportedKey, got %v", err)
	}
	if len(srv.events) != beforeCount {
		t.Fatalf("partial keystrokes sent for unsupported text")
	}

	// Screen change detection
	srv.mu.Lock()
	srv.color = [3]byte{10, 200, 30}
	srv.mu.Unlock()
	shot2, changed, err := mgr.WaitForScreenChange(ctx, "dev-1", shot.FrameID, time.Second)
	if err != nil || !changed || shot2.FrameID == shot.FrameID {
		t.Fatalf("expected screen change detection: changed=%v err=%v", changed, err)
	}
}
