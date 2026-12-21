package vnc

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"printer-console/internal/device"
	sshpkg "printer-console/internal/ssh"
)

type mockRunner struct {
	mu             sync.Mutex
	installed      bool
	x0vncInstalled bool
	x11Ready       bool
	listening      bool
	listenScope    string
	managedPID     string
	commands       []string
	sudoStdin      string
}

func (m *mockRunner) RunCommand(_ context.Context, _ *device.Device, cmd string, stdin string) (sshpkg.ExecResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.commands = append(m.commands, cmd)
	if strings.Contains(cmd, "sudo -S") {
		m.sudoStdin = stdin
	}

	if strings.Contains(cmd, "X11_SOCK=") {
		sock := "0"
		xauth := "0"
		if m.x11Ready {
			sock = "1"
			xauth = "1"
		}
		bin := ""
		if m.installed {
			bin = "/usr/bin/x11vnc"
		}
		x0bin := ""
		if m.x0vncInstalled {
			x0bin = "/usr/bin/x0vncserver"
		}
		listen := ""
		if m.listening {
			if m.listenScope == "external" {
				listen = "LISTEN 0 128 0.0.0.0:5900 0.0.0.0:*"
			} else {
				listen = "LISTEN 0 128 127.0.0.1:5900 0.0.0.0:*"
			}
		}
		out := "X11_SOCK=" + sock + "\nXAUTH_READ=" + xauth + "\nX0VNC_BIN=" + x0bin + "\nX11VNC_BIN=" + bin + "\nLISTEN_LINE=" + listen + "\nMANAGED_PID=" + m.managedPID + "\n"
		return sshpkg.ExecResult{Stdout: out}, nil
	}
	if strings.Contains(cmd, "nohup x11vnc") || strings.Contains(cmd, "nohup x0vncserver") {
		m.listening = true
		m.listenScope = "loopback"
		m.managedPID = "4242"
		return sshpkg.ExecResult{}, nil
	}
	if strings.Contains(cmd, "apt-get install") {
		if strings.Contains(cmd, "sudo -n") {
			return sshpkg.ExecResult{ExitCode: 1}, errors.New("sudo password required")
		}
		m.installed = true
		return sshpkg.ExecResult{}, nil
	}
	if strings.Contains(cmd, "kill -TERM") {
		m.listening = false
		m.managedPID = ""
		return sshpkg.ExecResult{}, nil
	}
	return sshpkg.ExecResult{}, nil
}

func (m *mockRunner) DialTCP(_ context.Context, _ *device.Device, _ string) (net.Conn, error) {
	c1, c2 := net.Pipe()
	go func() {
		defer c2.Close()
		_, _ = c2.Write([]byte("RFB 003.008\n"))
		time.Sleep(20 * time.Millisecond)
	}()
	return c1, nil
}

func testDev() *device.Device {
	return &device.Device{
		ID:             "d1",
		Host:           "192.0.2.10",
		SSHPort:        22,
		SSHUser:        "anisoprint",
		VNCPort:        5900,
		X11Display:     ":0",
		XauthorityPath: "/home/anisoprint/.Xauthority",
		UseNoXDamage:   true,
	}
}

func TestLifecycleRequiresConsentBeforeInstallAndDetectsConflicts(t *testing.T) {
	r := &mockRunner{x11Ready: true, installed: false}
	mgr := NewLifecycleManager(r)

	// Must NOT auto-install when missing.
	_, err := mgr.EnsureRunning(context.Background(), testDev())
	if !errors.Is(err, ErrVNCNotInstalled) {
		t.Fatalf("expected ErrVNCNotInstalled, got %v", err)
	}

	// Explicit install works and passes sudo password via stdin while reporting progress stages.
	var phases []string
	var lastPct int
	if err := mgr.InstallX11VNCWithProgress(context.Background(), testDev(), "sudo-pass", func(phase string, pct int, _ string) {
		phases = append(phases, phase)
		lastPct = pct
	}); err != nil {
		t.Fatal(err)
	}
	if r.sudoStdin != "sudo-pass\n" {
		t.Fatalf("expected sudo password on stdin, got %q", r.sudoStdin)
	}
	if len(phases) < 3 || lastPct < 80 {
		t.Fatalf("expected progress callbacks with increasing percentages, got phases=%v lastPct=%d", phases, lastPct)
	}

	// Now EnsureRunning starts x11vnc with -localhost and probes RFB handshake.
	info, err := mgr.EnsureRunning(context.Background(), testDev())
	if err != nil {
		t.Fatalf("expected EnsureRunning to succeed, got %v", err)
	}
	if !info.RFBHandshake || info.RemotePID != 4242 {
		t.Fatalf("unexpected probe info: %+v", info)
	}

	// StopManaged stops tracked PID without using pkill.
	if err := mgr.StopManaged(context.Background(), testDev()); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range r.commands {
		if strings.Contains(cmd, "pkill") {
			t.Fatalf("forbidden pkill command found: %s", cmd)
		}
	}

	// External listen port conflict must fail cleanly.
	r.listening = true
	r.listenScope = "external"
	_, err = mgr.EnsureRunning(context.Background(), testDev())
	if !errors.Is(err, ErrPortConflict) {
		t.Fatalf("expected ErrPortConflict, got %v", err)
	}
}

func TestLifecycleLaunchFlagsAndRestartManaged(t *testing.T) {
	r := &mockRunner{x11Ready: true, installed: true}
	mgr := NewLifecycleManager(r)

	devNoX := testDev()
	devNoX.UseNoXDamage = true
	if _, err := mgr.EnsureRunning(context.Background(), devNoX); err != nil {
		t.Fatalf("EnsureRunning (UseNoXDamage=true) failed: %v", err)
	}

	var foundWithNoX bool
	for _, cmd := range r.commands {
		if strings.Contains(cmd, "nohup x11vnc") {
			foundWithNoX = true
			for _, flag := range []string{"-wait 10", "-defer 20", "-ncache 0", "-noxdamage"} {
				if !strings.Contains(cmd, flag) {
					t.Fatalf("expected launch cmd to contain %q, got %s", flag, cmd)
				}
			}
		}
	}
	if !foundWithNoX {
		t.Fatal("expected nohup x11vnc launch command")
	}

	r.commands = nil
	devFast := testDev()
	devFast.UseNoXDamage = false
	info, err := mgr.RestartManaged(context.Background(), devFast)
	if err != nil {
		t.Fatalf("RestartManaged failed: %v", err)
	}
	if !info.RFBHandshake || !info.Listening {
		t.Fatalf("expected RFBHandshake and Listening after restart, got %+v", info)
	}

	var sawStop, sawRestartLaunch bool
	for _, cmd := range r.commands {
		if strings.Contains(cmd, "pkill") {
			t.Fatalf("forbidden pkill command found: %s", cmd)
		}
		if strings.Contains(cmd, "kill -TERM") {
			sawStop = true
		}
		if strings.Contains(cmd, "nohup x11vnc") {
			sawRestartLaunch = true
			for _, flag := range []string{"-wait 10", "-defer 20", "-ncache 0"} {
				if !strings.Contains(cmd, flag) {
					t.Fatalf("expected restarted launch cmd to contain %q, got %s", flag, cmd)
				}
			}
			if strings.Contains(cmd, "-noxdamage") {
				t.Fatalf("expected restarted launch cmd with UseNoXDamage=false to omit -noxdamage, got %s", cmd)
			}
		}
	}
	if !sawStop || !sawRestartLaunch {
		t.Fatalf("expected stop and relaunch commands, got %v", r.commands)
	}
}

func TestLifecyclePrefersX0VNCServerWhenAvailable(t *testing.T) {
	r := &mockRunner{x11Ready: true, installed: true, x0vncInstalled: true}
	mgr := NewLifecycleManager(r)

	info, err := mgr.RestartManaged(context.Background(), testDev())
	if err != nil {
		t.Fatalf("RestartManaged with x0vncserver failed: %v", err)
	}
	if !info.RFBHandshake || info.X11VNCPath != "/usr/bin/x0vncserver" {
		t.Fatalf("expected x0vncserver path and RFBHandshake, got %+v", info)
	}

	var sawX0Launch bool
	for _, cmd := range r.commands {
		if strings.Contains(cmd, "pkill") {
			t.Fatalf("forbidden pkill command found: %s", cmd)
		}
		if strings.Contains(cmd, "nohup x0vncserver") {
			sawX0Launch = true
			for _, flag := range []string{"-rfbport 5900", "-localhost", "-SecurityTypes None", "-AlwaysShared=1"} {
				if !strings.Contains(cmd, flag) {
					t.Fatalf("expected x0vncserver launch cmd to contain %q, got %s", flag, cmd)
				}
			}
		}
	}
	if !sawX0Launch {
		t.Fatalf("expected nohup x0vncserver launch command, got %v", r.commands)
	}
}
