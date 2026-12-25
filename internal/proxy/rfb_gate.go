package proxy

import (
	"encoding/binary"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// RFB Client-to-Server message types (RFC 6143 §7.5 + standard extensions).
const (
	msgSetPixelFormat           byte = 0
	msgSetEncodings             byte = 2
	msgFramebufferUpdateRequest byte = 3
	msgKeyEvent                 byte = 4
	msgPointerEvent             byte = 5
	msgClientCutText            byte = 6
	msgEnableContinuousUpdates  byte = 150
	msgClientFence              byte = 248
	msgSetDesktopSize           byte = 251
	msgQEMUExtendedKeyEvent     byte = 255
)

// InputObserver tracks pressed keys and pointer buttons for a writable session
// so that on lease revocation or disconnect, all held inputs are released cleanly.
type InputTracker struct {
	mu          sync.Mutex
	pressedKeys map[uint32]struct{}
	buttonMask  byte
	lastX       uint16
	lastY       uint16
}

func NewInputTracker() *InputTracker {
	return &InputTracker{
		pressedKeys: make(map[uint32]struct{}),
	}
}

func (t *InputTracker) TrackKey(keysym uint32, down bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if down {
		t.pressedKeys[keysym] = struct{}{}
	} else {
		delete(t.pressedKeys, keysym)
	}
}

func (t *InputTracker) TrackPointer(mask byte, x, y uint16) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buttonMask = mask
	t.lastX = x
	t.lastY = y
}

// BuildReleaseMessages generates RFB KeyEvent(down=0) and PointerEvent(mask=0)
// packets for any keys or mouse buttons currently held down by this session.
func (t *InputTracker) BuildReleaseMessages() [][]byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	var msgs [][]byte
	for ks := range t.pressedKeys {
		pkt := make([]byte, 8)
		pkt[0] = msgKeyEvent
		pkt[1] = 0 // up
		binary.BigEndian.PutUint32(pkt[4:8], ks)
		msgs = append(msgs, pkt)
	}
	t.pressedKeys = make(map[uint32]struct{})
	if t.buttonMask != 0 {
		pkt := make([]byte, 6)
		pkt[0] = msgPointerEvent
		pkt[1] = 0
		binary.BigEndian.PutUint16(pkt[2:4], t.lastX)
		binary.BigEndian.PutUint16(pkt[4:6], t.lastY)
		msgs = append(msgs, pkt)
		t.buttonMask = 0
	}
	return msgs
}

// HandshakeObserver monitors Server->Client initial RFB handshake bytes to learn
// whether securityType=VNCAuth (16-byte challenge) is used under RFB 3.3, without
// modifying any bytes sent to the browser.
type HandshakeObserver struct {
	mu            sync.Mutex
	majorMinor33  bool
	secTypeKnown  bool
	secType       byte
	buf           []byte
	serverBytes   int
	done          bool
	closed        bool
	doneAtomic    atomic.Bool
	secTypeNotify chan byte
}

func NewHandshakeObserver() *HandshakeObserver {
	return &HandshakeObserver{
		secTypeNotify: make(chan byte, 1),
	}
}

// Close unblocks any RFB 3.3 client goroutine waiting for the server security
// type if the upstream VNC socket disconnects before completing the handshake.
func (h *HandshakeObserver) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	h.done = true
	h.doneAtomic.Store(true)
	close(h.secTypeNotify)
}

func (h *HandshakeObserver) ObserveServerBytes(p []byte) {
	if h.doneAtomic.Load() {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done || h.closed {
		return
	}
	h.buf = append(h.buf, p...)
	// Wait for 12-byte server version + 4-byte secType if RFB 3.3.
	if len(h.buf) >= 16 && string(h.buf[:12]) == "RFB 003.003\n" {
		sec := uint32(binary.BigEndian.Uint32(h.buf[12:16]))
		h.secTypeKnown = true
		h.secType = byte(sec)
		h.done = true
		h.doneAtomic.Store(true)
		select {
		case h.secTypeNotify <- byte(sec):
		default:
		}
	} else if len(h.buf) >= 12 && string(h.buf[:12]) != "RFB 003.003\n" {
		h.done = true
		h.doneAtomic.Store(true)
	}
}

const pointerCoalesceInterval = 16 * time.Millisecond

// pointerCoalescer merges rapid same-mask PointerEvent moves (up to ~60Hz)
// while flushing immediately on button-mask transitions or non-pointer messages.
type pointerCoalescer struct {
	mu          sync.Mutex
	writeServer func([]byte) error
	interval    time.Duration
	lastMask    byte
	hasLastMask bool
	lastSentAt  time.Time
	pending     [6]byte
	hasPending  bool
	timer       *time.Timer
	closed      bool
	asyncErr    error
}

func newPointerCoalescer(writeServer func([]byte) error, interval time.Duration) *pointerCoalescer {
	return &pointerCoalescer{
		writeServer: writeServer,
		interval:    interval,
	}
}

func (c *pointerCoalescer) flushLocked() error {
	if c.asyncErr != nil {
		return c.asyncErr
	}
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	if !c.hasPending {
		return nil
	}
	pkt := c.pending
	c.hasPending = false
	c.lastSentAt = time.Now()
	c.lastMask = pkt[1]
	c.hasLastMask = true
	return c.writeServer(pkt[:])
}

func (c *pointerCoalescer) flushTimer() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timer = nil
	if c.closed || !c.hasPending {
		return
	}
	if err := c.flushLocked(); err != nil {
		c.asyncErr = err
	}
}

func (c *pointerCoalescer) WriteDirect(p []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.flushLocked(); err != nil {
		return err
	}
	return c.writeServer(p)
}

func (c *pointerCoalescer) WritePointer(pkt [6]byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.asyncErr != nil {
		return c.asyncErr
	}
	if !c.hasLastMask || pkt[1] != c.lastMask {
		if c.timer != nil {
			c.timer.Stop()
			c.timer = nil
		}
		c.hasPending = false
		c.lastMask = pkt[1]
		c.hasLastMask = true
		c.lastSentAt = time.Now()
		return c.writeServer(pkt[:])
	}
	elapsed := time.Since(c.lastSentAt)
	if !c.hasPending && elapsed >= c.interval {
		c.lastSentAt = time.Now()
		return c.writeServer(pkt[:])
	}
	c.pending = pkt
	c.hasPending = true
	if c.timer == nil {
		delay := c.interval - elapsed
		if delay < time.Millisecond {
			delay = time.Millisecond
		}
		c.timer = time.AfterFunc(delay, c.flushTimer)
	}
	return nil
}

func (c *pointerCoalescer) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	if c.hasPending && c.asyncErr == nil {
		_ = c.flushLocked()
	}
	c.closed = true
}

// ForwardClientRFB implements a protocol-aware RFB Client-to-Server gate.
// 协议感知 RFB 上行网关：解析客户端发送的完整 RFB 握手与消息帧，
// 在只读状态下在服务端直接拦截并丢弃 KeyEvent / PointerEvent / ClientCutText 等写操作，
// 防止绕过前端 noVNC viewOnly 直接向设备注入输入。
func ForwardClientRFB(
	r io.Reader,
	writeServer func([]byte) error,
	isWritable func() bool,
	tracker *InputTracker,
	hsObs *HandshakeObserver,
	onBlocked func(msgType byte),
) error {
	// 1. Client ProtocolVersion (12 bytes)
	var ver [12]byte
	if _, err := io.ReadFull(r, ver[:]); err != nil {
		return err
	}
	if err := writeServer(ver[:]); err != nil {
		return err
	}

	verStr := string(ver[:])
	// 2. Security handshake
	if verStr == "RFB 003.003\n" {
		// In RFB 3.3, server dictates security type; read it from observer if needed.
		sec, ok := <-hsObs.secTypeNotify
		if !ok {
			return io.EOF
		}
		if sec == 2 { // VNC Auth: 16-byte challenge response from client
			var resp [16]byte
			if _, err := io.ReadFull(r, resp[:]); err != nil {
				return err
			}
			if err := writeServer(resp[:]); err != nil {
				return err
			}
		}
	} else {
		// RFB 3.7 / 3.8: client sends 1-byte security-type selection.
		var secType [1]byte
		if _, err := io.ReadFull(r, secType[:]); err != nil {
			return err
		}
		if err := writeServer(secType[:]); err != nil {
			return err
		}
		switch secType[0] {
		case 1: // None
		case 2: // VNC Authentication: 16-byte challenge response
			var resp [16]byte
			if _, err := io.ReadFull(r, resp[:]); err != nil {
				return err
			}
			if err := writeServer(resp[:]); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported RFB security type %d", secType[0])
		}
	}

	// 3. ClientInit (1 byte shared-flag)
	var clientInit [1]byte
	if _, err := io.ReadFull(r, clientInit[:]); err != nil {
		return err
	}
	if err := writeServer(clientInit[:]); err != nil {
		return err
	}

	// 4. Client-to-Server message loop (fail-closed on unknown opcodes)
	coalescer := newPointerCoalescer(writeServer, pointerCoalesceInterval)
	defer coalescer.Close()

	var header [1]byte
	for {
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return err
		}
		msgType := header[0]
		switch msgType {
		case msgSetPixelFormat:
			var pkt [20]byte
			pkt[0] = msgType
			if _, err := io.ReadFull(r, pkt[1:]); err != nil {
				return err
			}
			if err := coalescer.WriteDirect(pkt[:]); err != nil {
				return err
			}

		case msgSetEncodings:
			var hdr [3]byte // padding(1) + numEncodings(2)
			if _, err := io.ReadFull(r, hdr[:]); err != nil {
				return err
			}
			numEnc := int(binary.BigEndian.Uint16(hdr[1:3]))
			if numEnc > 512 {
				return fmt.Errorf("SetEncodings count %d exceeds limit", numEnc)
			}
			pkt := make([]byte, 4+4*numEnc)
			pkt[0] = msgType
			copy(pkt[1:4], hdr[:])
			if numEnc > 0 {
				if _, err := io.ReadFull(r, pkt[4:]); err != nil {
					return err
				}
			}
			if err := coalescer.WriteDirect(pkt); err != nil {
				return err
			}

		case msgFramebufferUpdateRequest, msgEnableContinuousUpdates:
			var pkt [10]byte
			pkt[0] = msgType
			if _, err := io.ReadFull(r, pkt[1:]); err != nil {
				return err
			}
			if err := coalescer.WriteDirect(pkt[:]); err != nil {
				return err
			}

		case msgClientFence:
			var hdr [8]byte // pad(3) + flags(4) + length(1)
			if _, err := io.ReadFull(r, hdr[:]); err != nil {
				return err
			}
			payloadLen := int(hdr[7])
			pkt := make([]byte, 9+payloadLen)
			pkt[0] = msgType
			copy(pkt[1:9], hdr[:])
			if payloadLen > 0 {
				if _, err := io.ReadFull(r, pkt[9:]); err != nil {
					return err
				}
			}
			if err := coalescer.WriteDirect(pkt); err != nil {
				return err
			}

		case msgKeyEvent:
			var pkt [8]byte
			pkt[0] = msgType
			if _, err := io.ReadFull(r, pkt[1:]); err != nil {
				return err
			}
			if !isWritable() {
				if onBlocked != nil {
					onBlocked(msgType)
				}
				continue
			}
			if tracker != nil {
				keysym := binary.BigEndian.Uint32(pkt[4:8])
				tracker.TrackKey(keysym, pkt[1] != 0)
			}
			if err := coalescer.WriteDirect(pkt[:]); err != nil {
				return err
			}

		case msgPointerEvent:
			var pkt [6]byte
			pkt[0] = msgType
			if _, err := io.ReadFull(r, pkt[1:]); err != nil {
				return err
			}
			// RFB ExtendedMouseButtons: marker bit (0x80) in button-mask indicates 1 trailing byte.
			if pkt[1]&0x80 != 0 {
				var ext [1]byte
				if _, err := io.ReadFull(r, ext[:]); err != nil {
					return err
				}
				if !isWritable() {
					if onBlocked != nil {
						onBlocked(msgType)
					}
					continue
				}
				if tracker != nil {
					x := binary.BigEndian.Uint16(pkt[2:4])
					y := binary.BigEndian.Uint16(pkt[4:6])
					tracker.TrackPointer(pkt[1]&0x7f, x, y)
				}
				var extPkt [7]byte
				copy(extPkt[:6], pkt[:])
				extPkt[6] = ext[0]
				if err := coalescer.WriteDirect(extPkt[:]); err != nil {
					return err
				}
				continue
			}
			if !isWritable() {
				if onBlocked != nil {
					onBlocked(msgType)
				}
				continue
			}
			if tracker != nil {
				x := binary.BigEndian.Uint16(pkt[2:4])
				y := binary.BigEndian.Uint16(pkt[4:6])
				tracker.TrackPointer(pkt[1], x, y)
			}
			if err := coalescer.WritePointer(pkt); err != nil {
				return err
			}

		case msgClientCutText:
			var hdr [7]byte // pad(3) + length(4)
			if _, err := io.ReadFull(r, hdr[:]); err != nil {
				return err
			}
			// ExtendedClipboard encodes payload length as negative int32.
			rawLen := int32(binary.BigEndian.Uint32(hdr[3:7]))
			isExtended := rawLen < 0
			var payloadLen uint64
			if isExtended {
				payloadLen = uint64(-int64(rawLen))
			} else {
				payloadLen = uint64(rawLen)
			}
			if payloadLen > 1<<20 {
				return fmt.Errorf("ClientCutText length %d exceeds 1MiB limit", payloadLen)
			}
			pkt := make([]byte, 8+int(payloadLen))
			pkt[0] = msgType
			copy(pkt[1:8], hdr[:])
			if payloadLen > 0 {
				if _, err := io.ReadFull(r, pkt[8:]); err != nil {
					return err
				}
			}
			if !isWritable() {
				// Allow pure ExtendedClipboard capability negotiation (action=Caps only, 0x01)
				// in read-only mode so TigerVNC / noVNC handshakes do not stall or disconnect,
				// while blocking all clipboard writes, requests, and notifications.
				isCapsOnly := isExtended && len(pkt) >= 12 && (pkt[8]&0x01) != 0 && (pkt[8]&0xfe) == 0
				if !isCapsOnly {
					if onBlocked != nil {
						onBlocked(msgType)
					}
					continue
				}
			}
			if err := coalescer.WriteDirect(pkt); err != nil {
				return err
			}

		case msgQEMUExtendedKeyEvent:
			var pkt [12]byte
			pkt[0] = msgType
			if _, err := io.ReadFull(r, pkt[1:]); err != nil {
				return err
			}
			if !isWritable() {
				if onBlocked != nil {
					onBlocked(msgType)
				}
				continue
			}
			if tracker != nil {
				keysym := binary.BigEndian.Uint32(pkt[4:8])
				down := binary.BigEndian.Uint16(pkt[2:4]) != 0
				tracker.TrackKey(keysym, down)
			}
			if err := coalescer.WriteDirect(pkt[:]); err != nil {
				return err
			}

		case msgSetDesktopSize:
			var hdr [7]byte // pad(1) + w(2) + h(2) + numScreens(1) + pad(1)
			if _, err := io.ReadFull(r, hdr[:]); err != nil {
				return err
			}
			numScreens := int(hdr[5])
			pkt := make([]byte, 8+16*numScreens)
			pkt[0] = msgType
			copy(pkt[1:8], hdr[:])
			if numScreens > 0 {
				if _, err := io.ReadFull(r, pkt[8:]); err != nil {
					return err
				}
			}
			if !isWritable() {
				if onBlocked != nil {
					onBlocked(msgType)
				}
				continue
			}
			if err := coalescer.WriteDirect(pkt); err != nil {
				return err
			}

		default:
			// Fail-closed: reject unrecognized Client-to-Server RFB message types.
			return fmt.Errorf("unsupported RFB client message type %d", msgType)
		}
	}
}
