package application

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
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"printer-console/internal/config"
	"printer-console/internal/device"
	"printer-console/internal/security"
	"printer-console/internal/storage"
)

var rePwdSentinel = regexp.MustCompile(`'(__PC_PWD_[a-f0-9]+__:)' "\$\(pwd\)"`)

func setupMockTerminalService(t *testing.T, handler func(ch gossh.Channel, reqs <-chan *gossh.Request, cmd string)) (*Service, *device.Device) {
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
						for req := range r {
							if req.Type == "exec" {
								if req.WantReply {
									_ = req.Reply(true, nil)
								}
								var payload struct{ Cmd string }
								_ = gossh.Unmarshal(req.Payload, &payload)
								handler(channel, r, payload.Cmd)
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
	t.Cleanup(func() { _ = store.Close() })
	secrets, err := security.NewSecretStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(cfg, store, secrets, nil)
	t.Cleanup(svc.Close)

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

func TestTerminalCommandCwdStreamingCancelAndAudit(t *testing.T) {
	svc, dev := setupMockTerminalService(t, func(ch gossh.Channel, reqs <-chan *gossh.Request, cmd string) {
		if strings.TrimSpace(cmd) == "pwd" {
			_, _ = io.WriteString(ch, "/home/anisoprint\n")
			_, _ = ch.SendRequest("exit-status", false, gossh.Marshal(struct{ Code uint32 }{0}))
			return
		}

		marker := ""
		if m := rePwdSentinel.FindStringSubmatch(cmd); len(m) == 2 {
			marker = m[1]
		}

		switch {
		case strings.Contains(cmd, "cd /var/log"):
			_, _ = io.WriteString(ch, marker+"/var/log\n")
			_, _ = ch.SendRequest("exit-status", false, gossh.Marshal(struct{ Code uint32 }{0}))
		case strings.Contains(cmd, "echo-inline-and-err"):
			_, _ = io.WriteString(ch, "inline-out")
			_, _ = io.WriteString(ch, marker+"/var/log\n")
			_, _ = io.WriteString(ch.Stderr(), "warn-line\n")
			_, _ = ch.SendRequest("exit-status", false, gossh.Marshal(struct{ Code uint32 }{7}))
		case strings.Contains(cmd, "tail -f"):
			_, _ = io.WriteString(ch, "stream-1\n")
			for req := range reqs {
				if req.Type == "signal" {
					break
				}
			}
		default:
			_, _ = ch.SendRequest("exit-status", false, gossh.Marshal(struct{ Code uint32 }{0}))
		}
	})

	ctx := context.Background()
	info, err := svc.ResolveTerminalInitialCwd(ctx, dev.ID)
	if err != nil {
		t.Fatalf("ResolveTerminalInitialCwd failed: %v", err)
	}
	if info.InitialCwd != "/home/anisoprint" {
		t.Fatalf("unexpected initial cwd: %q", info.InitialCwd)
	}

	var lines []string
	res1, err := svc.RunTerminalCommand(ctx, dev.ID, "web-tab-1", info.InitialCwd, "cd /var/log", func(stream, line string) {
		lines = append(lines, stream+":"+line)
	})
	if err != nil {
		t.Fatalf("cd command failed: %v", err)
	}
	if res1.Cwd != "/var/log" || res1.ExitCode != 0 {
		t.Fatalf("unexpected res1: %+v", res1)
	}
	if len(lines) != 0 {
		t.Fatalf("sentinel line leaked into output: %v", lines)
	}

	lines = nil
	res2, err := svc.RunTerminalCommand(ctx, dev.ID, "web-tab-1", res1.Cwd, "echo-inline-and-err secret-token-123", func(stream, line string) {
		lines = append(lines, stream+":"+line)
	})
	if err != nil {
		t.Fatalf("echo-inline-and-err unexpected err: %v", err)
	}
	if res2.ExitCode != 7 || res2.Cwd != "/var/log" {
		t.Fatalf("unexpected res2: %+v", res2)
	}
	if len(lines) != 2 || lines[0] != "stdout:inline-out" || lines[1] != "stderr:warn-line" {
		t.Fatalf("unexpected lines: %v", lines)
	}

	cancelCtx, cancel := context.WithCancel(ctx)
	lines = nil
	gotStream := make(chan struct{}, 1)
	doneCh := make(chan TerminalExecResult, 1)
	errCh := make(chan error, 1)
	go func() {
		r, e := svc.RunTerminalCommand(cancelCtx, dev.ID, "web-tab-1", res2.Cwd, "tail -f /var/log/syslog", func(stream, line string) {
			lines = append(lines, stream+":"+line)
			select {
			case gotStream <- struct{}{}:
			default:
			}
		})
		doneCh <- r
		errCh <- e
	}()

	select {
	case <-gotStream:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for streaming line")
	}
	cancel()

	res3 := <-doneCh
	err3 := <-errCh
	if err3 != context.Canceled || !res3.Cancelled || res3.Cwd != "/var/log" {
		t.Fatalf("expected cancelled result preserving cwd, got res=%+v err=%v", res3, err3)
	}

	logs, err := svc.ListAuditLogs(ctx, dev.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	foundExec := false
	for _, lg := range logs {
		if lg.Action == "terminal.exec" {
			foundExec = true
			if strings.Contains(lg.ParamsSummary, "secret-token-123") {
				t.Fatalf("audit log leaked raw command text: %s", lg.ParamsSummary)
			}
			if !strings.Contains(lg.ParamsSummary, "<redacted len=") {
				t.Fatalf("expected redacted command summary, got: %s", lg.ParamsSummary)
			}
		}
	}
	if !foundExec {
		t.Fatal("expected terminal.exec audit log entries")
	}
}
