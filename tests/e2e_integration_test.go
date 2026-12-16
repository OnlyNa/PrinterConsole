package tests

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"image/png"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	gossh "golang.org/x/crypto/ssh"

	"printer-console/internal/app"
	"printer-console/internal/application"
	"printer-console/internal/config"
	"printer-console/internal/device"
	"printer-console/internal/discovery"
	"printer-console/internal/storage"
)

type vncEvent struct {
	MsgType    byte
	Down       byte
	Key        uint32
	ButtonMask byte
	X, Y       uint16
}

type testStack struct {
	vncEvents []vncEvent
	vncMu     sync.Mutex
	vncColor  [3]byte
	sshLn     net.Listener
	hostKey   gossh.Signer
	clientKey string
}

func startMockSSHAndVNC(t *testing.T) *testStack {
	t.Helper()

	// Generate ephemeral server host key and client ed25519 key file.
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := gossh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}

	cliPub, cliPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pemBlock, err := gossh.MarshalPrivateKey(cliPriv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(pemBlock), 0o600); err != nil {
		t.Fatal(err)
	}
	expectedPub, err := gossh.NewPublicKey(cliPub)
	if err != nil {
		t.Fatal(err)
	}

	ts := &testStack{
		vncColor:  [3]byte{30, 144, 255},
		hostKey:   hostSigner,
		clientKey: keyPath,
	}

	sshCfg := &gossh.ServerConfig{
		PublicKeyCallback: func(_ gossh.ConnMetadata, key gossh.PublicKey) (*gossh.Permissions, error) {
			if bytes.Equal(key.Marshal(), expectedPub.Marshal()) {
				return &gossh.Permissions{}, nil
			}
			return nil, fmt.Errorf("unauthorized key")
		},
	}
	sshCfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ts.sshLn = ln

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go ts.handleSSHConn(c, sshCfg)
		}
	}()

	t.Cleanup(func() {
		_ = ln.Close()
	})
	return ts
}

func (ts *testStack) handleSSHConn(raw net.Conn, cfg *gossh.ServerConfig) {
	defer raw.Close()
	_, chans, reqs, err := gossh.NewServerConn(raw, cfg)
	if err != nil {
		return
	}
	go gossh.DiscardRequests(reqs)

	for chReq := range chans {
		switch chReq.ChannelType() {
		case "session":
			ch, requests, err := chReq.Accept()
			if err != nil {
				continue
			}
			go ts.handleSession(ch, requests)
		case "direct-tcpip":
			ch, requests, err := chReq.Accept()
			if err != nil {
				continue
			}
			go gossh.DiscardRequests(requests)
			go ts.serveMockRFB(ch)
		default:
			_ = chReq.Reject(gossh.UnknownChannelType, "unsupported")
		}
	}
}

func (ts *testStack) handleSession(ch gossh.Channel, reqs <-chan *gossh.Request) {
	defer ch.Close()
	for req := range reqs {
		if req.Type != "exec" {
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
			continue
		}
		if req.WantReply {
			_ = req.Reply(true, nil)
		}
		var cmdPayload struct{ Cmd string }
		_ = gossh.Unmarshal(req.Payload, &cmdPayload)
		if strings.Contains(cmdPayload.Cmd, "X11_SOCK=") {
			_, _ = io.WriteString(ch, "X11_SOCK=1\nXAUTH_READ=1\nX11VNC_BIN=/usr/bin/x11vnc\nLISTEN_LINE=LISTEN 0 128 127.0.0.1:5900\nMANAGED_PID=1001\n")
		}
		_, _ = ch.SendRequest("exit-status", false, gossh.Marshal(struct{ Code uint32 }{0}))
		return
	}
}

func (ts *testStack) serveMockRFB(c io.ReadWriteCloser) {
	defer c.Close()
	const w, h uint16 = 128, 96

	_, _ = c.Write([]byte("RFB 003.008\n"))
	var cliVer [12]byte
	if _, err := io.ReadFull(c, cliVer[:]); err != nil {
		return
	}
	_, _ = c.Write([]byte{1, 1}) // 1 type: None
	var chosen [1]byte
	if _, err := io.ReadFull(c, chosen[:]); err != nil {
		return
	}
	_, _ = c.Write([]byte{0, 0, 0, 0}) // SecurityResult OK
	var shared [1]byte
	if _, err := io.ReadFull(c, shared[:]); err != nil {
		return
	}

	var initBuf bytes.Buffer
	_ = binary.Write(&initBuf, binary.BigEndian, w)
	_ = binary.Write(&initBuf, binary.BigEndian, h)
	initBuf.Write([]byte{32, 24, 0, 1})
	_ = binary.Write(&initBuf, binary.BigEndian, uint16(255))
	_ = binary.Write(&initBuf, binary.BigEndian, uint16(255))
	_ = binary.Write(&initBuf, binary.BigEndian, uint16(255))
	initBuf.Write([]byte{0, 8, 16, 0, 0, 0})
	name := []byte("SK3-E2E")
	_ = binary.Write(&initBuf, binary.BigEndian, uint32(len(name)))
	initBuf.Write(name)
	_, _ = c.Write(initBuf.Bytes())

	var msgType [1]byte
	for {
		if _, err := io.ReadFull(c, msgType[:]); err != nil {
			return
		}
		switch msgType[0] {
		case 0:
			var rest [19]byte
			if _, err := io.ReadFull(c, rest[:]); err != nil {
				return
			}
		case 2:
			var hdr [3]byte
			if _, err := io.ReadFull(c, hdr[:]); err != nil {
				return
			}
			n := int(binary.BigEndian.Uint16(hdr[1:3]))
			rest := make([]byte, 4*n)
			if _, err := io.ReadFull(c, rest); err != nil {
				return
			}
		case 3:
			var rest [9]byte
			if _, err := io.ReadFull(c, rest[:]); err != nil {
				return
			}
			ts.vncMu.Lock()
			col := ts.vncColor
			ts.vncMu.Unlock()
			var hdr bytes.Buffer
			hdr.Write([]byte{0, 0})
			_ = binary.Write(&hdr, binary.BigEndian, uint16(1))
			_ = binary.Write(&hdr, binary.BigEndian, uint16(0))
			_ = binary.Write(&hdr, binary.BigEndian, uint16(0))
			_ = binary.Write(&hdr, binary.BigEndian, w)
			_ = binary.Write(&hdr, binary.BigEndian, h)
			_ = binary.Write(&hdr, binary.BigEndian, int32(0))
			pix := make([]byte, int(w)*int(h)*4)
			for i := 0; i < int(w)*int(h); i++ {
				pix[i*4+0] = col[0]
				pix[i*4+1] = col[1]
				pix[i*4+2] = col[2]
				pix[i*4+3] = 255
			}
			_, _ = c.Write(hdr.Bytes())
			_, _ = c.Write(pix)
		case 4:
			var rest [7]byte
			if _, err := io.ReadFull(c, rest[:]); err != nil {
				return
			}
			ts.vncMu.Lock()
			ts.vncEvents = append(ts.vncEvents, vncEvent{
				MsgType: 4,
				Down:    rest[0],
				Key:     binary.BigEndian.Uint32(rest[3:7]),
			})
			ts.vncMu.Unlock()
		case 5:
			var rest [5]byte
			if _, err := io.ReadFull(c, rest[:]); err != nil {
				return
			}
			ts.vncMu.Lock()
			ts.vncEvents = append(ts.vncEvents, vncEvent{
				MsgType:    5,
				ButtonMask: rest[0],
				X:          binary.BigEndian.Uint16(rest[1:3]),
				Y:          binary.BigEndian.Uint16(rest[3:5]),
			})
			ts.vncMu.Unlock()
		case 6:
			var hdr [7]byte
			if _, err := io.ReadFull(c, hdr[:]); err != nil {
				return
			}
			l := binary.BigEndian.Uint32(hdr[3:7])
			buf := make([]byte, l)
			if _, err := io.ReadFull(c, buf); err != nil {
				return
			}
		}
	}
}

type bearerRoundTripper struct {
	token string
}

func (b *bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	c := req.Clone(req.Context())
	c.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(c)
}

func TestEndToEndWebSocketSecurityAndMCPFlow(t *testing.T) {
	ts := startMockSSHAndVNC(t)
	sshPort := ts.sshLn.Addr().(*net.TCPAddr).Port

	dataDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.ListenAddr = "127.0.0.1:0"
	cfg.DataDir = dataDir
	cfg.DBPath = filepath.Join(dataDir, "e2e.db")
	cfg.MCPToken = "test-mcp-secret-token"
	cfg.OpenBrowser = false

	rt, err := app.Start(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = rt.Shutdown(ctx)
	}()

	baseURL := rt.ListenURL

	// 1. Create device via REST API (default READ_ONLY)
	createPayload, _ := json.Marshal(device.DeviceInput{
		Name:           "SK3-Test-01",
		Host:           "127.0.0.1",
		SSHPort:        sshPort,
		SSHUser:        "anisoprint",
		AuthType:       device.AuthKey,
		SSHKeyPath:     ts.clientKey,
		VNCPort:        5900,
		X11Display:     ":0",
		XauthorityPath: "/home/anisoprint/.Xauthority",
		AIMode:         device.AIReadOnly,
	})
	resp, err := http.Post(baseURL+"/api/v1/devices", "application/json", bytes.NewReader(createPayload))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create device failed: status=%v err=%v", resp, err)
	}
	var created application.DeviceView
	_ = json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	devID := created.Device.ID

	// 2. Test SSH -> expect HOST_KEY_UNTRUSTED first, then trust fingerprint!
	testResp, err := http.Post(baseURL+"/api/v1/devices/"+devID+"/test", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var testRes struct {
		OK     bool                `json:"ok"`
		Status device.DeviceStatus `json:"status"`
	}
	_ = json.NewDecoder(testResp.Body).Decode(&testRes)
	testResp.Body.Close()
	if testRes.OK || testRes.Status.HostKeyChallenge == nil {
		t.Fatalf("expected host key challenge, got %+v", testRes)
	}

	trustBody, _ := json.Marshal(testRes.Status.HostKeyChallenge)
	trustResp, err := http.Post(baseURL+"/api/v1/ssh/known-hosts/trust", "application/json", bytes.NewReader(trustBody))
	if err != nil || trustResp.StatusCode != http.StatusOK {
		t.Fatalf("trust host key failed: %v", err)
	}
	trustResp.Body.Close()

	// Re-test SSH -> must now succeed with VNC_READY!
	testResp2, err := http.Post(baseURL+"/api/v1/devices/"+devID+"/test", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(testResp2.Body).Decode(&testRes)
	testResp2.Body.Close()
	if !testRes.OK || testRes.Status.VNCState != device.VNCReady {
		t.Fatalf("expected VNC_READY after trusting host key, got %+v", testRes)
	}

	// 3. WebSocket VNC Proxy security test (bypass frontend viewOnly)
	wsURL := strings.Replace(baseURL, "http://", "ws://", 1) + "/ws/v1/vnc/" + devID + "?session_id=web-e2e-1"
	wsConn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Origin": {baseURL}})
	if err != nil {
		t.Fatal(err)
	}

	// Read Server ProtocolVersion (12 bytes)
	_, srvVer, err := wsConn.ReadMessage()
	if err != nil || string(srvVer) != "RFB 003.008\n" {
		t.Fatalf("expected RFB 3.8 banner, got %q err=%v", srvVer, err)
	}
	_ = wsConn.WriteMessage(websocket.BinaryMessage, []byte("RFB 003.008\n"))
	_, _, _ = wsConn.ReadMessage() // security types
	_ = wsConn.WriteMessage(websocket.BinaryMessage, []byte{1})
	_, _, _ = wsConn.ReadMessage()                              // security result
	_ = wsConn.WriteMessage(websocket.BinaryMessage, []byte{1}) // ClientInit
	_, srvInit, _ := wsConn.ReadMessage()
	if !bytes.Contains(srvInit, []byte("SK3-E2E")) {
		t.Fatalf("expected ServerInit SK3-E2E, got %x", srvInit)
	}

	// Send raw KeyEvent + PointerEvent while READ_ONLY -> must NOT reach VNC server!
	_ = wsConn.WriteMessage(websocket.BinaryMessage, []byte{4, 1, 0, 0, 0, 0, 0, 'x'})
	_ = wsConn.WriteMessage(websocket.BinaryMessage, []byte{5, 1, 0, 10, 0, 20})
	time.Sleep(120 * time.Millisecond)

	ts.vncMu.Lock()
	evCount := len(ts.vncEvents)
	ts.vncMu.Unlock()
	if evCount != 0 {
		t.Fatalf("security violation: read-only WS forwarded %d input events to VNC server!", evCount)
	}

	// Acquire Web control lease -> send KeyDown -> revoke -> verify KeyUp released!
	acqBody, _ := json.Marshal(map[string]any{"session_id": "web-e2e-1", "client_id": "e2e-web"})
	acqResp, _ := http.Post(baseURL+"/api/v1/devices/"+devID+"/control/acquire", "application/json", bytes.NewReader(acqBody))
	acqResp.Body.Close()

	_ = wsConn.WriteMessage(websocket.BinaryMessage, []byte{4, 1, 0, 0, 0, 0, 0, 'k'})
	time.Sleep(80 * time.Millisecond)
	revResp, _ := http.Post(baseURL+"/api/v1/devices/"+devID+"/control/revoke", "application/json", nil)
	revResp.Body.Close()
	time.Sleep(100 * time.Millisecond)
	_ = wsConn.Close()

	ts.vncMu.Lock()
	if len(ts.vncEvents) != 2 || ts.vncEvents[0].Down != 1 || ts.vncEvents[1].Down != 0 {
		t.Fatalf("expected KeyDown followed by automatic KeyUp on revoke, got %+v", ts.vncEvents)
	}
	ts.vncEvents = nil
	ts.vncMu.Unlock()

	// 4. MCP HTTP auth + DNS rebinding security checks
	unauthReq, _ := http.NewRequest(http.MethodPost, baseURL+"/mcp", strings.NewReader(`{}`))
	unauthResp, _ := http.DefaultClient.Do(unauthReq)
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without MCP Bearer token, got %d", unauthResp.StatusCode)
	}

	rebindReq, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/devices", nil)
	rebindReq.Host = "attacker.example:8080"
	rebindResp, _ := http.DefaultClient.Do(rebindReq)
	rebindResp.Body.Close()
	if rebindResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for DNS rebinding Host, got %d", rebindResp.StatusCode)
	}

	// 5. MCP Streamable HTTP full workflow (no browser open)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "e2e-ai-agent", Version: "1.0"}, nil)
	sess, err := mcpClient.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   baseURL + "/mcp",
		HTTPClient: &http.Client{Transport: &bearerRoundTripper{token: cfg.MCPToken}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	tools, err := sess.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 18 {
		t.Fatalf("expected 18 MCP tools, got %d", len(tools.Tools))
	}

	// Screenshot without browser open
	shotRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "get_screenshot",
		Arguments: map[string]any{"device_id": devID},
	})
	if err != nil || shotRes.IsError || len(shotRes.Content) < 2 {
		t.Fatalf("get_screenshot failed: err=%v res=%+v", err, shotRes)
	}
	imgContent, ok := shotRes.Content[0].(*mcp.ImageContent)
	if !ok || imgContent.MIMEType != "image/png" {
		t.Fatalf("expected PNG ImageContent, got %T", shotRes.Content[0])
	}
	decoded, err := png.Decode(bytes.NewReader(imgContent.Data))
	if err != nil || decoded.Bounds().Dx() != 128 || decoded.Bounds().Dy() != 96 {
		t.Fatalf("unexpected decoded screenshot: bounds=%v err=%v", decoded.Bounds(), err)
	}
	var shotMeta struct {
		FrameID string `json:"frame_id"`
	}
	_ = json.Unmarshal([]byte(shotRes.Content[1].(*mcp.TextContent).Text), &shotMeta)
	if shotMeta.FrameID == "" {
		t.Fatal("missing frame_id in screenshot metadata")
	}

	// acquire_control MUST fail while device is READ_ONLY
	denyRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "acquire_control",
		Arguments: map[string]any{"device_id": devID},
	})
	if err != nil || !denyRes.IsError {
		t.Fatalf("expected acquire_control to be denied on READ_ONLY device, err=%v res=%+v", err, denyRes)
	}

	// Switch device to INTERACTIVE via human admin REST API
	updPayload, _ := json.Marshal(device.DeviceInput{
		Name:           "SK3-Test-01",
		Host:           "127.0.0.1",
		SSHPort:        sshPort,
		SSHUser:        "anisoprint",
		AuthType:       device.AuthKey,
		SSHKeyPath:     ts.clientKey,
		VNCPort:        5900,
		X11Display:     ":0",
		XauthorityPath: "/home/anisoprint/.Xauthority",
		AIMode:         device.AIInteractive,
	})
	updReq, _ := http.NewRequest(http.MethodPut, baseURL+"/api/v1/devices/"+devID, bytes.NewReader(updPayload))
	updReq.Header.Set("Content-Type", "application/json")
	updResp, _ := http.DefaultClient.Do(updReq)
	updResp.Body.Close()

	acqToolRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "acquire_control",
		Arguments: map[string]any{"device_id": devID},
	})
	if err != nil || acqToolRes.IsError {
		t.Fatalf("expected acquire_control to succeed on INTERACTIVE device: err=%v res=%+v", err, acqToolRes)
	}
	var leaseOut struct {
		LeaseID string `json:"lease_id"`
	}
	_ = json.Unmarshal([]byte(acqToolRes.Content[0].(*mcp.TextContent).Text), &leaseOut)

	// Valid click + type_text
	clickRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "click",
		Arguments: map[string]any{
			"device_id": devID,
			"lease_id":  leaseOut.LeaseID,
			"x":         42,
			"y":         24,
			"frame_id":  shotMeta.FrameID,
		},
	})
	if err != nil || clickRes.IsError {
		t.Fatalf("click failed: err=%v res=%+v", err, clickRes)
	}

	typeRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "type_text",
		Arguments: map[string]any{
			"device_id": devID,
			"lease_id":  leaseOut.LeaseID,
			"text":      "secretPass",
		},
	})
	if err != nil || typeRes.IsError {
		t.Fatalf("type_text failed: err=%v res=%+v", err, typeRes)
	}

	// Stale frame_id & out-of-bounds must be rejected!
	staleRes, _ := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "click",
		Arguments: map[string]any{
			"device_id": devID,
			"lease_id":  leaseOut.LeaseID,
			"x":         10,
			"y":         10,
			"frame_id":  "frame-old",
		},
	})
	if !staleRes.IsError {
		t.Fatal("expected stale frame_id to return error")
	}

	// Human revokes AI control -> subsequent AI click must fail!
	revResp2, _ := http.Post(baseURL+"/api/v1/devices/"+devID+"/control/revoke", "application/json", nil)
	revResp2.Body.Close()

	afterRevokeRes, _ := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "click",
		Arguments: map[string]any{
			"device_id": devID,
			"lease_id":  leaseOut.LeaseID,
			"x":         10,
			"y":         10,
			"frame_id":  shotMeta.FrameID,
		},
	})
	if !afterRevokeRes.IsError {
		t.Fatal("expected AI click to be rejected after human revoke")
	}

	// Verify audit logs redact typed text and contain no secrets.
	auditResp, _ := http.Get(baseURL + "/api/v1/audit?device_id=" + devID)
	var auditBody struct {
		AuditLogs []storage.AuditRecord `json:"audit_logs"`
	}
	_ = json.NewDecoder(auditResp.Body).Decode(&auditBody)
	auditResp.Body.Close()

	foundRedacted := false
	for _, rec := range auditBody.AuditLogs {
		if strings.Contains(rec.ParamsSummary, "secretPass") || strings.Contains(rec.ErrorMsg, "secretPass") {
			t.Fatalf("typed text leaked in audit log: %+v", rec)
		}
		if rec.Action == "input.type_text" && strings.Contains(rec.ParamsSummary, "<redacted len=10>") {
			foundRedacted = true
		}
	}
	if !foundRedacted {
		t.Fatalf("expected redacted type_text audit log entry, got %+v", auditBody.AuditLogs)
	}
}

func TestMoonrakerAutoDiscoveryEndToEnd(t *testing.T) {
	ts := startMockSSHAndVNC(t)
	sshPort := ts.sshLn.Addr().(*net.TCPAddr).Port

	// Real Moonraker HTTP server bound to 127.0.0.1.
	mrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"moonraker_version": "v0.9.3-e2e",
					"klippy_state":      "ready",
					"instance_uuid":     "mr-e2e-uuid-01",
				},
			})
		case "/machine/system_info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"system_info": map[string]any{
						"host_info": map[string]any{"hostname": "sk3-auto-01"},
						"network":   map[string]any{"eth0": map[string]any{"mac_address": "00:11:22:33:44:55"}},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mrSrv.Close()
	mrURL, _ := url.Parse(mrSrv.URL)
	_, mrPortStr, _ := net.SplitHostPort(mrURL.Host)
	mrPort, _ := strconv.Atoi(mrPortStr)

	dataDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.ListenAddr = "127.0.0.1:0"
	cfg.DataDir = dataDir
	cfg.DBPath = filepath.Join(dataDir, "mr-e2e.db")
	cfg.MCPToken = "test-mr-token"
	cfg.OpenBrowser = false

	rt, err := app.Start(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = rt.Shutdown(ctx)
	}()

	// 1. Feed Moonraker Zeroconf announcement -> appears in REST & MCP identically.
	rt.Service.Moonraker().HandleMDNSEvent(context.Background(), discovery.MDNSEvent{
		Kind:          discovery.MDNSEventUpsert,
		ServiceName:   "sk3-auto-01",
		Hostname:      "sk3-auto-01.local",
		Port:          mrPort,
		IPv4s:         []string{"127.0.0.1"},
		TXT:           map[string]string{"uuid": "mr-e2e-uuid-01", "version": "v0.9.3-e2e"},
		TTL:           120,
		InterfaceName: "Loopback",
	})

	discResp, err := http.Get(rt.ListenURL + "/api/v1/discovery/devices")
	if err != nil {
		t.Fatal(err)
	}
	var discBody struct {
		Devices []storage.DiscoveredDeviceRecord `json:"devices"`
		Status  discovery.ServiceStatus          `json:"status"`
	}
	_ = json.NewDecoder(discResp.Body).Decode(&discBody)
	discResp.Body.Close()

	if len(discBody.Devices) != 1 || discBody.Devices[0].UUID != "mr-e2e-uuid-01" || discBody.Devices[0].ManagedDeviceID != "" {
		t.Fatalf("unexpected discovered devices from REST: %+v", discBody)
	}

	// Verify MCP list_discovered_devices matches Web discovery result & cannot acquire control.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "mr-agent", Version: "1.0"}, nil)
	sess, err := mcpClient.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   rt.ListenURL + "/mcp",
		HTTPClient: &http.Client{Transport: &bearerRoundTripper{token: cfg.MCPToken}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	mcpDisc, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "list_discovered_devices", Arguments: map[string]any{}})
	if err != nil || mcpDisc.IsError {
		t.Fatalf("list_discovered_devices failed: err=%v res=%+v", err, mcpDisc)
	}
	if !strings.Contains(mcpDisc.Content[0].(*mcp.TextContent).Text, "mr-e2e-uuid-01") {
		t.Fatalf("MCP discovery result missing UUID: %s", mcpDisc.Content[0].(*mcp.TextContent).Text)
	}

	// 2. Authorize discovered device via REST API -> defaults to READ_ONLY AI mode!
	authOverrides, _ := json.Marshal(device.DeviceInput{
		Name:           "SK3-Auto-Printer",
		Host:           "127.0.0.1",
		SSHPort:        sshPort,
		SSHUser:        "anisoprint",
		AuthType:       device.AuthKey,
		SSHKeyPath:     ts.clientKey,
		VNCPort:        5900,
		X11Display:     ":0",
		XauthorityPath: "/home/anisoprint/.Xauthority",
		GroupName:      "AutoLab",
		Notes:          "user custom note",
	})
	authResp, err := http.Post(
		rt.ListenURL+"/api/v1/discovery/devices/"+url.PathEscape(discBody.Devices[0].DiscoveryID)+"/authorize",
		"application/json",
		bytes.NewReader(authOverrides),
	)
	if err != nil || authResp.StatusCode != http.StatusCreated {
		t.Fatalf("authorize discovered device failed: status=%v err=%v", authResp, err)
	}
	var authView application.DeviceView
	_ = json.NewDecoder(authResp.Body).Decode(&authView)
	authResp.Body.Close()

	if authView.Device.AIMode != device.AIReadOnly || authView.Device.MoonrakerUUID != "mr-e2e-uuid-01" {
		t.Fatalf("unexpected authorized device: %+v", authView.Device)
	}

	// Test SSH and trust Host Key for 127.0.0.1:sshPort.
	tResp, _ := http.Post(rt.ListenURL+"/api/v1/devices/"+authView.Device.ID+"/test", "application/json", nil)
	var tRes struct {
		Status device.DeviceStatus `json:"status"`
	}
	_ = json.NewDecoder(tResp.Body).Decode(&tRes)
	tResp.Body.Close()
	if tRes.Status.HostKeyChallenge == nil {
		t.Fatalf("expected HostKeyChallenge on first SSH connection")
	}
	tb, _ := json.Marshal(tRes.Status.HostKeyChallenge)
	tr, _ := http.Post(rt.ListenURL+"/api/v1/ssh/known-hosts/trust", "application/json", bytes.NewReader(tb))
	tr.Body.Close()

	// 3. Test IP-change security:
	// First, shut down old SSH listener on 127.0.0.1 so old IP appears offline.
	_ = ts.sshLn.Close()

	// Start a SPOOFED SSH server on [::1]:sshPort with a DIFFERENT host key!
	_, spoofPriv, _ := ed25519.GenerateKey(rand.Reader)
	spoofSigner, _ := gossh.NewSignerFromKey(spoofPriv)
	spoofCfg := &gossh.ServerConfig{NoClientAuth: true}
	spoofCfg.AddHostKey(spoofSigner)
	spoofLn, err := net.Listen("tcp", fmt.Sprintf("[::1]:%d", sshPort))
	if err == nil {
		go func() {
			for {
				c, err := spoofLn.Accept()
				if err != nil {
					return
				}
				go func(nc net.Conn) {
					defer nc.Close()
					_, _, _, _ = gossh.NewServerConn(nc, spoofCfg)
				}(c)
			}
		}()

		rt.Service.Moonraker().HandleMDNSEvent(context.Background(), discovery.MDNSEvent{
			Kind:        discovery.MDNSEventUpsert,
			ServiceName: "sk3-auto-01",
			Hostname:    "sk3-auto-01.local",
			Port:        mrPort,
			IPv6s:       []string{"::1"},
			TXT:         map[string]string{"uuid": "mr-e2e-uuid-01"},
			TTL:         120,
		})
		_ = spoofLn.Close()

		afterSpoof, _ := rt.Service.GetDevice(context.Background(), authView.Device.ID)
		if afterSpoof.Device.Host != "127.0.0.1" || !afterSpoof.Status.IdentityConflict {
			t.Fatalf("expected spoofed SSH host key to be rejected and conflict flagged, got host=%s conflict=%v", afterSpoof.Device.Host, afterSpoof.Status.IdentityConflict)
		}

		// Now start a LEGITIMATE SSH server on [::1]:sshPort with the SAME trusted host key!
		legitCfg := &gossh.ServerConfig{
			PublicKeyCallback: func(_ gossh.ConnMetadata, _ gossh.PublicKey) (*gossh.Permissions, error) {
				return &gossh.Permissions{}, nil
			},
		}
		legitCfg.AddHostKey(ts.hostKey)
		legitLn, lErr := net.Listen("tcp", fmt.Sprintf("[::1]:%d", sshPort))
		if lErr == nil {
			defer legitLn.Close()
			go func() {
				for {
					c, err := legitLn.Accept()
					if err != nil {
						return
					}
					go ts.handleSSHConn(c, legitCfg)
				}
			}()

			rt.Service.Moonraker().HandleMDNSEvent(context.Background(), discovery.MDNSEvent{
				Kind:        discovery.MDNSEventUpsert,
				ServiceName: "sk3-auto-01",
				Hostname:    "sk3-auto-01.local",
				Port:        mrPort,
				IPv6s:       []string{"::1"},
				TXT:         map[string]string{"uuid": "mr-e2e-uuid-01"},
				TTL:         120,
			})

			afterLegit, _ := rt.Service.GetDevice(context.Background(), authView.Device.ID)
			if afterLegit.Device.Host != "::1" || afterLegit.Status.IdentityConflict {
				t.Fatalf("expected legitimate IP update to ::1 with preserved metadata, got host=%s conflict=%v", afterLegit.Device.Host, afterLegit.Status.IdentityConflict)
			}
			if afterLegit.Device.Name != "SK3-Auto-Printer" || afterLegit.Device.Notes != "user custom note" || afterLegit.Device.GroupName != "AutoLab" {
				t.Fatalf("user device metadata lost after IP update: %+v", afterLegit.Device)
			}
		}
	}
}

func TestDefaultCredentialsAndAsyncVncInstall(t *testing.T) {
	dataDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = dataDir
	cfg.DBPath = filepath.Join(dataDir, "cred-e2e.db")
	cfg.ListenAddr = "127.0.0.1:0"
	cfg.MCPToken = "test-cred-token"
	cfg.OpenBrowser = false

	rt, err := app.Start(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = rt.Shutdown(ctx)
	}()

	// 1. Configure global default credentials via REST API.
	if !rt.Service.GetDefaultCredentials(context.Background()).NeedsSetup {
		t.Fatal("expected setup prompt before first save")
	}
	credReqBody := `{"ssh_port":2222,"ssh_user":"printeradmin","auth_type":"password","password":"fleet-secret-pw","vnc_port":5901,"x11_display":":1","xauthority_path":"/home/printeradmin/.Xauthority","use_as_sudo":true,"apply_to_existing":false}`
	req, _ := http.NewRequest(http.MethodPut, rt.ListenURL+"/api/v1/settings/credentials", strings.NewReader(credReqBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT credentials failed: resp=%v err=%v", resp, err)
	}
	rawBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(rawBytes), "fleet-secret-pw") {
		t.Fatalf("plaintext password leaked in PUT response: %s", string(rawBytes))
	}

	getResp, err := http.Get(rt.ListenURL + "/api/v1/settings/credentials")
	if err != nil || getResp.StatusCode != http.StatusOK {
		t.Fatalf("GET credentials failed: resp=%v err=%v", getResp, err)
	}
	var gotCfg device.DefaultCredentialsConfig
	_ = json.NewDecoder(getResp.Body).Decode(&gotCfg)
	getResp.Body.Close()
	if gotCfg.NeedsSetup || gotCfg.SSHUser != "printeradmin" || gotCfg.SSHPort != 2222 || gotCfg.AuthType != device.AuthPassword || !gotCfg.HasPassword || !gotCfg.UseAsSudo {
		t.Fatalf("unexpected saved default credentials: %+v", gotCfg)
	}

	// 2. Discovered device authorized without explicit overrides inherits global default credentials!
	rt.Service.Moonraker().HandleMDNSEvent(context.Background(), discovery.MDNSEvent{
		Kind:        discovery.MDNSEventUpsert,
		ServiceName: "sk3-fleet-02",
		Hostname:    "sk3-fleet-02.local",
		Port:        7125,
		IPv4s:       []string{"192.0.2.88"},
		TXT:         map[string]string{"uuid": "fleet-uuid-02"},
		TTL:         120,
	})
	authResp, err := http.Post(rt.ListenURL+"/api/v1/discovery/devices/"+url.PathEscape("mdns:192.0.2.88:7125")+"/authorize", "application/json", strings.NewReader(`{}`))
	if err != nil || authResp.StatusCode != http.StatusCreated {
		t.Fatalf("authorize discovered device failed: resp=%v err=%v", authResp, err)
	}
	var authView application.DeviceView
	_ = json.NewDecoder(authResp.Body).Decode(&authView)
	authResp.Body.Close()
	if authView.Device.SSHUser != "printeradmin" || authView.Device.SSHPort != 2222 || authView.Device.AuthType != device.AuthPassword || authView.Device.VNCPort != 5901 {
		t.Fatalf("expected authorized device to inherit global defaults, got %+v", authView.Device)
	}

	// 3. Async VNC install returns 202 immediately with VNC_INSTALLING status & initial progress.
	instResp, err := http.Post(
		rt.ListenURL+"/api/v1/devices/"+authView.Device.ID+"/vnc/install",
		"application/json",
		strings.NewReader(`{"authorized":true,"async":true}`),
	)
	if err != nil || instResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted for async install, got resp=%v err=%v", instResp, err)
	}
	var instRes struct {
		Status device.DeviceStatus `json:"status"`
		Async  bool                `json:"async"`
	}
	_ = json.NewDecoder(instResp.Body).Decode(&instRes)
	instResp.Body.Close()
	if !instRes.Async || instRes.Status.VNCState != device.VNCInstalling || instRes.Status.InstallProgress <= 0 {
		t.Fatalf("unexpected async install response: %+v", instRes)
	}

	// 4. Device log listing and ZIP export via HTTP endpoint.
	mrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/files/list":
			root := r.URL.Query().Get("root")
			w.Header().Set("Content-Type", "application/json")
			if root == "logs" {
				_, _ = w.Write([]byte(`{"result":[{"path":"klippy.log","size":12,"modified":1700000000}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"result":[{"path":"printer.cfg","size":10,"modified":1700000000}]}`))
		case "/server/files/logs/klippy.log":
			_, _ = w.Write([]byte("klippy-hello"))
		case "/server/files/config/printer.cfg":
			_, _ = w.Write([]byte("[printer]\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mrSrv.Close()
	mrU, _ := url.Parse(mrSrv.URL)
	_, mrPStr, _ := net.SplitHostPort(mrU.Host)
	mrP, _ := strconv.Atoi(mrPStr)

	logDevPayload, _ := json.Marshal(device.DeviceInput{
		Name:          "LogTestPrinter",
		Host:          "127.0.0.1",
		SSHPort:       22,
		SSHUser:       "anisoprint",
		AuthType:      device.AuthKey,
		MoonrakerPort: mrP,
	})
	crResp, err := http.Post(rt.ListenURL+"/api/v1/devices", "application/json", bytes.NewReader(logDevPayload))
	if err != nil || crResp.StatusCode != http.StatusCreated {
		t.Fatalf("create log test device failed: resp=%v err=%v", crResp, err)
	}
	var logView application.DeviceView
	_ = json.NewDecoder(crResp.Body).Decode(&logView)
	crResp.Body.Close()

	listResp, err := http.Get(rt.ListenURL + "/api/v1/devices/" + logView.Device.ID + "/logs")
	if err != nil || listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET logs failed: resp=%v err=%v", listResp, err)
	}
	listBody, _ := io.ReadAll(listResp.Body)
	listResp.Body.Close()
	if !strings.Contains(string(listBody), "klippy.log") {
		t.Fatalf("expected klippy.log in log list, got %s", string(listBody))
	}

	expResp, err := http.Get(rt.ListenURL + "/api/v1/devices/" + logView.Device.ID + "/logs/export?scope=full")
	if err != nil || expResp.StatusCode != http.StatusOK {
		t.Fatalf("GET logs/export failed: resp=%v err=%v", expResp, err)
	}
	zipBytes, _ := io.ReadAll(expResp.Body)
	expResp.Body.Close()
	if expResp.Header.Get("Content-Type") != "application/zip" || len(zipBytes) < 4 || string(zipBytes[:2]) != "PK" {
		t.Fatalf("expected valid zip download, ct=%s len=%d", expResp.Header.Get("Content-Type"), len(zipBytes))
	}

	// 5. MCP enable/disable toggle persists and guards /mcp access.
	disReq, _ := http.NewRequest(http.MethodPut, rt.ListenURL+"/api/v1/settings/mcp", strings.NewReader(`{"enabled":false}`))
	disReq.Header.Set("Content-Type", "application/json")
	disResp, err := http.DefaultClient.Do(disReq)
	if err != nil || disResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/settings/mcp false failed: resp=%v err=%v", disResp, err)
	}
	disResp.Body.Close()

	blockedResp, err := http.Post(rt.ListenURL+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil || blockedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when MCP disabled, got resp=%v err=%v", blockedResp, err)
	}
	blockedResp.Body.Close()

	enReq, _ := http.NewRequest(http.MethodPut, rt.ListenURL+"/api/v1/settings/mcp", strings.NewReader(`{"enabled":true}`))
	enReq.Header.Set("Content-Type", "application/json")
	enResp, err := http.DefaultClient.Do(enReq)
	if err != nil || enResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/settings/mcp true failed: resp=%v err=%v", enResp, err)
	}
	enResp.Body.Close()
}
