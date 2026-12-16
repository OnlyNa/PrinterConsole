package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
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

var reWSPwdSentinel = regexp.MustCompile(`'(__PC_PWD_[a-f0-9]+__:)' "\$\(pwd\)"`)

func TestTerminalWebSocketFlow(t *testing.T) {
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
							if req.Type == "exec" {
								if req.WantReply {
									_ = req.Reply(true, nil)
								}
								var payload struct{ Cmd string }
								_ = gossh.Unmarshal(req.Payload, &payload)
								cmd := payload.Cmd
								if strings.TrimSpace(cmd) == "pwd" {
									_, _ = io.WriteString(channel, "/home/anisoprint\n")
									_, _ = channel.SendRequest("exit-status", false, gossh.Marshal(struct{ Code uint32 }{0}))
									return
								}
								marker := ""
								if m := reWSPwdSentinel.FindStringSubmatch(cmd); len(m) == 2 {
									marker = m[1]
								}
								switch {
								case strings.Contains(cmd, "cd /opt/klipper"):
									_, _ = io.WriteString(channel, marker+"/opt/klipper\n")
									_, _ = channel.SendRequest("exit-status", false, gossh.Marshal(struct{ Code uint32 }{0}))
								case strings.Contains(cmd, "pwd-check"):
									if strings.Contains(cmd, "'/opt/klipper'") {
										_, _ = io.WriteString(channel, "/opt/klipper\n")
									} else {
										_, _ = io.WriteString(channel, "/home/anisoprint\n")
									}
									_, _ = io.WriteString(channel, marker+"/opt/klipper\n")
									_, _ = channel.SendRequest("exit-status", false, gossh.Marshal(struct{ Code uint32 }{0}))
								case strings.Contains(cmd, "follow-logs"):
									_, _ = io.WriteString(channel, "line-1\n")
									for sig := range r {
										if sig.Type == "signal" {
											break
										}
									}
								default:
									_, _ = channel.SendRequest("exit-status", false, gossh.Marshal(struct{ Code uint32 }{0}))
								}
								return
							}
							if req.WantReply {
								_ = req.Reply(false, nil)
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

	wsURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/ws/v1/devices/" + view.Device.ID + "/terminal?session_id=web-test"
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial failed: %v", err)
	}
	defer ws.Close()

	var initMsg terminalServerMsg
	if err := ws.ReadJSON(&initMsg); err != nil {
		t.Fatal(err)
	}
	if initMsg.Type != "init" || initMsg.Cwd != "/home/anisoprint" {
		t.Fatalf("unexpected init msg: %+v", initMsg)
	}

	// 1. Change directory
	if err := ws.WriteJSON(terminalClientMsg{Type: "exec", ID: "c1", Command: "cd /opt/klipper"}); err != nil {
		t.Fatal(err)
	}
	for {
		var m terminalServerMsg
		if err := ws.ReadJSON(&m); err != nil {
			t.Fatal(err)
		}
		if m.Type == "exit" {
			if m.Cwd != "/opt/klipper" || m.ExitCode != 0 {
				t.Fatalf("expected cwd /opt/klipper, got %+v", m)
			}
			break
		}
	}

	// 2. Verify persisted directory
	if err := ws.WriteJSON(terminalClientMsg{Type: "exec", ID: "c2", Command: "pwd-check"}); err != nil {
		t.Fatal(err)
	}
	var outLines []string
	for {
		var m terminalServerMsg
		if err := ws.ReadJSON(&m); err != nil {
			t.Fatal(err)
		}
		if m.Type == "output" {
			outLines = append(outLines, m.Line)
		}
		if m.Type == "exit" {
			break
		}
	}
	if len(outLines) != 1 || outLines[0] != "/opt/klipper" {
		t.Fatalf("expected persisted cwd output, got %v", outLines)
	}

	// 3. Streaming + busy check + cancel
	if err := ws.WriteJSON(terminalClientMsg{Type: "exec", ID: "c3", Command: "follow-logs"}); err != nil {
		t.Fatal(err)
	}
	gotOut := false
	for !gotOut {
		var m terminalServerMsg
		if err := ws.ReadJSON(&m); err != nil {
			t.Fatal(err)
		}
		if m.Type == "output" && m.Line == "line-1" {
			gotOut = true
		}
	}

	if err := ws.WriteJSON(terminalClientMsg{Type: "exec", ID: "c4", Command: "ls"}); err != nil {
		t.Fatal(err)
	}
	var busyMsg terminalServerMsg
	if err := ws.ReadJSON(&busyMsg); err != nil {
		t.Fatal(err)
	}
	if busyMsg.Type != "error" || busyMsg.Code != "busy" {
		t.Fatalf("expected busy error, got %+v", busyMsg)
	}

	if err := ws.WriteJSON(terminalClientMsg{Type: "cancel"}); err != nil {
		t.Fatal(err)
	}
	for {
		var m terminalServerMsg
		if err := ws.ReadJSON(&m); err != nil {
			t.Fatal(err)
		}
		if m.Type == "exit" {
			if !m.Cancelled || m.Cwd != "/opt/klipper" {
				t.Fatalf("expected cancelled exit preserving cwd, got %+v", m)
			}
			break
		}
	}
}
