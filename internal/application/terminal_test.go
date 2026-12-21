package application

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"printer-console/internal/config"
	"printer-console/internal/device"
	"printer-console/internal/security"
	"printer-console/internal/storage"
)

type ptyReqPayload struct {
	Term   string
	Cols   uint32
	Rows   uint32
	Width  uint32
	Height uint32
	Modes  string
}

type winChangePayload struct {
	Cols   uint32
	Rows   uint32
	Width  uint32
	Height uint32
}

func setupMockPTYService(
	t *testing.T,
	trustHost bool,
	onShell func(ch gossh.Channel, reqs <-chan *gossh.Request, pty ptyReqPayload),
) (*Service, *device.Device) {
	t.Helper()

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
	t.Cleanup(func() { _ = ln.Close() })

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
						var pty ptyReqPayload
						for req := range r {
							switch req.Type {
							case "pty-req":
								_ = gossh.Unmarshal(req.Payload, &pty)
								if req.WantReply {
									_ = req.Reply(true, nil)
								}
							case "shell":
								if req.WantReply {
									_ = req.Reply(true, nil)
								}
								onShell(channel, r, pty)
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
	t.Cleanup(func() { _ = store.Close() })
	secrets, err := security.NewSecretStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(cfg, store, secrets, nil)
	t.Cleanup(svc.Close)

	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	if trustHost {
		pub := hostSigner.PublicKey()
		if err := svc.TrustHostKey(context.Background(), security.KnownHostRecord{
			HostPort:          knownhosts.Normalize(fmt.Sprintf("127.0.0.1:%d", port)),
			KeyType:           pub.Type(),
			FingerprintSHA256: gossh.FingerprintSHA256(pub),
			PublicKeyBase64:   base64.StdEncoding.EncodeToString(pub.Marshal()),
		}); err != nil {
			t.Fatal(err)
		}
	}

	view, err := svc.CreateDevice(context.Background(), device.DeviceInput{
		Name:       "TermPrinter",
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
	return svc, &view.Device
}

func TestTerminalPTYSessionResizeExitAndAudit(t *testing.T) {
	var (
		mu       sync.Mutex
		initPTY  ptyReqPayload
		lastWin  winChangePayload
		resized  = make(chan struct{}, 1)
	)

	svc, dev := setupMockPTYService(t, true, func(ch gossh.Channel, reqs <-chan *gossh.Request, pty ptyReqPayload) {
		mu.Lock()
		initPTY = pty
		mu.Unlock()

		go func() {
			for req := range reqs {
				if req.Type == "window-change" {
					var w winChangePayload
					_ = gossh.Unmarshal(req.Payload, &w)
					mu.Lock()
					lastWin = w
					mu.Unlock()
					select {
					case resized <- struct{}{}:
					default:
					}
					if req.WantReply {
						_ = req.Reply(true, nil)
					}
				} else if req.WantReply {
					_ = req.Reply(false, nil)
				}
			}
		}()

		_, _ = io.WriteString(ch, "prompt$ ")
		sc := bufio.NewScanner(ch)
		for sc.Scan() {
			line := sc.Text()
			if strings.TrimSpace(line) == "echo hello" {
				_, _ = io.WriteString(ch, "hello\r\n")
			} else if strings.TrimSpace(line) == "exit 7" {
				_, _ = ch.SendRequest("exit-status", false, gossh.Marshal(struct{ Code uint32 }{7}))
				return
			}
		}
	})

	ctx := context.Background()
	sess, err := svc.OpenTerminalPTY(ctx, dev.ID, "web-tab-1", 100, 32)
	if err != nil {
		t.Fatalf("OpenTerminalPTY failed: %v", err)
	}
	defer sess.Close("cleanup", nil)

	mu.Lock()
	gotInit := initPTY
	mu.Unlock()
	if gotInit.Term != "xterm-256color" || gotInit.Cols != 100 || gotInit.Rows != 32 {
		t.Fatalf("unexpected initial pty: %+v", gotInit)
	}

	if err := sess.Resize(120, 40); err != nil {
		t.Fatalf("Resize failed: %v", err)
	}
	select {
	case <-resized:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for window-change")
	}
	mu.Lock()
	gotWin := lastWin
	mu.Unlock()
	if gotWin.Cols != 120 || gotWin.Rows != 40 {
		t.Fatalf("unexpected window-change: %+v", gotWin)
	}

	if _, err := sess.Write([]byte("echo hello\nexit 7\n")); err != nil {
		t.Fatalf("Write failed: %v", err)
	}

	outBytes, err := io.ReadAll(sess.Output())
	if err != nil {
		t.Fatalf("ReadAll output failed: %v", err)
	}
	outStr := string(outBytes)
	if !strings.Contains(outStr, "prompt$ ") || !strings.Contains(outStr, "hello") {
		t.Fatalf("unexpected PTY output: %q", outStr)
	}

	waitErr := sess.Wait()
	var ee *gossh.ExitError
	if !errors.As(waitErr, &ee) || ee.ExitStatus() != 7 {
		t.Fatalf("expected exit status 7, got %v", waitErr)
	}
	sess.Close("remote_exit", waitErr)

	logs, err := svc.ListAuditLogs(ctx, dev.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	var sawOpen, sawClose bool
	for _, lg := range logs {
		if lg.Action == "terminal.pty.open" && lg.Result == "ok" {
			sawOpen = true
		}
		if lg.Action == "terminal.pty.close" && strings.Contains(lg.ParamsSummary, "exit=7") {
			sawClose = true
		}
	}
	if !sawOpen || !sawClose {
		t.Fatalf("expected terminal.pty.open and terminal.pty.close audit logs, got %+v", logs)
	}
}

func TestTerminalPTYClassifiesUntrustedHostKey(t *testing.T) {
	svc, dev := setupMockPTYService(t, false, func(ch gossh.Channel, reqs <-chan *gossh.Request, _ ptyReqPayload) {})

	_, err := svc.OpenTerminalPTY(context.Background(), dev.ID, "web-tab-2", 80, 24)
	if err == nil {
		t.Fatal("expected host key untrusted error")
	}

	view, getErr := svc.GetDevice(context.Background(), dev.ID)
	if getErr != nil {
		t.Fatal(getErr)
	}
	if view.Status.SummaryStatus != "HOST_KEY_UNTRUSTED" {
		t.Fatalf("expected HOST_KEY_UNTRUSTED status, got %q", view.Status.SummaryStatus)
	}
}
