package proxy

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// RFBInputSession maintains an input-only RFB connection over SSH that never requests
// framebuffer updates (0 video bandwidth), while supporting pointer/key injection and
// automatic held-input release on lease revocation or disconnect.
type RFBInputSession struct {
	sess      *ActiveSession
	coalescer *pointerCoalescer
	drainWG   sync.WaitGroup
	closeOnce sync.Once
}

// NewRFBInputSession completes the RFB client handshake on conn (SecurityType=None,
// shared=true), extracts framebuffer geometry, and drains server bytes without sending
// FramebufferUpdateRequest.
func NewRFBInputSession(conn net.Conn, deviceID, sessionID string) (*RFBInputSession, int, int, error) {
	if conn == nil {
		return nil, 0, 0, fmt.Errorf("rfb input conn is nil")
	}

	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))

	var srvVer [12]byte
	if _, err := io.ReadFull(conn, srvVer[:]); err != nil {
		return nil, 0, 0, fmt.Errorf("read RFB server version: %w", err)
	}
	verStr := string(srvVer[:])
	replyVer := "RFB 003.008\n"
	switch verStr {
	case "RFB 003.003\n":
		replyVer = "RFB 003.003\n"
	case "RFB 003.007\n":
		replyVer = "RFB 003.007\n"
	}
	if _, err := conn.Write([]byte(replyVer)); err != nil {
		return nil, 0, 0, fmt.Errorf("write RFB client version: %w", err)
	}

	if replyVer == "RFB 003.003\n" {
		var sec [4]byte
		if _, err := io.ReadFull(conn, sec[:]); err != nil {
			return nil, 0, 0, fmt.Errorf("read RFB 3.3 security type: %w", err)
		}
		secType := binary.BigEndian.Uint32(sec[:])
		if secType != 1 {
			return nil, 0, 0, fmt.Errorf("unsupported RFB 3.3 security type %d", secType)
		}
	} else {
		var nTypes [1]byte
		if _, err := io.ReadFull(conn, nTypes[:]); err != nil {
			return nil, 0, 0, fmt.Errorf("read RFB security type count: %w", err)
		}
		if nTypes[0] == 0 {
			reason := readRFBReason(conn)
			return nil, 0, 0, fmt.Errorf("RFB handshake rejected: %s", reason)
		}
		types := make([]byte, int(nTypes[0]))
		if _, err := io.ReadFull(conn, types); err != nil {
			return nil, 0, 0, fmt.Errorf("read RFB security types: %w", err)
		}
		hasNone := false
		for _, t := range types {
			if t == 1 {
				hasNone = true
				break
			}
		}
		if !hasNone {
			return nil, 0, 0, fmt.Errorf("RFB server does not offer SecurityType None (%v)", types)
		}
		if _, err := conn.Write([]byte{1}); err != nil {
			return nil, 0, 0, fmt.Errorf("select RFB SecurityType None: %w", err)
		}
		if replyVer == "RFB 003.008\n" {
			var secRes [4]byte
			if _, err := io.ReadFull(conn, secRes[:]); err != nil {
				return nil, 0, 0, fmt.Errorf("read RFB SecurityResult: %w", err)
			}
			if binary.BigEndian.Uint32(secRes[:]) != 0 {
				reason := readRFBReason(conn)
				return nil, 0, 0, fmt.Errorf("RFB SecurityResult failed: %s", reason)
			}
		}
	}

	// ClientInit: shared = 1 so existing viewers are not disconnected.
	if _, err := conn.Write([]byte{1}); err != nil {
		return nil, 0, 0, fmt.Errorf("write RFB ClientInit: %w", err)
	}

	var srvInit [24]byte
	if _, err := io.ReadFull(conn, srvInit[:]); err != nil {
		return nil, 0, 0, fmt.Errorf("read RFB ServerInit: %w", err)
	}
	width := int(binary.BigEndian.Uint16(srvInit[0:2]))
	height := int(binary.BigEndian.Uint16(srvInit[2:4]))
	nameLen := int(binary.BigEndian.Uint32(srvInit[20:24]))
	if nameLen > 0 && nameLen <= 4096 {
		nameBuf := make([]byte, nameLen)
		if _, err := io.ReadFull(conn, nameBuf); err != nil {
			return nil, 0, 0, fmt.Errorf("read RFB desktop name: %w", err)
		}
	}

	_ = conn.SetDeadline(time.Time{})

	sess := &ActiveSession{
		SessionID: sessionID,
		DeviceID:  deviceID,
		tracker:   NewInputTracker(),
		vncConn:   conn,
	}
	r := &RFBInputSession{
		sess:      sess,
		coalescer: newPointerCoalescer(sess.writeToVNC, pointerCoalesceInterval),
	}
	r.drainWG.Add(1)
	go func() {
		defer r.drainWG.Done()
		_, _ = io.Copy(io.Discard, conn)
	}()

	return r, width, height, nil
}

func readRFBReason(r io.Reader) string {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return "unknown"
	}
	n := binary.BigEndian.Uint32(lenBuf[:])
	if n == 0 || n > 1024 {
		return "unknown"
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "unknown"
	}
	return string(buf)
}

func (r *RFBInputSession) ActiveSession() *ActiveSession {
	return r.sess
}

func (r *RFBInputSession) SendPointer(mask byte, x, y uint16) error {
	r.sess.tracker.TrackPointer(mask, x, y)
	var pkt [6]byte
	pkt[0] = msgPointerEvent
	pkt[1] = mask
	binary.BigEndian.PutUint16(pkt[2:4], x)
	binary.BigEndian.PutUint16(pkt[4:6], y)
	return r.coalescer.WritePointer(pkt)
}

func (r *RFBInputSession) SendKey(keysym uint32, down bool) error {
	r.sess.tracker.TrackKey(keysym, down)
	var pkt [8]byte
	pkt[0] = msgKeyEvent
	if down {
		pkt[1] = 1
	}
	binary.BigEndian.PutUint32(pkt[4:8], keysym)
	return r.coalescer.WriteDirect(pkt[:])
}

func (r *RFBInputSession) Close() {
	r.closeOnce.Do(func() {
		r.coalescer.Close()
		r.sess.ReleaseHeldInputs()
		r.sess.closed.Store(true)
		_ = r.sess.vncConn.Close()
		r.drainWG.Wait()
	})
}
