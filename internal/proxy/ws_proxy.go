package proxy

import (
	"context"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// wsStreamReader adapts incoming Gorilla WebSocket binary messages into a
// continuous io.Reader stream for RFB framing.
type wsStreamReader struct {
	ws  *websocket.Conn
	cur io.Reader
}

func (r *wsStreamReader) Read(p []byte) (int, error) {
	for {
		if r.cur == nil {
			msgType, reader, err := r.ws.NextReader()
			if err != nil {
				return 0, err
			}
			if msgType != websocket.BinaryMessage {
				// Ignore control/unexpected text messages without poisoning stream.
				continue
			}
			r.cur = reader
		}
		n, err := r.cur.Read(p)
		if err == io.EOF {
			r.cur = nil
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}

// ActiveSession represents a live browser VNC WebSocket session bound to a
// specific sessionID so ControlManager can revoke write access and release held inputs.
type ActiveSession struct {
	SessionID string
	DeviceID  string
	tracker   *InputTracker
	writeMu   sync.Mutex
	vncConn   net.Conn
	closed    atomic.Bool
}

func (s *ActiveSession) writeToVNC(data []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed.Load() {
		return io.ErrClosedPipe
	}
	_ = s.vncConn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err := s.vncConn.Write(data)
	return err
}

// ReleaseHeldInputs injects KeyUp/PointerUp packets to x11vnc when a lease is
// revoked, expired, or released, preventing stuck keys or mouse buttons.
func (s *ActiveSession) ReleaseHeldInputs() {
	if s.closed.Load() {
		return
	}
	msgs := s.tracker.BuildReleaseMessages()
	for _, m := range msgs {
		_ = s.writeToVNC(m)
	}
}

// BridgeSession runs bidirectional RFB forwarding between a browser WebSocket
// and an SSH-tunneled VNC net.Conn, enforcing server-side write authorization.
func BridgeSession(
	ctx context.Context,
	ws *websocket.Conn,
	vncConn net.Conn,
	deviceID string,
	sessionID string,
	isWritable func() bool,
	onBlocked func(msgType byte),
	register func(*ActiveSession),
	unregister func(*ActiveSession),
	log *slog.Logger,
) {
	sess := &ActiveSession{
		SessionID: sessionID,
		DeviceID:  deviceID,
		tracker:   NewInputTracker(),
		vncConn:   vncConn,
	}
	if register != nil {
		register(sess)
	}

	hsObs := NewHandshakeObserver()
	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)

	// Server -> Browser: stream RFB bytes transparently with bounded buffer.
	go func() {
		defer wg.Done()
		defer hsObs.Close()
		buf := make([]byte, 64*1024)
		for {
			n, err := vncConn.Read(buf)
			if n > 0 {
				hsObs.ObserveServerBytes(buf[:n])
				_ = ws.SetWriteDeadline(time.Now().Add(15 * time.Second))
				if wErr := ws.WriteMessage(websocket.BinaryMessage, buf[:n]); wErr != nil {
					errCh <- wErr
					return
				}
			}
			if err != nil {
				errCh <- err
				return
			}
		}
	}()

	// Browser -> Server: protocol-aware RFB gate blocking unauthorized inputs.
	go func() {
		defer wg.Done()
		r := &wsStreamReader{ws: ws}
		errCh <- ForwardClientRFB(r, sess.writeToVNC, isWritable, sess.tracker, hsObs, onBlocked)
	}()

	select {
	case <-ctx.Done():
	case err := <-errCh:
		if err != nil && log != nil {
			log.Debug("vnc proxy stream closed", "device_id", deviceID, "session_id", sessionID, "err", err)
		}
	}
	// Release held inputs while vncConn may still be open, then close sockets and wait
	// for both copy goroutines so zero goroutines or file descriptors leak.
	sess.ReleaseHeldInputs()
	sess.closed.Store(true)
	_ = vncConn.Close()
	_ = ws.Close()
	wg.Wait()
	if unregister != nil {
		unregister(sess)
	}
}
