package proxy

import (
	"encoding/binary"
	"fmt"
	"io"
	"sync"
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
	secTypeNotify chan byte
}

func NewHandshakeObserver() *HandshakeObserver {
	return &HandshakeObserver{
		secTypeNotify: make(chan byte, 1),
	}
}

func (h *HandshakeObserver) ObserveServerBytes(p []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		return
	}
	h.buf = append(h.buf, p...)
	// Wait for 12-byte server version + 4-byte secType if RFB 3.3.
	if len(h.buf) >= 16 && string(h.buf[:12]) == "RFB 003.003\n" {
		sec := uint32(binary.BigEndian.Uint32(h.buf[12:16]))
		h.secTypeKnown = true
		h.secType = byte(sec)
		h.done = true
		select {
		case h.secTypeNotify <- byte(sec):
		default:
		}
	} else if len(h.buf) >= 12 && string(h.buf[:12]) != "RFB 003.003\n" {
		h.done = true
	}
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
		sec := <-hsObs.secTypeNotify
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
	var header [1]byte
	for {
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return err
		}
		msgType := header[0]
		switch msgType {
		case msgSetPixelFormat:
			pkt := make([]byte, 20)
			pkt[0] = msgType
			if _, err := io.ReadFull(r, pkt[1:]); err != nil {
				return err
			}
			if err := writeServer(pkt); err != nil {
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
			if err := writeServer(pkt); err != nil {
				return err
			}

		case msgFramebufferUpdateRequest, msgEnableContinuousUpdates:
			pkt := make([]byte, 10)
			pkt[0] = msgType
			if _, err := io.ReadFull(r, pkt[1:]); err != nil {
				return err
			}
			if err := writeServer(pkt); err != nil {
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
			if err := writeServer(pkt); err != nil {
				return err
			}

		case msgKeyEvent:
			pkt := make([]byte, 8)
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
			if err := writeServer(pkt); err != nil {
				return err
			}

		case msgPointerEvent:
			pkt := make([]byte, 6)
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
				x := binary.BigEndian.Uint16(pkt[2:4])
				y := binary.BigEndian.Uint16(pkt[4:6])
				tracker.TrackPointer(pkt[1], x, y)
			}
			if err := writeServer(pkt); err != nil {
				return err
			}

		case msgClientCutText:
			var hdr [7]byte // pad(3) + length(4)
			if _, err := io.ReadFull(r, hdr[:]); err != nil {
				return err
			}
			textLen := binary.BigEndian.Uint32(hdr[3:7])
			if textLen > 1<<20 {
				return fmt.Errorf("ClientCutText length %d exceeds 1MiB limit", textLen)
			}
			pkt := make([]byte, 8+int(textLen))
			pkt[0] = msgType
			copy(pkt[1:8], hdr[:])
			if textLen > 0 {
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
			if err := writeServer(pkt); err != nil {
				return err
			}

		case msgQEMUExtendedKeyEvent:
			pkt := make([]byte, 12)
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
			if err := writeServer(pkt); err != nil {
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
			if err := writeServer(pkt); err != nil {
				return err
			}

		default:
			// Fail-closed: reject unrecognized Client-to-Server RFB message types.
			return fmt.Errorf("unsupported RFB client message type %d", msgType)
		}
	}
}
