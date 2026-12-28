package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"printer-console/internal/application"
	"printer-console/internal/audit"
	"printer-console/internal/config"
	"printer-console/internal/control"
	"printer-console/internal/device"
	"printer-console/internal/discovery"
	"printer-console/internal/proxy"
	"printer-console/internal/security"
	"printer-console/internal/storage"
	vncpkg "printer-console/internal/vnc"
)

type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

type ErrorResponse struct {
	Error     ErrorBody `json:"error"`
	RequestID string    `json:"request_id"`
}

// Server wires HTTP REST, WebSocket VNC proxy, WebSocket event hub, MCP endpoint,
// and embedded frontend assets into one local-first HTTP handler.
type Server struct {
	cfg        config.Config
	svc        *application.Service
	mcpH       http.Handler
	mcpEnabled atomic.Bool
	webFS      fs.FS
	log        *slog.Logger
	upgrader   websocket.Upgrader
}

func NewServer(cfg config.Config, svc *application.Service, mcpHandler http.Handler, webFS fs.FS, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	s := &Server{
		cfg:   cfg,
		svc:   svc,
		mcpH:  mcpHandler,
		webFS: webFS,
		log:   log,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  64 * 1024,
			WriteBufferSize: 64 * 1024,
			CheckOrigin: func(r *http.Request) bool {
				return security.IsAllowedOrigin(r, cfg.AllowLAN)
			},
		},
	}
	s.mcpEnabled.Store(svc.GetMCPEnabled(context.Background()))
	return s
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.registerFirmware(mux)

	mux.HandleFunc("GET /api/v1/health", s.handleHealth)

	mux.HandleFunc("GET /api/v1/devices", s.handleListDevices)
	mux.HandleFunc("POST /api/v1/devices", s.handleCreateDevice)
	mux.HandleFunc("GET /api/v1/devices/{id}", s.handleGetDevice)
	mux.HandleFunc("PUT /api/v1/devices/{id}", s.handleUpdateDevice)
	mux.HandleFunc("DELETE /api/v1/devices/{id}", s.handleDeleteDevice)

	mux.HandleFunc("POST /api/v1/devices/{id}/test", s.handleTestDevice)
	mux.HandleFunc("POST /api/v1/devices/{id}/connect", s.handleConnectDevice)
	mux.HandleFunc("POST /api/v1/devices/{id}/disconnect", s.handleDisconnectDevice)
	mux.HandleFunc("POST /api/v1/devices/{id}/refresh-address", s.handleRefreshDeviceAddress)

	mux.HandleFunc("GET /api/v1/devices/{id}/vnc/status", s.handleVNCStatus)
	mux.HandleFunc("POST /api/v1/devices/{id}/vnc/install", s.handleVNCInstall)
	mux.HandleFunc("POST /api/v1/devices/{id}/vnc/start", s.handleVNCStart)
	mux.HandleFunc("POST /api/v1/devices/{id}/vnc/restart", s.handleVNCRestart)
	mux.HandleFunc("POST /api/v1/devices/{id}/vnc/stop", s.handleVNCStop)

	mux.HandleFunc("GET /api/v1/devices/{id}/screen/info", s.handleScreenInfo)
	mux.HandleFunc("GET /api/v1/devices/{id}/screen/screenshot", s.handleScreenshot)
	mux.HandleFunc("GET /api/v1/devices/{id}/logs", s.handleListDeviceLogs)
	mux.HandleFunc("GET /api/v1/devices/{id}/logs/export", s.handleExportDeviceLogs)
	mux.HandleFunc("GET /api/v1/devices/{id}/logs/preview", s.handlePreviewDeviceLogFile)
	mux.HandleFunc("GET /api/v1/devices/{id}/logs/file", s.handleDownloadDeviceLogFile)
	mux.HandleFunc("GET /api/v1/devices/{id}/gcode/console", s.handleGcodeConsole)
	mux.HandleFunc("GET /api/v1/devices/{id}/gcode/store", s.handleGcodeStore)
	mux.HandleFunc("POST /api/v1/devices/{id}/gcode/execute", s.handleGcodeExecute)
	mux.HandleFunc("POST /api/v1/devices/{id}/gcode/emergency-stop", s.handleGcodeEmergencyStop)
	mux.HandleFunc("GET /api/v1/devices/{id}/power/overview", s.handleDevicePowerOverview)
	mux.HandleFunc("POST /api/v1/devices/{id}/power/action", s.handleDevicePowerAction)
	mux.HandleFunc("GET /api/v1/devices/{id}/cameras", s.handleListDeviceCameras)
	mux.HandleFunc("GET /api/v1/devices/{id}/camera/stream", s.handleDeviceCameraStream)
	mux.HandleFunc("GET /api/v1/devices/{id}/camera/snapshot", s.handleDeviceCameraSnapshot)
	mux.HandleFunc("GET /api/v1/gcode/presets", s.handleListGcodePresets)
	mux.HandleFunc("POST /api/v1/gcode/presets", s.handleCreateGcodePreset)
	mux.HandleFunc("PUT /api/v1/gcode/presets/{preset_id}", s.handleUpdateGcodePreset)
	mux.HandleFunc("DELETE /api/v1/gcode/presets/{preset_id}", s.handleDeleteGcodePreset)

	mux.HandleFunc("POST /api/v1/devices/{id}/control/acquire", s.handleControlAcquire)
	mux.HandleFunc("POST /api/v1/devices/{id}/control/release", s.handleControlRelease)
	mux.HandleFunc("POST /api/v1/devices/{id}/control/renew", s.handleControlRenew)
	mux.HandleFunc("POST /api/v1/devices/{id}/control/revoke", s.handleControlRevoke)

	mux.HandleFunc("GET /api/v1/ssh/known-hosts", s.handleListKnownHosts)
	mux.HandleFunc("POST /api/v1/ssh/known-hosts/trust", s.handleTrustKnownHost)
	mux.HandleFunc("DELETE /api/v1/ssh/known-hosts", s.handleDeleteKnownHost)

	mux.HandleFunc("GET /api/v1/discovery/status", s.handleMoonrakerStatus)
	mux.HandleFunc("GET /api/v1/discovery/devices", s.handleListDiscoveredDevices)
	mux.HandleFunc("GET /api/v1/discovery/interfaces", s.handleListDiscoveryInterfaces)
	mux.HandleFunc("POST /api/v1/discovery/refresh", s.handleRefreshDiscovery)
	mux.HandleFunc("GET /api/v1/discovery/config", s.handleGetDiscoveryConfig)
	mux.HandleFunc("PUT /api/v1/discovery/config", s.handleUpdateDiscoveryConfig)
	mux.HandleFunc("POST /api/v1/discovery/devices/{discovery_id}/authorize", s.handleAuthorizeDiscoveredDevice)
	mux.HandleFunc("POST /api/v1/discovery/devices/{discovery_id}/update-address", s.handleUpdateDiscoveredDeviceAddress)

	mux.HandleFunc("GET /api/v1/discovery/subnets", s.handleDiscoverySubnets)
	mux.HandleFunc("POST /api/v1/discovery/scan", s.handleDiscoveryStart)
	mux.HandleFunc("GET /api/v1/discovery/{task_id}", s.handleDiscoveryGet)
	mux.HandleFunc("DELETE /api/v1/discovery/{task_id}", s.handleDiscoveryCancel)

	mux.HandleFunc("GET /api/v1/audit", s.handleListAudit)
	mux.HandleFunc("GET /api/v1/audit/export", s.handleExportAudit)
	mux.HandleFunc("GET /api/v1/settings/mcp", s.handleMCPInfo)
	mux.HandleFunc("PUT /api/v1/settings/mcp", s.handleUpdateMCP)
	mux.HandleFunc("POST /api/v1/settings/mcp/reveal", s.handleRevealMCPToken)
	mux.HandleFunc("POST /api/v1/settings/mcp/rotate", s.handleRotateMCPToken)
	mux.HandleFunc("POST /api/v1/settings/mcp/revoke", s.handleRevokeMCPToken)
	mux.HandleFunc("GET /api/v1/settings/credentials", s.handleGetDefaultCredentials)
	mux.HandleFunc("GET /api/v1/settings/credentials/impact", s.handleGetDefaultCredentialsImpact)
	mux.HandleFunc("PUT /api/v1/settings/credentials", s.handleUpdateDefaultCredentials)

	mux.HandleFunc("GET /ws/v1/vnc/{device_id}", s.handleVNCWebSocket)
	mux.HandleFunc("GET /ws/v1/events", s.handleEventsWebSocket)
	mux.HandleFunc("GET /ws/v1/devices/{id}/terminal", s.handleTerminalWebSocket)

	if s.mcpH != nil {
		mux.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !s.mcpEnabled.Load() {
				s.writeError(w, r, http.StatusForbidden, "mcp_disabled", "AI MCP access is currently disabled in settings", nil)
				return
			}
			s.mcpH.ServeHTTP(w, r)
		}))
	}

	if s.webFS != nil {
		staticSrv := newEmbeddedStaticServer(s.webFS)
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/ws/") || r.URL.Path == "/mcp" {
				s.writeError(w, r, http.StatusNotFound, "not_found", "endpoint not found", nil)
				return
			}
			staticSrv.serve(w, r)
		})
	}

	return security.LocalHTTPGuard(s.cfg.AllowLAN, mux)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"time":   time.Now().UTC(),
	})
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	list, err := s.svc.ListDevices(r.Context())
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"devices": list})
}

func (s *Server) handleCreateDevice(w http.ResponseWriter, r *http.Request) {
	var in device.DeviceInput
	if err := decodeJSON(r, &in); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	view, err := s.svc.CreateDevice(r.Context(), in)
	if err != nil {
		var conflictErr *application.DeviceConflictError
		if errors.As(err, &conflictErr) {
			s.writeServiceError(w, r, err)
			return
		}
		s.writeError(w, r, http.StatusBadRequest, "validation_error", err.Error(), nil)
		return
	}
	s.writeJSON(w, http.StatusCreated, view)
}

func (s *Server) handleGetDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	view, err := s.svc.GetDevice(r.Context(), id)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleUpdateDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in device.DeviceInput
	if err := decodeJSON(r, &in); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	view, err := s.svc.UpdateDevice(r.Context(), id, in)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.svc.DeleteDevice(r.Context(), id); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleTestDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	st, err := s.svc.TestConnection(ctx, id)
	if err != nil && errors.Is(err, storage.ErrNotFound) {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"status": st,
		"ok":     err == nil,
		"error":  errString(err),
	})
}

func (s *Server) handleConnectDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	st, err := s.svc.ConnectDevice(ctx, id, "web", "web-operator")
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			s.writeServiceError(w, r, err)
			return
		}
		s.writeJSON(w, http.StatusConflict, map[string]any{
			"status": st,
			"error": ErrorBody{
				Code:    classifyErrorCode(err),
				Message: err.Error(),
				Details: st.HostKeyChallenge,
			},
		})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"status": st})
}

func (s *Server) handleDisconnectDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		SessionID string `json:"session_id"`
	}
	_ = decodeJSONOptional(r, &req)
	st, err := s.svc.DisconnectDevice(r.Context(), id, req.SessionID, "web", "web-operator")
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"status": st})
}

func (s *Server) handleVNCStatus(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	info, err := s.svc.GetVNCStatus(ctx, id)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleVNCInstall(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Authorized   bool   `json:"authorized"`
		SudoPassword string `json:"sudo_password"`
		Async        bool   `json:"async"`
	}
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	if !req.Authorized {
		s.writeError(w, r, http.StatusBadRequest, "consent_required", "explicit user authorization is required to install x11vnc", nil)
		return
	}
	if req.Async {
		st, err := s.svc.StartInstallVNCAsync(r.Context(), id, req.SudoPassword)
		if err != nil {
			s.writeServiceError(w, r, err)
			return
		}
		s.writeJSON(w, http.StatusAccepted, map[string]any{"status": st, "async": true})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	st, err := s.svc.InstallVNC(ctx, id, req.SudoPassword)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"status": st})
}

func (s *Server) handleVNCStart(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	st, err := s.svc.StartVNC(ctx, id)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"status": st})
}

func (s *Server) handleVNCRestart(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	st, err := s.svc.RestartVNC(ctx, id)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"status": st})
}

func (s *Server) handleVNCStop(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := s.svc.StopManagedVNC(ctx, id); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"stopped": true})
}

func (s *Server) handleScreenInfo(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	info, err := s.svc.GetScreenInfo(ctx, id)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleScreenshot(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "png"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	shot, err := s.svc.GetScreenshot(ctx, id, format, "web", "web-operator")
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	mime := "image/png"
	if shot.Format == "jpeg" {
		mime = "image/jpeg"
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Frame-Id", shot.FrameID)
	w.Header().Set("X-Screen-Width", strconv.Itoa(shot.Width))
	w.Header().Set("X-Screen-Height", strconv.Itoa(shot.Height))
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s.%s"`, id, shot.FrameID, shot.Format))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(shot.Data)
}

func (s *Server) handleListDeviceLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	files, err := s.svc.ListDeviceLogs(ctx, id)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"files": files,
		"export_scopes": []string{
			"full",
			"recent",
			"logs_only",
		},
	})
}

func (s *Server) handleExportDeviceLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	scope := r.URL.Query().Get("scope")

	tmp, err := os.CreateTemp("", "printer-console-log-*.zip")
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "internal_error", err.Error(), nil)
		return
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()

	ctx, cancel := context.WithTimeout(r.Context(), 180*time.Second)
	defer cancel()
	filename, _, err := s.svc.ExportDeviceLogsZip(ctx, id, scope, tmp)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}

	info, statErr := tmp.Stat()
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "internal_error", err.Error(), nil)
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	if statErr == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, tmp)
}

func (s *Server) handlePreviewDeviceLogFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	relPath := r.URL.Query().Get("path")
	if strings.TrimSpace(relPath) == "" {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", "query parameter path is required", nil)
		return
	}
	tailLines, _ := strconv.Atoi(r.URL.Query().Get("tail_lines"))
	maxBytes, _ := strconv.ParseInt(r.URL.Query().Get("max_bytes"), 10, 64)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	res, err := s.svc.PreviewDeviceLogFile(ctx, id, relPath, tailLines, maxBytes)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDownloadDeviceLogFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	relPath := r.URL.Query().Get("path")
	if strings.TrimSpace(relPath) == "" {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", "query parameter path is required", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	// Stream single logs through a temp file so remote errors return proper JSON error codes.
	tmp, err := os.CreateTemp("", "printer-console-logfile-*")
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, "internal_error", err.Error(), nil)
		return
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()
	filename, err := s.svc.StreamDeviceLogFile(ctx, id, relPath, tmp)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	info, statErr := tmp.Stat()
	_, _ = tmp.Seek(0, io.SeekStart)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	if statErr == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, tmp)
}

func (s *Server) handleGcodeConsole(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	state, err := s.svc.GetGcodeConsoleState(r.Context(), id)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, state)
}

func (s *Server) handleGcodeStore(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	count := 100
	if rawCount := strings.TrimSpace(r.URL.Query().Get("count")); rawCount != "" {
		if parsed, err := strconv.Atoi(rawCount); err == nil {
			count = parsed
		}
	}
	entries, err := s.svc.GetGcodeStore(r.Context(), id, count)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"store": entries})
}

func (s *Server) handleGcodeExecute(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Script   string `json:"script"`
		ClientID string `json:"client_id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	clientID := strings.TrimSpace(req.ClientID)
	if clientID == "" {
		clientID = "web-console"
	}
	res, err := s.svc.ExecuteGcode(r.Context(), id, clientID, req.Script)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGcodeEmergencyStop(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Confirmed bool   `json:"confirmed"`
		ClientID  string `json:"client_id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	if !req.Confirmed {
		s.writeError(w, r, http.StatusBadRequest, "confirmation_required", "emergency stop requires confirmed=true", nil)
		return
	}
	clientID := strings.TrimSpace(req.ClientID)
	if clientID == "" {
		clientID = "web-console"
	}
	if err := s.svc.EmergencyStopGcode(r.Context(), id, clientID); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDevicePowerOverview(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	overview, err := s.svc.GetDevicePowerOverview(r.Context(), id)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, overview)
}

func (s *Server) handleDevicePowerAction(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Action    string `json:"action"`
		Service   string `json:"service"`
		Confirmed bool   `json:"confirmed"`
		ClientID  string `json:"client_id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	if !req.Confirmed {
		s.writeError(w, r, http.StatusBadRequest, "confirmation_required", "power action requires confirmed=true", nil)
		return
	}
	clientID := strings.TrimSpace(req.ClientID)
	if clientID == "" {
		clientID = "web-console"
	}
	res, err := s.svc.ExecuteDevicePowerAction(r.Context(), id, clientID, application.DevicePowerActionInput{
		Action:  application.PowerActionType(req.Action),
		Service: req.Service,
	})
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListGcodePresets(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.URL.Query().Get("device_id"))
	presets, err := s.svc.ListGcodePresets(r.Context(), deviceID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"presets": presets})
}

func (s *Server) handleCreateGcodePreset(w http.ResponseWriter, r *http.Request) {
	var in application.GcodePresetInput
	if err := decodeJSON(r, &in); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	rec, err := s.svc.CreateGcodePreset(r.Context(), "web-console", in)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) handleUpdateGcodePreset(w http.ResponseWriter, r *http.Request) {
	presetID := r.PathValue("preset_id")
	var in application.GcodePresetInput
	if err := decodeJSON(r, &in); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	rec, err := s.svc.UpdateGcodePreset(r.Context(), "web-console", presetID, in)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleDeleteGcodePreset(w http.ResponseWriter, r *http.Request) {
	presetID := r.PathValue("preset_id")
	if err := s.svc.DeleteGcodePreset(r.Context(), "web-console", presetID); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleControlAcquire(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		SessionID string `json:"session_id"`
		ClientID  string `json:"client_id"`
		Takeover  bool   `json:"takeover"`
	}
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	if req.SessionID == "" {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", "session_id is required", nil)
		return
	}
	if req.ClientID == "" {
		req.ClientID = "web-operator"
	}
	lease, err := s.svc.AcquireControl(r.Context(), id, control.OwnerWeb, req.SessionID, req.ClientID, req.Takeover)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"lease": lease})
}

func (s *Server) handleControlRelease(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		SessionID string `json:"session_id"`
		LeaseID   string `json:"lease_id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	if err := s.svc.ReleaseControl(id, req.LeaseID, control.OwnerWeb, req.SessionID); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"released": true})
}

func (s *Server) handleControlRenew(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		SessionID string `json:"session_id"`
		LeaseID   string `json:"lease_id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	if req.SessionID == "" {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", "session_id is required", nil)
		return
	}
	lease, err := s.svc.RenewControl(id, req.LeaseID, control.OwnerWeb, req.SessionID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"lease": lease})
}

func (s *Server) handleControlRevoke(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	revoked := s.svc.RevokeControl(id, "web-operator", "human operator revoked control")
	st := s.svc.GetDeviceStatus(id)
	s.writeJSON(w, http.StatusOK, map[string]any{
		"revoked": revoked,
		"status":  st,
	})
}

func (s *Server) handleListKnownHosts(w http.ResponseWriter, r *http.Request) {
	list, err := s.svc.ListKnownHosts(r.Context())
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"known_hosts": list})
}

func (s *Server) handleTrustKnownHost(w http.ResponseWriter, r *http.Request) {
	var rec security.KnownHostRecord
	if err := decodeJSON(r, &rec); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	if rec.HostPort == "" || rec.PublicKeyBase64 == "" || rec.FingerprintSHA256 == "" {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", "host_port, fingerprint_sha256 and public_key_base64 are required", nil)
		return
	}
	if err := s.svc.TrustHostKey(r.Context(), rec); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"trusted": true, "host_port": rec.HostPort})
}

func (s *Server) handleDeleteKnownHost(w http.ResponseWriter, r *http.Request) {
	hostPort := r.URL.Query().Get("host_port")
	if hostPort == "" {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", "host_port query parameter is required", nil)
		return
	}
	if err := s.svc.DeleteKnownHost(r.Context(), hostPort); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleMoonrakerStatus(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, s.svc.GetMoonrakerStatus())
}

func (s *Server) handleListDiscoveredDevices(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]any{
		"devices": s.svc.ListDiscoveredDevices(),
		"status":  s.svc.GetMoonrakerStatus(),
	})
}

func (s *Server) handleListDiscoveryInterfaces(w http.ResponseWriter, r *http.Request) {
	ifaces, err := s.svc.ListDiscoveryInterfaces()
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"interfaces": ifaces})
}

func (s *Server) handleRefreshDiscovery(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.RefreshMoonrakerDiscovery(r.Context()); err != nil {
		s.writeError(w, r, http.StatusConflict, "discovery_unavailable", err.Error(), nil)
		return
	}
	s.writeJSON(w, http.StatusAccepted, map[string]any{
		"refreshing": true,
		"status":     s.svc.GetMoonrakerStatus(),
	})
}

func (s *Server) handleGetDiscoveryConfig(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, s.svc.GetDiscoveryConfig())
}

func (s *Server) handleUpdateDiscoveryConfig(w http.ResponseWriter, r *http.Request) {
	var cfg discovery.DiscoveryConfig
	if err := decodeJSON(r, &cfg); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	updated, err := s.svc.UpdateDiscoveryConfig(r.Context(), cfg)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleAuthorizeDiscoveredDevice(w http.ResponseWriter, r *http.Request) {
	discID := r.PathValue("discovery_id")
	var overrides device.DeviceInput
	_ = decodeJSONOptional(r, &overrides)
	view, err := s.svc.AuthorizeDiscoveredDevice(r.Context(), discID, &overrides)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, view)
}

func (s *Server) handleUpdateDiscoveredDeviceAddress(w http.ResponseWriter, r *http.Request) {
	discID := r.PathValue("discovery_id")
	var req struct {
		TargetDeviceID string `json:"target_device_id"`
	}
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.TargetDeviceID) == "" {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", "target_device_id is required", nil)
		return
	}
	view, err := s.svc.UpdateDeviceAddressFromDiscovery(r.Context(), discID, strings.TrimSpace(req.TargetDeviceID))
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleRefreshDeviceAddress(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	view, rec, err := s.svc.RefreshDeviceAddress(ctx, id)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"device":     view,
		"discovered": rec,
	})
}

func (s *Server) handleDiscoverySubnets(w http.ResponseWriter, r *http.Request) {
	subnets, err := s.svc.ListLocalSubnets()
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"subnets": subnets})
}

func (s *Server) handleDiscoveryStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CIDR    string `json:"cidr"`
		SSHPort int    `json:"ssh_port"`
	}
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	task, err := s.svc.StartDiscoveryScan(req.CIDR, req.SSHPort)
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid_cidr", err.Error(), nil)
		return
	}
	s.writeJSON(w, http.StatusAccepted, task)
}

func (s *Server) handleDiscoveryGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("task_id")
	task, ok := s.svc.GetDiscoveryTask(id)
	if !ok {
		s.writeError(w, r, http.StatusNotFound, "not_found", "scan task not found", nil)
		return
	}
	s.writeJSON(w, http.StatusOK, task)
}

func (s *Server) handleDiscoveryCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("task_id")
	ok := s.svc.CancelDiscoveryTask(id)
	if !ok {
		s.writeError(w, r, http.StatusNotFound, "not_found", "scan task not found or already finished", nil)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
}

func parseAuditQueryFromRequest(r *http.Request) (storage.AuditQuery, int, int) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	pageSize, _ := strconv.Atoi(q.Get("page_size"))
	if pageSize <= 0 {
		pageSize, _ = strconv.Atoi(q.Get("limit"))
	}
	if pageSize <= 0 {
		pageSize = 50
	}
	if pageSize > 500 {
		pageSize = 500
	}
	actor := strings.TrimSpace(q.Get("actor_type"))
	if actor == "" {
		actor = strings.TrimSpace(q.Get("actor"))
	}
	return storage.AuditQuery{
		DeviceID:  strings.TrimSpace(q.Get("device_id")),
		Action:    strings.TrimSpace(q.Get("action")),
		ActorType: actor,
		Result:    strings.TrimSpace(q.Get("result")),
		Query:     strings.TrimSpace(q.Get("q")),
		Since:     strings.TrimSpace(q.Get("since")),
		Until:     strings.TrimSpace(q.Get("until")),
		Limit:     pageSize,
		Offset:    (page - 1) * pageSize,
	}, page, pageSize
}

func redactAuditRecords(logs []storage.AuditRecord) {
	for i := range logs {
		logs[i].ParamsSummary = audit.RedactText(logs[i].ParamsSummary)
		logs[i].ErrorMsg = audit.RedactText(logs[i].ErrorMsg)
	}
}

func (s *Server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	query, page, pageSize := parseAuditQueryFromRequest(r)
	logs, total, err := s.svc.QueryAuditLogs(r.Context(), query)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	redactAuditRecords(logs)
	s.writeJSON(w, http.StatusOK, map[string]any{
		"audit_logs": logs,
		"total":      total,
		"page":       page,
		"page_size":  pageSize,
	})
}

func (s *Server) handleExportAudit(w http.ResponseWriter, r *http.Request) {
	query, _, _ := parseAuditQueryFromRequest(r)
	query.Offset = 0
	query.Limit = 1000
	logs, total, err := s.svc.QueryAuditLogs(r.Context(), query)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	redactAuditRecords(logs)

	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="audit-logs.csv"`)
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"id", "timestamp", "actor_type", "client_id", "device_id", "action", "params_summary", "result", "error_msg"})
		for _, rec := range logs {
			_ = cw.Write([]string{
				strconv.FormatInt(rec.ID, 10),
				rec.Timestamp.UTC().Format(time.RFC3339),
				rec.ActorType,
				rec.ClientID,
				rec.DeviceID,
				rec.Action,
				rec.ParamsSummary,
				rec.Result,
				rec.ErrorMsg,
			})
		}
		cw.Flush()
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="audit-logs.json"`)
	s.writeJSON(w, http.StatusOK, map[string]any{
		"audit_logs":  logs,
		"total":       total,
		"exported_at": time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) buildMCPInfoPayload(r *http.Request) map[string]any {
	listenAddr := s.cfg.ListenAddr
	if r.Host != "" {
		listenAddr = r.Host
	}
	endpoint := "http://" + listenAddr + "/mcp"
	adapterName := "printer-console-mcp-adapter-linux-amd64"
	if runtime.GOOS == "windows" {
		adapterName = "printer-console-mcp-adapter-windows-amd64.exe"
	}
	adapterPath := adapterName
	if exe, err := os.Executable(); err == nil {
		adapterPath = filepath.Join(filepath.Dir(exe), adapterName)
	}
	masked := s.svc.GetMCPTokenMasked()
	hasToken := s.svc.GetMCPToken() != ""
	return map[string]any{
		"enabled":      s.mcpEnabled.Load(),
		"endpoint":     endpoint,
		"server_url":   "http://" + listenAddr,
		"token_masked": masked,
		"has_token":    hasToken,
		"header_name":  "Authorization",
		"header_hint":  "Bearer <token>",
		"adapter_path": adapterPath,
	}
}

func (s *Server) handleMCPInfo(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, s.buildMCPInfoPayload(r))
}

func (s *Server) handleRevealMCPToken(w http.ResponseWriter, r *http.Request) {
	tok, err := s.svc.RevealMCPToken(r.Context())
	if err != nil {
		s.writeError(w, r, http.StatusConflict, "mcp_token_unavailable", err.Error(), nil)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"token": tok})
}

func (s *Server) handleRotateMCPToken(w http.ResponseWriter, r *http.Request) {
	if _, err := s.svc.RotateMCPToken(r.Context()); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, s.buildMCPInfoPayload(r))
}

func (s *Server) handleRevokeMCPToken(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.RevokeMCPToken(r.Context()); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, s.buildMCPInfoPayload(r))
}

func (s *Server) handleUpdateMCP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	if err := s.svc.SetMCPEnabled(r.Context(), req.Enabled); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.mcpEnabled.Store(req.Enabled)
	s.handleMCPInfo(w, r)
}

func (s *Server) handleGetDefaultCredentials(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, s.svc.GetDefaultCredentials(r.Context()))
}

func (s *Server) handleGetDefaultCredentialsImpact(w http.ResponseWriter, r *http.Request) {
	impact, err := s.svc.GetDefaultCredentialsImpact(r.Context())
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, impact)
}

func (s *Server) handleUpdateDefaultCredentials(w http.ResponseWriter, r *http.Request) {
	var req device.DefaultCredentialsInput
	if err := decodeJSON(r, &req); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	cfg, err := s.svc.UpdateDefaultCredentials(r.Context(), req)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleVNCWebSocket(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("device_id")
	if _, err := s.svc.GetDevice(r.Context(), deviceID); err != nil {
		s.writeServiceError(w, r, err)
		return
	}

	sessionID := r.URL.Query().Get("session_id")
	if sessionID == "" {
		sessionID = "ws-" + uuid.NewString()[:12]
	}

	// Negotiate subprotocol if noVNC requests "binary".
	var respHeader http.Header
	for _, proto := range websocket.Subprotocols(r) {
		if proto == "binary" {
			respHeader = http.Header{"Sec-WebSocket-Protocol": []string{"binary"}}
			break
		}
	}

	// Upgrade the HTTP connection before dialing SSH/VNC so an unreachable or
	// stalling host never holds the browser's per-origin WebSocket handshake lock.
	ws, err := s.upgrader.Upgrade(w, r, respHeader)
	if err != nil {
		return
	}

	dialCtx, dialCancel := context.WithTimeout(s.svc.Context(), 20*time.Second)
	vncConn, _, err := s.svc.OpenWebVNCTunnel(dialCtx, deviceID)
	dialCancel()
	if err != nil {
		s.log.Debug("open vnc tunnel failed after ws upgrade", "device_id", deviceID, "session_id", sessionID, "err", err)
		_ = ws.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseInternalServerErr, truncateWSCloseReason(err.Error(), 120)),
			time.Now().Add(2*time.Second),
		)
		_ = ws.Close()
		return
	}

	sessCtx, sessCancel := context.WithCancel(s.svc.Context())
	defer sessCancel()

	isWritable := func() bool {
		return s.svc.Control().HasSessionWriteLease(deviceID, sessionID)
	}
	onBlocked := func(msgType byte) {
		s.log.Warn("blocked unauthorized RFB input from read-only websocket",
			"device_id", deviceID, "session_id", sessionID, "rfb_msg_type", msgType)
	}

	proxy.BridgeSession(
		sessCtx,
		ws,
		vncConn,
		deviceID,
		sessionID,
		isWritable,
		onBlocked,
		func(sess *proxy.ActiveSession) { s.svc.RegisterWebSession(sess, sessCancel) },
		func(sess *proxy.ActiveSession) { s.svc.UnregisterWebSession(sess) },
		s.log,
	)
}

func truncateWSCloseReason(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if b.Len()+utf8.RuneLen(r) > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (s *Server) handleEventsWebSocket(w http.ResponseWriter, r *http.Request) {
	ws, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()

	ch, unsub := s.svc.MonitorHub().Subscribe()
	defer unsub()

	// Send initial snapshot of all device statuses.
	if snap, err := json.Marshal(map[string]any{
		"type":      "snapshot",
		"statuses":  s.svc.MonitorHub().AllStatuses(),
		"timestamp": time.Now().UTC(),
	}); err == nil {
		_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := ws.WriteMessage(websocket.TextMessage, snap); err != nil {
			return
		}
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}()

	pingTicker := time.NewTicker(25 * time.Second)
	defer pingTicker.Stop()

	for {
		select {
		case <-done:
			return
		case <-r.Context().Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := ws.WriteMessage(websocket.TextMessage, msg); err != nil {
				return
			}
		case <-pingTicker.C:
			_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := ws.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	lim := io.LimitReader(r.Body, 1<<20)
	dec := json.NewDecoder(lim)
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func decodeJSONOptional(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	defer r.Body.Close()
	lim := io.LimitReader(r.Body, 1<<20)
	err := json.NewDecoder(lim).Decode(dst)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (s *Server) writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string, details any) {
	reqID := r.Header.Get("X-Request-Id")
	if reqID == "" {
		reqID = uuid.NewString()[:8]
	}
	s.writeJSON(w, status, ErrorResponse{
		Error: ErrorBody{
			Code:    code,
			Message: msg,
			Details: details,
		},
		RequestID: reqID,
	})
}

func (s *Server) writeServiceError(w http.ResponseWriter, r *http.Request, err error) {
	code := classifyErrorCode(err)
	status := http.StatusInternalServerError
	var untrusted *security.HostKeyUntrustedError
	var mismatch *security.HostKeyMismatchError
	var devConflict *application.DeviceConflictError
	switch {
	case errors.Is(err, storage.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, control.ErrControlDenied), errors.Is(err, control.ErrLeaseInvalid):
		status = http.StatusForbidden
	case errors.Is(err, control.ErrControlBusy), errors.Is(err, control.ErrHumanPriority),
		errors.Is(err, vncpkg.ErrVNCNotInstalled), errors.Is(err, vncpkg.ErrPortConflict),
		errors.As(err, &untrusted), errors.As(err, &mismatch), errors.As(err, &devConflict):
		status = http.StatusConflict
	case errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
	case errors.Is(err, application.ErrMoonrakerAuthRequired), errors.Is(err, application.ErrMoonrakerUnreachable):
		status = http.StatusBadGateway
	default:
		status = http.StatusBadRequest
	}
	var details any
	if errors.As(err, &untrusted) {
		details = untrusted
	} else if errors.As(err, &mismatch) {
		details = mismatch
	} else if errors.As(err, &devConflict) {
		details = devConflict
	}
	s.writeError(w, r, status, code, err.Error(), details)
}

func classifyErrorCode(err error) string {
	var untrusted *security.HostKeyUntrustedError
	var mismatch *security.HostKeyMismatchError
	var devConflict *application.DeviceConflictError
	switch {
	case err == nil:
		return ""
	case errors.Is(err, storage.ErrNotFound):
		return "not_found"
	case errors.As(err, &untrusted):
		return "host_key_untrusted"
	case errors.As(err, &mismatch):
		return "host_key_mismatch"
	case errors.As(err, &devConflict):
		return "device_conflict"
	case errors.Is(err, vncpkg.ErrVNCNotInstalled):
		return "vnc_not_installed"
	case errors.Is(err, vncpkg.ErrPortConflict):
		return "vnc_port_conflict"
	case errors.Is(err, control.ErrControlBusy):
		return "control_busy"
	case errors.Is(err, control.ErrHumanPriority):
		return "human_priority"
	case errors.Is(err, control.ErrControlDenied):
		return "control_denied"
	case errors.Is(err, control.ErrLeaseInvalid):
		return "lease_invalid"
	case errors.Is(err, application.ErrMoonrakerAuthRequired):
		return "moonraker_auth_required"
	case errors.Is(err, application.ErrMoonrakerUnreachable):
		return "moonraker_unreachable"
	default:
		return "internal_error"
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
