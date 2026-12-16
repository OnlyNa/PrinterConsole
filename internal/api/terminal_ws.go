package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"printer-console/internal/security"
)

type terminalClientMsg struct {
	Type    string `json:"type"`
	ID      string `json:"id,omitempty"`
	Command string `json:"command,omitempty"`
}

type terminalServerMsg struct {
	Type       string `json:"type"`
	ID         string `json:"id,omitempty"`
	Command    string `json:"command,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Host       string `json:"host,omitempty"`
	SSHUser    string `json:"ssh_user,omitempty"`
	Stream     string `json:"stream,omitempty"`
	Line       string `json:"line,omitempty"`
	ExitCode   int    `json:"exit_code,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Cancelled  bool   `json:"cancelled,omitempty"`
	Code       string `json:"code,omitempty"`
	Message    string `json:"message,omitempty"`
	Error      string `json:"error,omitempty"`
	Details    any    `json:"details,omitempty"`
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

	ws, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()

	var writeMu sync.Mutex
	sendJSON := func(msg terminalServerMsg) bool {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return ws.WriteJSON(msg) == nil
	}

	initCtx, initCancel := context.WithTimeout(r.Context(), 15*time.Second)
	info, err := s.svc.ResolveTerminalInitialCwd(initCtx, deviceID)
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
		Type:    "init",
		Cwd:     info.InitialCwd,
		Host:    info.Host,
		SSHUser: info.SSHUser,
	}) {
		return
	}

	connCtx, connCancel := context.WithCancel(r.Context())
	defer connCancel()

	var (
		stateMu      sync.Mutex
		cwd          = info.InitialCwd
		running      bool
		activeCancel context.CancelFunc
		wg           sync.WaitGroup
	)

	go func() {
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

	for {
		var req terminalClientMsg
		if err := ws.ReadJSON(&req); err != nil {
			break
		}

		switch req.Type {
		case "cancel":
			stateMu.Lock()
			if activeCancel != nil {
				activeCancel()
			}
			stateMu.Unlock()

		case "exec":
			cmdID := strings.TrimSpace(req.ID)
			if cmdID == "" {
				cmdID = uuid.NewString()[:8]
			}

			stateMu.Lock()
			if running {
				stateMu.Unlock()
				_ = sendJSON(terminalServerMsg{
					Type:    "error",
					ID:      cmdID,
					Code:    "busy",
					Message: "上一条命令仍在运行，请先等待完成或点击停止",
				})
				continue
			}
			cmdCtx, cmdCancel := context.WithCancel(connCtx)
			running = true
			activeCancel = cmdCancel
			curCwd := cwd
			stateMu.Unlock()

			if !sendJSON(terminalServerMsg{
				Type:    "start",
				ID:      cmdID,
				Command: req.Command,
				Cwd:     curCwd,
			}) {
				cmdCancel()
				break
			}

			wg.Add(1)
			go func(id, command, workDir string, cCtx context.Context, cCancel context.CancelFunc) {
				defer wg.Done()
				defer cCancel()

				res, runErr := s.svc.RunTerminalCommand(cCtx, deviceID, sessionID, workDir, command, func(stream, line string) {
					_ = sendJSON(terminalServerMsg{
						Type:   "output",
						ID:     id,
						Stream: stream,
						Line:   line,
					})
				})

				stateMu.Lock()
				running = false
				activeCancel = nil
				if res.Cwd != "" {
					cwd = res.Cwd
				}
				nextCwd := cwd
				stateMu.Unlock()

				_ = sendJSON(terminalServerMsg{
					Type:       "exit",
					ID:         id,
					ExitCode:   res.ExitCode,
					Cwd:        nextCwd,
					DurationMs: res.DurationMs,
					Cancelled:  res.Cancelled,
					Code:       classifyErrorCode(runErr),
					Error:      errString(runErr),
					Details:    errorDetails(runErr),
				})
			}(cmdID, req.Command, curCwd, cmdCtx, cmdCancel)

		default:
			_ = sendJSON(terminalServerMsg{
				Type:    "error",
				Code:    "bad_request",
				Message: "unsupported terminal message type",
			})
		}
	}

	connCancel()
	stateMu.Lock()
	if activeCancel != nil {
		activeCancel()
	}
	stateMu.Unlock()
	wg.Wait()
}
