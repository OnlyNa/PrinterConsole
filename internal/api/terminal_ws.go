package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	gossh "golang.org/x/crypto/ssh"

	"printer-console/internal/security"
)

type terminalClientMsg struct {
	Type string `json:"type"`
	Data string `json:"data,omitempty"`
	Cols int    `json:"cols,omitempty"`
	Rows int    `json:"rows,omitempty"`
}

type terminalServerMsg struct {
	Type     string `json:"type"`
	Host     string `json:"host,omitempty"`
	SSHUser  string `json:"ssh_user,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Code     string `json:"code,omitempty"`
	Message  string `json:"message,omitempty"`
	Details  any    `json:"details,omitempty"`
}

func errorDetails(err error) any {
	var untrusted *security.HostKeyUntrustedError
	var mismatch *security.HostKeyMismatchError
	if errors.As(err, &untrusted) {
		return untrusted
	}
	if errors.As(err, &mismatch) {
		return mismatch
	}
	return nil
}

func parsePositiveQueryInt(r *http.Request, key string, fallback int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

func (s *Server) handleTerminalWebSocket(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("id")
	if _, err := s.svc.GetDevice(r.Context(), deviceID); err != nil {
		s.writeServiceError(w, r, err)
		return
	}

	sessionID := strings.TrimSpace(r.URL.Query().Get("session_id"))
	if sessionID == "" {
		sessionID = "term-" + uuid.NewString()[:8]
	}
	cols := parsePositiveQueryInt(r, "cols", 80)
	rows := parsePositiveQueryInt(r, "rows", 24)

	ws, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	ws.SetReadLimit(64 * 1024)

	var writeMu sync.Mutex
	sendJSON := func(msg terminalServerMsg) bool {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return ws.WriteJSON(msg) == nil
	}
	sendBinary := func(data []byte) bool {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return ws.WriteMessage(websocket.BinaryMessage, data) == nil
	}

	initCtx, initCancel := context.WithTimeout(r.Context(), 15*time.Second)
	pty, err := s.svc.OpenTerminalPTY(initCtx, deviceID, sessionID, cols, rows)
	initCancel()
	if err != nil {
		_ = sendJSON(terminalServerMsg{
			Type:    "error",
			Code:    classifyErrorCode(err),
			Message: err.Error(),
			Details: errorDetails(err),
		})
		return
	}

	if !sendJSON(terminalServerMsg{
		Type:    "ready",
		Host:    pty.Host,
		SSHUser: pty.SSHUser,
	}) {
		pty.Close("ws_write_failed", nil)
		return
	}

	connCtx, connCancel := context.WithCancel(r.Context())
	defer connCancel()

	var wg sync.WaitGroup

	// Keepalive ping pump
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-connCtx.Done():
				return
			case <-ticker.C:
				writeMu.Lock()
				_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
				pingErr := ws.WriteMessage(websocket.PingMessage, nil)
				writeMu.Unlock()
				if pingErr != nil {
					connCancel()
					return
				}
			}
		}
	}()

	// Remote PTY stdout/stderr -> WebSocket BinaryMessage pump
	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]byte, 16*1024)
		out := pty.Output()
		for {
			n, readErr := out.Read(buf)
			if n > 0 {
				if !sendBinary(buf[:n]) {
					connCancel()
					return
				}
			}
			if readErr != nil {
				if connCtx.Err() != nil {
					return
				}
				waitErr := pty.Wait()
				exitCode := 0
				exitMsg := ""
				if waitErr != nil {
					var ee *gossh.ExitError
					if errors.As(waitErr, &ee) {
						exitCode = ee.ExitStatus()
					} else {
						exitCode = -1
						exitMsg = waitErr.Error()
					}
				}
				pty.Close("remote_exit", waitErr)
				_ = sendJSON(terminalServerMsg{
					Type:     "exit",
					ExitCode: &exitCode,
					Message:  exitMsg,
				})
				writeMu.Lock()
				_ = ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
				_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "shell exited"))
				writeMu.Unlock()
				_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
				connCancel()
				return
			}
		}
	}()

	for {
		msgType, payload, err := ws.ReadMessage()
		if err != nil {
			break
		}
		if msgType == websocket.BinaryMessage {
			if len(payload) > 0 {
				if _, wErr := pty.Write(payload); wErr != nil {
					break
				}
			}
			continue
		}
		if msgType != websocket.TextMessage {
			continue
		}

		var req terminalClientMsg
		if err := json.Unmarshal(payload, &req); err != nil {
			_ = sendJSON(terminalServerMsg{
				Type:    "error",
				Code:    "bad_request",
				Message: "invalid terminal JSON payload",
			})
			continue
		}

		switch req.Type {
		case "input":
			if req.Data != "" {
				if _, wErr := pty.Write([]byte(req.Data)); wErr != nil {
					_ = sendJSON(terminalServerMsg{
						Type:    "error",
						Code:    "io_error",
						Message: wErr.Error(),
					})
				}
			}
		case "resize":
			if req.Cols > 0 && req.Rows > 0 {
				_ = pty.Resize(req.Cols, req.Rows)
			}
		case "ping":
			// No-op application-level keepalive.
		default:
			_ = sendJSON(terminalServerMsg{
				Type:    "error",
				Code:    "bad_request",
				Message: "unsupported terminal message type",
			})
		}
	}

	connCancel()
	pty.Close("client_disconnect", nil)
	wg.Wait()
}
