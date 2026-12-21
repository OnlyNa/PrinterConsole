package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"printer-console/internal/application"
	"printer-console/internal/config"
	"printer-console/internal/device"
	"printer-console/internal/security"
	"printer-console/internal/storage"
)

func TestTerminalPTYWebSocketFlow(t *testing.T) {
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

	sshCfg := &gossh.ServerConfig{
		PublicKeyCallback: func(_ gossh.ConnMetadata, key gossh.PublicKey) (*gossh.Permissions, error) {
			if bytes.Equal(key.Marshal(), expectedPub.Marshal()) {
				return &gossh.Permissions{}, nil
			}
			return nil, fmt.Errorf("unauthorized")
		},
	}
	sshCfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var (
		mu         sync.Mutex
		initCols   uint32
		initRows   uint32
		resizeCols uint32
		resizeRows uint32
		resizedCh  = make(chan struct{}, 1)
	)

	go func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, chans, reqs, err := gossh.NewServerConn(c, sshCfg)
				if err != nil {
					return
				}
				go gossh.DiscardRequests(reqs)
				for chReq := range chans {
					if chReq.ChannelType() != "session" {
						_ = chReq.Reject(gossh.UnknownChannelType, "unsupported")
						continue
					}
					ch, chReqs, err := chReq.Accept()
					if err != nil {
						continue
					}
					go func(channel gossh.Channel, r <-chan *gossh.Request) {
						defer channel.Close()
						for req := range r {
							switch req.Type {
							case "pty-req":
								var p struct {
									Term   string
									Cols   uint32
									Rows   uint32
									Width  uint32
									Height uint32
									Modes  string
								}
								_ = gossh.Unmarshal(req.Payload, &p)
								mu.Lock()
								initCols = p.Cols
								initRows = p.Rows
								mu.Unlock()
								if req.WantReply {
									_ = req.Reply(true, nil)
								}
							case "shell":
								if req.WantReply {
									_ = req.Reply(true, nil)
								}
								go func() {
									for sigReq := range r {
										if sigReq.Type == "window-change" {
											var w struct {
												Cols   uint32
												Rows   uint32
												Width  uint32
												Height uint32
											}
											_ = gossh.Unmarshal(sigReq.Payload, &w)
											mu.Lock()
											resizeCols = w.Cols
											resizeRows = w.Rows
											mu.Unlock()
											select {
											case resizedCh <- struct{}{}:
											default:
											}
											if sigReq.WantReply {
												_ = sigReq.Reply(true, nil)
											}
										} else if sigReq.WantReply {
											_ = sigReq.Reply(false, nil)
										}
									}
								}()

								_, _ = io.WriteString(channel, "anisoprint@host:~$ ")
								sc := bufio.NewScanner(channel)
								for sc.Scan() {
									cmd := strings.TrimSpace(sc.Text())
									if cmd == "uname" {
										_, _ = io.WriteString(channel, "Linux\r\n")
									} else if cmd == "exit" {
										_, _ = channel.SendRequest("exit-status", false, gossh.Marshal(struct{ Code uint32 }{0}))
										return
									}
								}
								return
							default:
								if req.WantReply {
									_ = req.Reply(false, nil)
								}
							}
						}
					}(ch, chReqs)
				}
			}(raw)
		}
	}()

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
	defer store.Close()
	secrets, err := security.NewSecretStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	svc := application.NewService(cfg, store, secrets, nil)
	defer svc.Close()

	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	pub := hostSigner.PublicKey()
	if err := svc.TrustHostKey(context.Background(), security.KnownHostRecord{
		HostPort:          knownhosts.Normalize(fmt.Sprintf("127.0.0.1:%d", port)),
		KeyType:           pub.Type(),
		FingerprintSHA256: gossh.FingerprintSHA256(pub),
		PublicKeyBase64:   base64.StdEncoding.EncodeToString(pub.Marshal()),
	}); err != nil {
		t.Fatal(err)
	}
	view, err := svc.CreateDevice(context.Background(), device.DeviceInput{
		Name:       "WSTermPrinter",
		Host:       "127.0.0.1",
		SSHPort:    port,
		SSHUser:    "anisoprint",
		AuthType:   device.AuthKey,
		SSHKeyPath: keyPath,
		VNCPort:    5900,
		GroupName:  "Lab",
		AIMode:     device.AIReadOnly,
	})
	if err != nil {
		t.Fatal(err)
	}

	srv := NewServer(cfg, svc, nil, nil, nil)
	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	wsURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/ws/v1/devices/" + view.Device.ID + "/terminal?session_id=web-test&cols=100&rows=30"
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial failed: %v", err)
	}
	defer ws.Close()

	var readyMsg terminalServerMsg
	if err := ws.ReadJSON(&readyMsg); err != nil {
		t.Fatal(err)
	}
	if readyMsg.Type != "ready" || readyMsg.SSHUser != "anisoprint" || readyMsg.Host != "127.0.0.1" {
		t.Fatalf("unexpected ready msg: %+v", readyMsg)
	}

	mu.Lock()
	c0, r0 := initCols, initRows
	mu.Unlock()
	if c0 != 100 || r0 != 30 {
		t.Fatalf("expected initial pty 100x30, got %dx%d", c0, r0)
	}

	// Read initial shell prompt as BinaryMessage.
	var promptBuf strings.Builder
	for !strings.Contains(promptBuf.String(), "anisoprint@host:~$ ") {
		mType, payload, err := ws.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		if mType != websocket.BinaryMessage {
			t.Fatalf("expected binary output frame, got type %d (%s)", mType, string(payload))
		}
		promptBuf.Write(payload)
	}

	// Resize PTY via JSON frame.
	if err := ws.WriteJSON(terminalClientMsg{Type: "resize", Cols: 132, Rows: 42}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-resizedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSH window-change")
	}
	mu.Lock()
	c1, r1 := resizeCols, resizeRows
	mu.Unlock()
	if c1 != 132 || r1 != 42 {
		t.Fatalf("expected resized pty 132x42, got %dx%d", c1, r1)
	}

	// Execute command via input JSON frame and verify binary stdout.
	if err := ws.WriteJSON(terminalClientMsg{Type: "input", Data: "uname\n"}); err != nil {
		t.Fatal(err)
	}
	var outBuf strings.Builder
	for !strings.Contains(outBuf.String(), "Linux\r\n") {
		mType, payload, err := ws.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		if mType == websocket.BinaryMessage {
			outBuf.Write(payload)
		}
	}

	// Exit remote shell and expect JSON exit event with exit_code=0.
	if err := ws.WriteJSON(terminalClientMsg{Type: "input", Data: "exit\n"}); err != nil {
		t.Fatal(err)
	}
	for {
		mType, payload, err := ws.ReadMessage()
		if err != nil {
			t.Fatalf("expected exit event before close, got err: %v", err)
		}
		if mType == websocket.TextMessage {
			var exitMsg terminalServerMsg
			if err := json.Unmarshal(payload, &exitMsg); err == nil && exitMsg.Type == "exit" {
				if exitMsg.ExitCode == nil || *exitMsg.ExitCode != 0 {
					t.Fatalf("expected exit_code 0, got %+v", exitMsg)
				}
				break
			}
		}
	}
}
