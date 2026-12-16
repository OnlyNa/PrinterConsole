package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"printer-console/internal/application"
	"printer-console/internal/control"
	"printer-console/internal/device"
	"printer-console/internal/discovery"
	"printer-console/internal/security"
	"printer-console/internal/storage"
)

type ctxKeyClientID struct{}

// NewServer creates the MCP Server and registers all verified P0 tools plus
// wait_for_screen_change on top of the shared Application Service.
func NewServer(svc *application.Service, log *slog.Logger) *mcp.Server {
	if log == nil {
		log = slog.Default()
	}
	srv := mcp.NewServer(
		&mcp.Implementation{
			Name:    "printer-console",
			Version: "0.1.0",
		},
		&mcp.ServerOptions{
			Logger:       log,
			KeepAlive:    30 * time.Second,
			Instructions: "Printer Console MCP Server. Devices default to READ_ONLY; acquire_control only succeeds when an operator explicitly sets device ai_mode to INTERACTIVE. Always fetch get_screenshot before coordinate input and pass the returned frame_id.",
			InitializedHandler: func(_ context.Context, req *mcp.InitializedRequest) {
				if req == nil || req.Session == nil {
					return
				}
				sid := "mcp:" + req.Session.ID()
				go func() {
					_ = req.Session.Wait()
					svc.Control().ReleaseBySession(sid, "mcp session closed")
				}()
			},
		},
	)

	registerTools(srv, svc)
	return srv
}

// NewHTTPHandler wraps the MCP server in StreamableHTTPHandler protected by
// Bearer token auth and local/origin validation.
func NewHTTPHandler(svc *application.Service, mcpToken string, allowLAN bool, log *slog.Logger) http.Handler {
	srv := NewServer(svc, log)
	streamHandler := mcp.NewStreamableHTTPHandler(
		func(_ *http.Request) *mcp.Server {
			return srv
		},
		&mcp.StreamableHTTPOptions{
			DisableLocalhostProtection: allowLAN,
			MaxRequestBodyBytes:        4 << 20,
			Logger:                     log,
		},
	)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowLAN && !security.IsLoopbackHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if !security.IsAllowedOrigin(r, allowLAN) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		tok := security.ExtractBearerToken(r)
		expectedTok := mcpToken
		if svc != nil {
			expectedTok = svc.GetMCPToken()
		}
		if expectedTok == "" || !security.BearerTokenMatches(tok, expectedTok) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="printer-console-mcp"`)
			http.Error(w, "unauthorized MCP client: valid Bearer token required", http.StatusUnauthorized)
			return
		}

		clientID := strings.TrimSpace(r.Header.Get("X-MCP-Client-ID"))
		if clientID == "" {
			clientID = "mcp-bearer-client"
		}
		ctx := context.WithValue(r.Context(), ctxKeyClientID{}, clientID)
		streamHandler.ServeHTTP(w, r.WithContext(ctx))
	})
}

func sessionIdentity(ctx context.Context, req *mcp.CallToolRequest) (sessionID, clientID string) {
	if req != nil && req.Session != nil {
		if id := req.Session.ID(); id != "" {
			sessionID = "mcp:" + id
		}
		if params := req.Session.InitializeParams(); params != nil && params.ClientInfo != nil && params.ClientInfo.Name != "" {
			clientID = params.ClientInfo.Name
			if params.ClientInfo.Version != "" {
				clientID += "/" + params.ClientInfo.Version
			}
		}
	}
	if cid, ok := ctx.Value(ctxKeyClientID{}).(string); ok && cid != "" && clientID == "" {
		clientID = cid
	}
	if clientID == "" {
		clientID = "mcp-client"
	}
	if sessionID == "" {
		sessionID = "mcp:" + clientID
	}
	return sessionID, clientID
}

// --- Tool input/output schemas ---

type EmptyInput struct{}

type DeviceListItem struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Host             string `json:"host"`
	GroupName        string `json:"group_name"`
	AIMode           string `json:"ai_mode"`
	SummaryStatus    string `json:"summary_status"`
	NetworkState     string `json:"network_state"`
	DiscoveryState   string `json:"discovery_state"`
	ControlMode      string `json:"control_mode"`
	MoonrakerVersion string `json:"moonraker_version,omitempty"`
	IdentityConflict bool   `json:"identity_conflict,omitempty"`
}

type ListDevicesOutput struct {
	Devices []DeviceListItem `json:"devices"`
}

type DiscoveredListOutput struct {
	Status  discovery.ServiceStatus          `json:"status"`
	Devices []storage.DiscoveredDeviceRecord `json:"devices"`
}

type DeviceIDInput struct {
	DeviceID string `json:"device_id" jsonschema:"Target device ID"`
}

type LeaseInput struct {
	DeviceID string `json:"device_id" jsonschema:"Target device ID"`
	LeaseID  string `json:"lease_id" jsonschema:"Active control lease ID from acquire_control"`
}

type ScreenshotInput struct {
	DeviceID string `json:"device_id" jsonschema:"Target device ID"`
	Format   string `json:"format,omitempty" jsonschema:"Image format: png (default) or jpeg"`
}

type ScreenshotMeta struct {
	DeviceID  string `json:"device_id"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	FrameID   string `json:"frame_id"`
	Timestamp string `json:"timestamp"`
	Format    string `json:"format"`
}

type WaitScreenChangeInput struct {
	DeviceID  string `json:"device_id" jsonschema:"Target device ID"`
	FrameID   string `json:"frame_id" jsonschema:"Previous frame_id to compare against"`
	TimeoutMs int    `json:"timeout_ms,omitempty" jsonschema:"Timeout in milliseconds (default 5000, max 30000)"`
}

type ClickInput struct {
	DeviceID string `json:"device_id" jsonschema:"Target device ID"`
	LeaseID  string `json:"lease_id" jsonschema:"Active control lease ID"`
	X        int    `json:"x" jsonschema:"X coordinate in raw framebuffer pixels"`
	Y        int    `json:"y" jsonschema:"Y coordinate in raw framebuffer pixels"`
	FrameID  string `json:"frame_id" jsonschema:"frame_id from latest get_screenshot"`
	Button   string `json:"button,omitempty" jsonschema:"Mouse button: left (default), middle, or right"`
}

type SwipeDragInput struct {
	DeviceID   string `json:"device_id" jsonschema:"Target device ID"`
	LeaseID    string `json:"lease_id" jsonschema:"Active control lease ID"`
	X1         int    `json:"x1" jsonschema:"Start X coordinate in raw framebuffer pixels"`
	Y1         int    `json:"y1" jsonschema:"Start Y coordinate in raw framebuffer pixels"`
	X2         int    `json:"x2" jsonschema:"End X coordinate in raw framebuffer pixels"`
	Y2         int    `json:"y2" jsonschema:"End Y coordinate in raw framebuffer pixels"`
	DurationMs int    `json:"duration_ms,omitempty" jsonschema:"Duration in milliseconds (default 250, max 5000)"`
	FrameID    string `json:"frame_id" jsonschema:"frame_id from latest get_screenshot"`
}

type PressKeyInput struct {
	DeviceID string `json:"device_id" jsonschema:"Target device ID"`
	LeaseID  string `json:"lease_id" jsonschema:"Active control lease ID"`
	Key      string `json:"key" jsonschema:"Key name (Enter, Escape, Tab, Backspace, Up, Down, Left, Right, F1-F12) or single ASCII character"`
}

type TypeTextInput struct {
	DeviceID string `json:"device_id" jsonschema:"Target device ID"`
	LeaseID  string `json:"lease_id" jsonschema:"Active control lease ID"`
	Text     string `json:"text" jsonschema:"ASCII/Latin-1 text to type"`
}

type ActionResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"`
}

func registerTools(srv *mcp.Server, svc *application.Service) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_devices",
		Description: "List all registered 3D printer screen devices with AI access mode and connection summary.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ EmptyInput) (*mcp.CallToolResult, ListDevicesOutput, error) {
		views, err := svc.ListDevices(ctx)
		if err != nil {
			return nil, ListDevicesOutput{}, err
		}
		out := ListDevicesOutput{Devices: make([]DeviceListItem, 0, len(views))}
		for _, v := range views {
			out.Devices = append(out.Devices, DeviceListItem{
				ID:               v.Device.ID,
				Name:             v.Device.Name,
				Host:             v.Device.Host,
				GroupName:        v.Device.GroupName,
				AIMode:           string(v.Device.AIMode),
				SummaryStatus:    v.Status.SummaryStatus,
				NetworkState:     string(v.Status.NetworkState),
				DiscoveryState:   string(v.Status.DiscoveryState),
				ControlMode:      string(v.Status.ControlMode),
				MoonrakerVersion: v.Device.MoonrakerVersion,
				IdentityConflict: v.Status.IdentityConflict,
			})
		}
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_device_status",
		Description: "Get multi-layer SSH, VNC, stream, and control lease status for a device.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in DeviceIDInput) (*mcp.CallToolResult, device.DeviceStatus, error) {
		v, err := svc.GetDevice(ctx, in.DeviceID)
		if err != nil {
			return nil, device.DeviceStatus{}, err
		}
		return nil, v.Status, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "connect_device",
		Description: "Establish SSH and verify/start managed x11vnc on the target printer without opening a browser.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in DeviceIDInput) (*mcp.CallToolResult, device.DeviceStatus, error) {
		_, cid := sessionIdentity(ctx, req)
		v, err := svc.GetDevice(ctx, in.DeviceID)
		if err != nil {
			return nil, device.DeviceStatus{}, err
		}
		if v.Device.AIMode == device.AIDisabled {
			return nil, device.DeviceStatus{}, fmt.Errorf("ai access is DISABLED for device %s", in.DeviceID)
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		st, err := svc.ConnectDevice(cctx, in.DeviceID, "mcp", cid)
		return nil, st, err
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "disconnect_device",
		Description: "Disconnect this MCP client's RFB session and control lease for the device without affecting other viewers.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in DeviceIDInput) (*mcp.CallToolResult, device.DeviceStatus, error) {
		sid, cid := sessionIdentity(ctx, req)
		st, err := svc.DisconnectDevice(ctx, in.DeviceID, sid, "mcp", cid)
		return nil, st, err
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_screen_info",
		Description: "Get live framebuffer width, height, and latest frame metadata for a device.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in DeviceIDInput) (*mcp.CallToolResult, any, error) {
		v, err := svc.GetDevice(ctx, in.DeviceID)
		if err != nil {
			return nil, nil, err
		}
		if v.Device.AIMode == device.AIDisabled {
			return nil, nil, fmt.Errorf("ai access is DISABLED for device %s", in.DeviceID)
		}
		cctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		info, err := svc.GetScreenInfo(cctx, in.DeviceID)
		return nil, info, err
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_screenshot",
		Description: "Capture a live screenshot from the printer physical display via server-side RFB (works with browser closed). Returns ImageContent + frame_id metadata.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ScreenshotInput) (*mcp.CallToolResult, any, error) {
		_, cid := sessionIdentity(ctx, req)
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		shot, err := svc.GetScreenshot(cctx, in.DeviceID, in.Format, "mcp", cid)
		if err != nil {
			return nil, nil, err
		}
		mime := "image/png"
		if shot.Format == "jpeg" {
			mime = "image/jpeg"
		}
		meta := ScreenshotMeta{
			DeviceID:  shot.DeviceID,
			Width:     shot.Width,
			Height:    shot.Height,
			FrameID:   shot.FrameID,
			Timestamp: shot.Timestamp.Format(time.RFC3339),
			Format:    shot.Format,
		}
		metaJSON, _ := json.Marshal(meta)
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.ImageContent{Data: shot.Data, MIMEType: mime},
				&mcp.TextContent{Text: string(metaJSON)},
			},
		}, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "wait_for_screen_change",
		Description: "Wait up to timeout_ms for the device framebuffer to change relative to frame_id, returning the latest screenshot and whether it changed.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in WaitScreenChangeInput) (*mcp.CallToolResult, any, error) {
		_, cid := sessionIdentity(ctx, req)
		timeout := time.Duration(in.TimeoutMs) * time.Millisecond
		if timeout <= 0 {
			timeout = 5 * time.Second
		}
		cctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
		defer cancel()
		shot, changed, err := svc.WaitForScreenChange(cctx, in.DeviceID, in.FrameID, timeout, "mcp", cid)
		if err != nil {
			return nil, nil, err
		}
		metaJSON, _ := json.Marshal(map[string]any{
			"device_id": shot.DeviceID,
			"width":     shot.Width,
			"height":    shot.Height,
			"frame_id":  shot.FrameID,
			"timestamp": shot.Timestamp.Format(time.RFC3339),
			"format":    shot.Format,
			"changed":   changed,
		})
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.ImageContent{Data: shot.Data, MIMEType: "image/png"},
				&mcp.TextContent{Text: string(metaJSON)},
			},
		}, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "acquire_control",
		Description: "Request an exclusive input control lease for a device. Requires human operator authorization (device ai_mode=INTERACTIVE).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in DeviceIDInput) (*mcp.CallToolResult, *control.Lease, error) {
		sid, cid := sessionIdentity(ctx, req)
		lease, err := svc.AcquireControl(ctx, in.DeviceID, control.OwnerMCP, sid, cid, false)
		return nil, lease, err
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "release_control",
		Description: "Release this MCP session's active control lease for a device.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in LeaseInput) (*mcp.CallToolResult, ActionResult, error) {
		sid, _ := sessionIdentity(ctx, req)
		if err := svc.ReleaseControl(in.DeviceID, in.LeaseID, control.OwnerMCP, sid); err != nil {
			return nil, ActionResult{}, err
		}
		return nil, ActionResult{OK: true, Message: "control lease released"}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "click",
		Description: "Click raw framebuffer coordinates (x, y). Requires active INTERACTIVE lease and current frame_id from get_screenshot.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ClickInput) (*mcp.CallToolResult, ActionResult, error) {
		if in.FrameID == "" {
			return nil, ActionResult{}, fmt.Errorf("frame_id is required")
		}
		sid, cid := sessionIdentity(ctx, req)
		if err := svc.Click(ctx, in.DeviceID, in.LeaseID, control.OwnerMCP, sid, cid, in.FrameID, in.X, in.Y, in.Button); err != nil {
			return nil, ActionResult{}, err
		}
		return nil, ActionResult{OK: true, Message: fmt.Sprintf("clicked (%d,%d)", in.X, in.Y)}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "swipe",
		Description: "Simulate touch swipe from (x1,y1) to (x2,y2) in raw framebuffer coordinates. Requires active lease and current frame_id.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in SwipeDragInput) (*mcp.CallToolResult, ActionResult, error) {
		if in.FrameID == "" {
			return nil, ActionResult{}, fmt.Errorf("frame_id is required")
		}
		sid, cid := sessionIdentity(ctx, req)
		if err := svc.SwipeOrDrag(ctx, "swipe", in.DeviceID, in.LeaseID, control.OwnerMCP, sid, cid, in.FrameID, in.X1, in.Y1, in.X2, in.Y2, in.DurationMs); err != nil {
			return nil, ActionResult{}, err
		}
		return nil, ActionResult{OK: true, Message: "swipe completed"}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "drag",
		Description: "Drag pointer from (x1,y1) to (x2,y2) in raw framebuffer coordinates. Requires active lease and current frame_id.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in SwipeDragInput) (*mcp.CallToolResult, ActionResult, error) {
		if in.FrameID == "" {
			return nil, ActionResult{}, fmt.Errorf("frame_id is required")
		}
		sid, cid := sessionIdentity(ctx, req)
		if err := svc.SwipeOrDrag(ctx, "drag", in.DeviceID, in.LeaseID, control.OwnerMCP, sid, cid, in.FrameID, in.X1, in.Y1, in.X2, in.Y2, in.DurationMs); err != nil {
			return nil, ActionResult{}, err
		}
		return nil, ActionResult{OK: true, Message: "drag completed"}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "press_key",
		Description: "Press and release a key on the target device. Requires active INTERACTIVE lease.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in PressKeyInput) (*mcp.CallToolResult, ActionResult, error) {
		sid, cid := sessionIdentity(ctx, req)
		if err := svc.PressKey(ctx, in.DeviceID, in.LeaseID, control.OwnerMCP, sid, cid, in.Key); err != nil {
			return nil, ActionResult{}, err
		}
		return nil, ActionResult{OK: true, Message: "key pressed"}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "type_text",
		Description: "Type ASCII/Latin-1 text on the target device via X11 KeyEvents. Rejects unsupported Unicode characters rather than silently dropping them.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in TypeTextInput) (*mcp.CallToolResult, ActionResult, error) {
		sid, cid := sessionIdentity(ctx, req)
		if err := svc.TypeText(ctx, in.DeviceID, in.LeaseID, control.OwnerMCP, sid, cid, in.Text); err != nil {
			return nil, ActionResult{}, err
		}
		return nil, ActionResult{OK: true, Message: fmt.Sprintf("typed %d characters", len([]rune(in.Text)))}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "discover_devices",
		Description: "Trigger active Moonraker Zeroconf (_moonraker._tcp.local.) mDNS discovery and return current discovered printers. Discovery alone does NOT grant SSH or AI control authorization.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ EmptyInput) (*mcp.CallToolResult, DiscoveredListOutput, error) {
		if err := svc.RefreshMoonrakerDiscovery(ctx); err != nil {
			return nil, DiscoveredListOutput{}, err
		}
		select {
		case <-time.After(1500 * time.Millisecond):
		case <-ctx.Done():
			return nil, DiscoveredListOutput{}, ctx.Err()
		}
		return nil, DiscoveredListOutput{
			Status:  svc.GetMoonrakerStatus(),
			Devices: svc.ListDiscoveredDevices(),
		}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_discovered_devices",
		Description: "List printers currently discovered via shared Moonraker mDNS Discovery Manager (both unmanaged new printers and matched managed printers).",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ EmptyInput) (*mcp.CallToolResult, DiscoveredListOutput, error) {
		return nil, DiscoveredListOutput{
			Status:  svc.GetMoonrakerStatus(),
			Devices: svc.ListDiscoveredDevices(),
		}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_discovery_status",
		Description: "Get runtime status, active interfaces, warnings, and counts of the shared Moonraker mDNS discovery service.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ EmptyInput) (*mcp.CallToolResult, discovery.ServiceStatus, error) {
		return nil, svc.GetMoonrakerStatus(), nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "refresh_device_address",
		Description: "Actively refresh and verify network address information for a specific managed device via mDNS and Moonraker API.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in DeviceIDInput) (*mcp.CallToolResult, any, error) {
		view, rec, err := svc.RefreshDeviceAddress(ctx, in.DeviceID)
		if err != nil {
			return nil, nil, err
		}
		return nil, map[string]any{
			"device":     view,
			"discovered": rec,
		}, nil
	})
}
