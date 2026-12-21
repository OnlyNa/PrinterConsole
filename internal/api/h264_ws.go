package api

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"printer-console/internal/h264"
	"printer-console/internal/proxy"
)

type h264ClientMessage struct {
	Type   string `json:"type"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Mask   int    `json:"mask"`
	Keysym uint32 `json:"keysym"`
	Down   bool   `json:"down"`
	DeltaY int    `json:"deltaY"`
}

func clampUint16(v int) uint16 {
	if v < 0 {
		return 0
	}
	if v > 65535 {
		return 65535
	}
	return uint16(v)
}

func (s *Server) handleH264WebSocket(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("device_id")
	q := r.URL.Query()
	sessionID := q.Get("session_id")
	if sessionID == "" {
		sessionID = "h264-" + uuid.NewString()[:12]
	}

	var opts h264.CaptureOptions
	if rawFPS := q.Get("fps"); rawFPS != "" {
		if v, err := strconv.Atoi(rawFPS); err == nil {
			opts.FPS = v
		}
	}
	if rawBPS := q.Get("bps"); rawBPS != "" {
		if v, err := strconv.Atoi(rawBPS); err == nil {
			opts.Bitrate = v
		}
	}
	opts = opts.Normalize()

	ws, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	sessCtx, sessCancel := context.WithCancel(r.Context())
	defer sessCancel()

	var wsWriteMu sync.Mutex
	sendJSON := func(payload any) error {
		data, mErr := json.Marshal(payload)
		if mErr != nil {
			return mErr
		}
		wsWriteMu.Lock()
		defer wsWriteMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return ws.WriteMessage(websocket.TextMessage, data)
	}
	sendFrame := func(isKey bool, tsMs uint32, auData []byte) error {
		pkt := make([]byte, 5+len(auData))
		if isKey {
			pkt[0] = 1
		}
		binary.BigEndian.PutUint32(pkt[1:5], tsMs)
		copy(pkt[5:], auData)
		wsWriteMu.Lock()
		defer wsWriteMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return ws.WriteMessage(websocket.BinaryMessage, pkt)
	}

	// Lazy input-only RFB session (never sends FramebufferUpdateRequest -> 0 video traffic).
	var inputMu sync.Mutex
	var inputSess *proxy.RFBInputSession
	var inputRegistered bool
	ensureInputSession := func() *proxy.RFBInputSession {
		inputMu.Lock()
		defer inputMu.Unlock()
		if inputSess != nil {
			return inputSess
		}
		if sessCtx.Err() != nil {
			return nil
		}
		dialCtx, dialCancel := context.WithTimeout(sessCtx, 10*time.Second)
		conn, _, dialErr := s.svc.OpenWebVNCTunnel(dialCtx, deviceID)
		dialCancel()
		if dialErr != nil {
			return nil
		}
		rfbIn, _, _, initErr := proxy.NewRFBInputSession(conn, deviceID, sessionID)
		if initErr != nil {
			_ = conn.Close()
			return nil
		}
		if sessCtx.Err() != nil {
			rfbIn.Close()
			return nil
		}
		inputSess = rfbIn
		inputRegistered = true
		s.svc.RegisterWebSession(rfbIn.ActiveSession(), sessCancel)
		return inputSess
	}

	var bgWG sync.WaitGroup
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		_ = ensureInputSession()
	}()

	// Stream H.264 hardware-encoded frames from SSH -> Framer -> WebSocket.
	var readySent atomic.Bool
	streamStart := time.Now()
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		defer sessCancel()

		framer := h264.NewFramer(func(au h264.AccessUnit) error {
			if sessCtx.Err() != nil {
				return sessCtx.Err()
			}
			if !readySent.Swap(true) {
				if err := sendJSON(map[string]any{
					"type":    "ready",
					"codec":   au.Codec,
					"encoder": "mpph264enc",
					"fps":     opts.FPS,
				}); err != nil {
					return err
				}
			}
			tsMs := uint32(time.Since(streamStart).Milliseconds())
			return sendFrame(au.IsKey, tsMs, au.Data)
		})

		streamErr := s.svc.StreamH264(sessCtx, deviceID, opts, framer)
		if streamErr == nil {
			_ = framer.Flush()
		}
		if sessCtx.Err() == nil && streamErr != nil {
			code := "stream_closed"
			if !readySent.Load() || h264.IsUnavailableError(streamErr) {
				code = "h264_unavailable"
			}
			_ = sendJSON(map[string]any{
				"type":    "error",
				"code":    code,
				"message": streamErr.Error(),
			})
		}
	}()

	// Browser -> Server JSON input messages (lease-gated).
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		defer sessCancel()
		for {
			msgType, payload, readErr := ws.ReadMessage()
			if readErr != nil {
				return
			}
			if msgType != websocket.TextMessage {
				continue
			}
			var msg h264ClientMessage
			if json.Unmarshal(payload, &msg) != nil {
				continue
			}
			if !s.svc.Control().HasSessionWriteLease(deviceID, sessionID) {
				continue
			}
			in := ensureInputSession()
			if in == nil {
				continue
			}
			switch msg.Type {
			case "pointer":
				_ = in.SendPointer(byte(msg.Mask&0x7f), clampUint16(msg.X), clampUint16(msg.Y))
			case "key":
				_ = in.SendKey(msg.Keysym, msg.Down)
			case "wheel":
				if msg.DeltaY == 0 {
					continue
				}
				btnBit := byte(16) // button 5 (scroll down)
				if msg.DeltaY < 0 {
					btnBit = 8 // button 4 (scroll up)
				}
				baseMask := byte(msg.Mask & 0x7f)
				x := clampUint16(msg.X)
				y := clampUint16(msg.Y)
				_ = in.SendPointer(baseMask|btnBit, x, y)
				_ = in.SendPointer(baseMask, x, y)
			}
		}
	}()

	<-sessCtx.Done()
	_ = ws.Close()
	bgWG.Wait()

	inputMu.Lock()
	in := inputSess
	reg := inputRegistered
	inputSess = nil
	inputRegistered = false
	inputMu.Unlock()
	if in != nil {
		in.Close()
		if reg {
			s.svc.UnregisterWebSession(in.ActiveSession())
		}
	}
}
