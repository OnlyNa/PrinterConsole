package rfb

import (
	"bytes"
	"compress/zlib"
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

func TestRFBClientZlibAndCopyRectEncodings(t *testing.T) {
	c1, c2 := net.Pipe()

	var frameMu sync.Mutex
	frameStep := 0

	go func() {
		defer c2.Close()
		_, _ = c2.Write([]byte("RFB 003.008\n"))
		var cliVer [12]byte
		if _, err := io.ReadFull(c2, cliVer[:]); err != nil {
			return
		}
		_, _ = c2.Write([]byte{1, 1})
		var chosenSec [1]byte
		if _, err := io.ReadFull(c2, chosenSec[:]); err != nil {
			return
		}
		_, _ = c2.Write([]byte{0, 0, 0, 0})
		var shared [1]byte
		if _, err := io.ReadFull(c2, shared[:]); err != nil {
			return
		}
		var initBuf bytes.Buffer
		_ = binary.Write(&initBuf, binary.BigEndian, uint16(32))
		_ = binary.Write(&initBuf, binary.BigEndian, uint16(24))
		initBuf.Write([]byte{32, 24, 0, 1})
		_ = binary.Write(&initBuf, binary.BigEndian, uint16(255))
		_ = binary.Write(&initBuf, binary.BigEndian, uint16(255))
		_ = binary.Write(&initBuf, binary.BigEndian, uint16(255))
		initBuf.Write([]byte{0, 8, 16, 0, 0, 0})
		name := []byte("Zlib-Mock")
		_ = binary.Write(&initBuf, binary.BigEndian, uint32(len(name)))
		initBuf.Write(name)
		_, _ = c2.Write(initBuf.Bytes())

		var zBuf bytes.Buffer
		zw := zlib.NewWriter(&zBuf)

		writeZlibRect := func(x, y, w, h uint16, rgb [3]byte) {
			pixels := make([]byte, int(w)*int(h)*4)
			for i := 0; i < int(w)*int(h); i++ {
				pixels[i*4+0] = rgb[0]
				pixels[i*4+1] = rgb[1]
				pixels[i*4+2] = rgb[2]
				pixels[i*4+3] = 0
			}
			zBuf.Reset()
			_, _ = zw.Write(pixels)
			_ = zw.Flush()
			comp := zBuf.Bytes()

			var hdr bytes.Buffer
			hdr.Write([]byte{0, 0})
			_ = binary.Write(&hdr, binary.BigEndian, uint16(1))
			_ = binary.Write(&hdr, binary.BigEndian, x)
			_ = binary.Write(&hdr, binary.BigEndian, y)
			_ = binary.Write(&hdr, binary.BigEndian, w)
			_ = binary.Write(&hdr, binary.BigEndian, h)
			_ = binary.Write(&hdr, binary.BigEndian, int32(encodingZlib))
			_ = binary.Write(&hdr, binary.BigEndian, uint32(len(comp)))
			_, _ = c2.Write(hdr.Bytes())
			_, _ = c2.Write(comp)
		}

		writeCopyRect := func(dstX, dstY, w, h, srcX, srcY uint16) {
			var hdr bytes.Buffer
			hdr.Write([]byte{0, 0})
			_ = binary.Write(&hdr, binary.BigEndian, uint16(1))
			_ = binary.Write(&hdr, binary.BigEndian, dstX)
			_ = binary.Write(&hdr, binary.BigEndian, dstY)
			_ = binary.Write(&hdr, binary.BigEndian, w)
			_ = binary.Write(&hdr, binary.BigEndian, h)
			_ = binary.Write(&hdr, binary.BigEndian, int32(encodingCopyRect))
			_ = binary.Write(&hdr, binary.BigEndian, srcX)
			_ = binary.Write(&hdr, binary.BigEndian, srcY)
			_, _ = c2.Write(hdr.Bytes())
		}

		var msgType [1]byte
		for {
			if _, err := io.ReadFull(c2, msgType[:]); err != nil {
				return
			}
			switch msgType[0] {
			case 0:
				var rest [19]byte
				if _, err := io.ReadFull(c2, rest[:]); err != nil {
					return
				}
			case 2:
				var hdr [3]byte
				if _, err := io.ReadFull(c2, hdr[:]); err != nil {
					return
				}
				n := int(binary.BigEndian.Uint16(hdr[1:3]))
				rest := make([]byte, 4*n)
				if _, err := io.ReadFull(c2, rest); err != nil {
					return
				}
			case 3:
				var rest [9]byte
				if _, err := io.ReadFull(c2, rest[:]); err != nil {
					return
				}
				frameMu.Lock()
				step := frameStep
				frameStep++
				frameMu.Unlock()
				switch step {
				case 0:
					// Full frame via Zlib: blue background
					writeZlibRect(0, 0, 32, 24, [3]byte{20, 40, 220})
				case 1:
					// Persistent Zlib stream second rectangle: red patch at (0,0,8,8)
					writeZlibRect(0, 0, 8, 8, [3]byte{240, 30, 30})
				default:
					// CopyRect copies the red patch from (0,0) to (16,12)
					writeCopyRect(16, 12, 8, 8, 0, 0)
				}
			}
		}
	}()

	mgr := NewManager(func(ctx context.Context, deviceID string) (net.Conn, string, error) {
		return c1, "", nil
	}, 30*time.Second)
	defer mgr.Close()

	ctx := context.Background()
	shot1, err := mgr.CaptureScreenshot(ctx, "dev-z", "png")
	if err != nil {
		t.Fatal(err)
	}
	img1, err := png.Decode(bytes.NewReader(shot1.Data))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := img1.At(4, 4).RGBA()
	if uint8(r>>8) != 20 || uint8(g>>8) != 40 || uint8(b>>8) != 220 {
		t.Fatalf("frame 1 zlib pixel mismatch: (%d,%d,%d)", uint8(r>>8), uint8(g>>8), uint8(b>>8))
	}

	shot2, err := mgr.CaptureScreenshot(ctx, "dev-z", "png")
	if err != nil {
		t.Fatal(err)
	}
	img2, err := png.Decode(bytes.NewReader(shot2.Data))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ = img2.At(4, 4).RGBA()
	if uint8(r>>8) != 240 || uint8(g>>8) != 30 || uint8(b>>8) != 30 {
		t.Fatalf("frame 2 persistent zlib pixel mismatch: (%d,%d,%d)", uint8(r>>8), uint8(g>>8), uint8(b>>8))
	}

	shot3, err := mgr.CaptureScreenshot(ctx, "dev-z", "png")
	if err != nil {
		t.Fatal(err)
	}
	img3, err := png.Decode(bytes.NewReader(shot3.Data))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ = img3.At(18, 14).RGBA()
	if uint8(r>>8) != 240 || uint8(g>>8) != 30 || uint8(b>>8) != 30 {
		t.Fatalf("frame 3 copyrect pixel mismatch: (%d,%d,%d)", uint8(r>>8), uint8(g>>8), uint8(b>>8))
	}
}
