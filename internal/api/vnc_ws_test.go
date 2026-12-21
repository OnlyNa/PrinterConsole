package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"

	"printer-console/internal/application"
	"printer-console/internal/config"
	"printer-console/internal/device"
	"printer-console/internal/security"
	"printer-console/internal/storage"
)

func newTestAPIServer(t *testing.T) (*Server, *application.Service, *httptest.Server) {
	t.Helper()
	dataDir := t.TempDir()
	cfg := config.Config{
		ListenAddr:         "127.0.0.1:0",
		DataDir:            dataDir,
		DBPath:             filepath.Join(dataDir, "test.db"),
		LeaseTTL:           time.Minute,
		AuditMaxRows:       1000,
		AuditRetentionDays: 7,
		RFBIdleTimeout:     10 * time.Second,
	}
	store, err := storage.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	secrets, err := security.NewSecretStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	svc := application.NewService(cfg, store, secrets, nil)
	t.Cleanup(svc.Close)

	srv := NewServer(cfg, svc, nil, nil, nil)
	httpSrv := httptest.NewServer(srv.Handler())
	t.Cleanup(httpSrv.Close)
	return srv, svc, httpSrv
}

func TestVNCWebSocketUpgradesBeforeTunnelDial(t *testing.T) {
	_, svc, httpSrv := newTestAPIServer(t)
	wsBase := "ws" + strings.TrimPrefix(httpSrv.URL, "http")

	// 1. Unknown device must still fail fast with HTTP 404 before upgrading.
	_, resp, err := websocket.DefaultDialer.Dial(wsBase+"/ws/v1/vnc/nonexistent?session_id=test-404", nil)
	if err == nil {
		t.Fatal("expected dial error for unknown device")
	}
	if resp == nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected HTTP 404 for unknown device, got resp=%v err=%v", resp, err)
	}

	// 2. Device pointing to a silent/stalling TCP listener (accepts TCP, never sends SSH banner).
	hungLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer hungLn.Close()

	var acceptedMu sync.Mutex
	var acceptedConns []net.Conn
	defer func() {
		acceptedMu.Lock()
		for _, c := range acceptedConns {
			_ = c.Close()
		}
		acceptedMu.Unlock()
	}()
	go func() {
		for {
			c, err := hungLn.Accept()
			if err != nil {
				return
			}
			acceptedMu.Lock()
			acceptedConns = append(acceptedConns, c)
			acceptedMu.Unlock()
		}
	}()
	_, hungPortStr, _ := net.SplitHostPort(hungLn.Addr().String())
	hungPort, _ := strconv.Atoi(hungPortStr)

	hungDev, err := svc.CreateDevice(context.Background(), device.DeviceInput{
		Name:      "HungSSHDevice",
		Host:      "127.0.0.1",
		SSHPort:   hungPort,
		SSHUser:   "anisoprint",
		AuthType:  device.AuthKey,
		VNCPort:   5900,
		GroupName: "Lab",
		AIMode:    device.AIReadOnly,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 3. Second device pointing to a closed TCP port.
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, closedPortStr, _ := net.SplitHostPort(closedLn.Addr().String())
	closedPort, _ := strconv.Atoi(closedPortStr)
	_ = closedLn.Close()

	closedDev, err := svc.CreateDevice(context.Background(), device.DeviceInput{
		Name:      "ClosedSSHDevice",
		Host:      "127.0.0.1",
		SSHPort:   closedPort,
		SSHUser:   "anisoprint",
		AuthType:  device.AuthKey,
		VNCPort:   5900,
		GroupName: "Lab",
		AIMode:    device.AIReadOnly,
	})
	if err != nil {
		t.Fatal(err)
	}

	dialer := websocket.Dialer{
		Subprotocols:     []string{"binary"},
		HandshakeTimeout: 2 * time.Second,
	}

	// Hung SSH host must finish WS HTTP 101 handshake immediately (< 1s) instead of blocking 20s.
	startHung := time.Now()
	hungWS, hungResp, err := dialer.Dial(wsBase+"/ws/v1/vnc/"+hungDev.Device.ID+"?session_id=test-hung", nil)
	hungElapsed := time.Since(startHung)
	if err != nil {
		t.Fatalf("expected immediate WS upgrade for stalling host, got err=%v resp=%v", err, hungResp)
	}
	defer hungWS.Close()
	if hungResp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101 Switching Protocols, got %d", hungResp.StatusCode)
	}
	if hungWS.Subprotocol() != "binary" {
		t.Fatalf("expected binary subprotocol, got %q", hungWS.Subprotocol())
	}
	if hungElapsed >= time.Second {
		t.Fatalf("WS upgrade took %v; expected < 1s", hungElapsed)
	}

	// Closed SSH host also upgrades immediately and closes cleanly with CloseInternalServerErr.
	startClosed := time.Now()
	closedWS, closedResp, err := dialer.Dial(wsBase+"/ws/v1/vnc/"+closedDev.Device.ID+"?session_id=test-closed", nil)
	closedElapsed := time.Since(startClosed)
	if err != nil {
		t.Fatalf("expected immediate WS upgrade for unreachable host, got err=%v resp=%v", err, closedResp)
	}
	defer closedWS.Close()
	if closedElapsed >= time.Second {
		t.Fatalf("WS upgrade for closed host took %v; expected < 1s", closedElapsed)
	}

	_ = closedWS.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _, readErr := closedWS.ReadMessage()
	var closeErr *websocket.CloseError
	if !errors.As(readErr, &closeErr) {
		t.Fatalf("expected websocket.CloseError after failed tunnel dial, got %v", readErr)
	}
	if closeErr.Code != websocket.CloseInternalServerErr {
		t.Fatalf("expected close code %d, got %d (text=%q)", websocket.CloseInternalServerErr, closeErr.Code, closeErr.Text)
	}
}

func TestTruncateWSCloseReason(t *testing.T) {
	if got := truncateWSCloseReason("  short error  ", 120); got != "short error" {
		t.Fatalf("unexpected short result: %q", got)
	}
	if got := truncateWSCloseReason("abc", 0); got != "" {
		t.Fatalf("expected empty string for maxBytes=0, got %q", got)
	}

	longASCII := strings.Repeat("a", 200)
	gotASCII := truncateWSCloseReason(longASCII, 120)
	if len(gotASCII) != 120 || !utf8.ValidString(gotASCII) {
		t.Fatalf("unexpected ASCII truncation: len=%d valid=%v", len(gotASCII), utf8.ValidString(gotASCII))
	}

	// 50 Chinese characters = 150 UTF-8 bytes; truncating at 20 bytes must not split a rune.
	chinese := strings.Repeat("连", 50)
	gotCN := truncateWSCloseReason(chinese, 20)
	if len(gotCN) > 20 || len(gotCN) != 18 || !utf8.ValidString(gotCN) {
		t.Fatalf("unexpected Chinese truncation: len=%d valid=%v got=%q", len(gotCN), utf8.ValidString(gotCN), gotCN)
	}
}
