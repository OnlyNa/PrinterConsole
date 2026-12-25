package vnc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"printer-console/internal/device"
	"printer-console/internal/security"
	sshpkg "printer-console/internal/ssh"
)

var (
	ErrVNCNotInstalled = errors.New("x11vnc is not installed on the target device")
	ErrX11NotReady     = errors.New("X11 session or Xauthority is not ready on the target device")
	ErrPortConflict    = errors.New("target VNC port is occupied by an unmanaged process or wrong bind address")
)

// Runner abstracts SSH command execution and Direct TCP/IP dialing for testability.
type Runner interface {
	RunCommand(ctx context.Context, dev *device.Device, command string, stdin string) (sshpkg.ExecResult, error)
	DialTCP(ctx context.Context, dev *device.Device, remoteAddr string) (net.Conn, error)
}

// StreamingRunner is an optional Runner capability that streams stdout/stderr lines
// cleanly during long-running remote tasks such as apt-get x11vnc installation.
type StreamingRunner interface {
	RunCommandStreaming(ctx context.Context, dev *device.Device, command string, stdin string, onLine func(stream, line string)) (sshpkg.ExecResult, error)
}

// InstallProgressFunc receives live installation stage updates (0..100).
type InstallProgressFunc func(phase string, progress int, message string)

// LifecycleManager safely inspects, installs (with explicit consent), starts,
// verifies (via RFB handshake), and stops managed x11vnc processes over SSH.
// VNC 生命周期管理器：同一设备启动串行化，仅停止本平台受管进程，绝不盲目 pkill。
type LifecycleManager struct {
	runner   Runner
	mu       sync.Mutex
	devLocks map[string]*sync.Mutex
}

func NewLifecycleManager(runner Runner) *LifecycleManager {
	return &LifecycleManager{
		runner:   runner,
		devLocks: make(map[string]*sync.Mutex),
	}
}

func (m *LifecycleManager) lockFor(deviceID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	lk, ok := m.devLocks[deviceID]
	if !ok {
		lk = &sync.Mutex{}
		m.devLocks[deviceID] = lk
	}
	return lk
}

func displayNum(display string) string {
	s := strings.TrimPrefix(display, ":")
	if idx := strings.IndexByte(s, '.'); idx >= 0 {
		s = s[:idx]
	}
	return s
}

func pidFileFor(port int) string {
	return fmt.Sprintf("/tmp/printer-console-x11vnc-%d.pid", port)
}

// ProbeRFB performs a lightweight RFC 6143 ProtocolVersion banner check over
// an SSH Direct TCP/IP channel and closes the probe connection cleanly.
func (m *LifecycleManager) ProbeRFB(ctx context.Context, dev *device.Device) (string, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	addr := fmt.Sprintf("127.0.0.1:%d", dev.VNCPort)
	conn, err := m.runner.DialTCP(probeCtx, dev, addr)
	if err != nil {
		return "", err
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	var banner [12]byte
	if _, err := io.ReadFull(conn, banner[:]); err != nil {
		return "", fmt.Errorf("read RFB banner: %w", err)
	}
	s := string(banner[:])
	if !strings.HasPrefix(s, "RFB ") {
		return "", fmt.Errorf("unexpected banner %q on VNC port", strings.TrimSpace(s))
	}
	return strings.TrimSpace(s), nil
}

// ProbeStatus checks X11 readiness, x11vnc installation, listening socket,
// process ownership, and RFB handshake health without mutating the device.
func (m *LifecycleManager) ProbeStatus(ctx context.Context, dev *device.Device) (device.VNCProbeInfo, error) {
	var info device.VNCProbeInfo
	if err := validateDeviceParams(dev); err != nil {
		return info, err
	}

	dispNum := displayNum(dev.X11Display)
	sockPath := "/tmp/.X11-unix/X" + dispNum
	pidFile := pidFileFor(dev.VNCPort)

	script := fmt.Sprintf(`
set +e
if [ -S %s ]; then echo "X11_SOCK=1"; else echo "X11_SOCK=0"; fi
if [ -r %s ]; then echo "XAUTH_READ=1"; else echo "XAUTH_READ=0"; fi
X0VNC_BIN=$(command -v x0vncserver 2>/dev/null || true)
echo "X0VNC_BIN=$X0VNC_BIN"
BIN=$(command -v x11vnc 2>/dev/null || true)
echo "X11VNC_BIN=$BIN"
LISTEN_LINE=""
if command -v ss >/dev/null 2>&1; then
  LISTEN_LINE=$(ss -lntp 2>/dev/null | grep -E ":%d([[:space:]]|$)" | head -n 1 || true)
elif command -v netstat >/dev/null 2>&1; then
  LISTEN_LINE=$(netstat -lntp 2>/dev/null | grep -E ":%d([[:space:]]|$)" | head -n 1 || true)
fi
echo "LISTEN_LINE=$LISTEN_LINE"
if [ -f %s ]; then
  MPID=$(cat %s 2>/dev/null | tr -dc '0-9')
  if [ -n "$MPID" ] && ps -p "$MPID" -o comm= 2>/dev/null | grep -qE '^(x11vnc|x0vncserver)$'; then
    echo "MANAGED_PID=$MPID"
  else
    echo "MANAGED_PID="
  fi
else
  echo "MANAGED_PID="
fi
`, security.ShellQuote(sockPath), security.ShellQuote(dev.XauthorityPath), dev.VNCPort, dev.VNCPort, security.ShellQuote(pidFile), security.ShellQuote(pidFile))

	res, err := m.runner.RunCommand(ctx, dev, "sh -c "+security.ShellQuote(script), "")
	if err != nil {
		return info, fmt.Errorf("probe remote VNC state: %w (%s)", err, strings.TrimSpace(res.Stderr))
	}

	kv := parseKVLines(res.Stdout)
	x11Sock := kv["X11_SOCK"] == "1"
	xauthRead := kv["XAUTH_READ"] == "1"
	info.X11Ready = x11Sock && xauthRead
	if !x11Sock {
		info.X11Error = fmt.Sprintf("X11 socket %s not found", sockPath)
	} else if !xauthRead {
		info.X11Error = fmt.Sprintf("Xauthority %s missing or unreadable", dev.XauthorityPath)
	}

	if bin := kv["X0VNC_BIN"]; bin != "" {
		info.Installed = true
		info.X11VNCPath = bin
	} else if bin := kv["X11VNC_BIN"]; bin != "" {
		info.Installed = true
		info.X11VNCPath = bin
	}
	if pidStr := kv["MANAGED_PID"]; pidStr != "" {
		if pid, convErr := strconv.Atoi(pidStr); convErr == nil {
			info.ManagedByApp = true
			info.RemotePID = pid
		}
	}

	listenLine := kv["LISTEN_LINE"]
	if listenLine != "" {
		info.Listening = true
		if strings.Contains(listenLine, fmt.Sprintf("127.0.0.1:%d", dev.VNCPort)) ||
			strings.Contains(listenLine, fmt.Sprintf("[::1]:%d", dev.VNCPort)) {
			info.ListenScope = "loopback"
		} else {
			info.ListenScope = "external"
		}
	} else {
		info.ListenScope = "none"
	}

	if info.Listening && info.ListenScope == "loopback" {
		if ver, rfbErr := m.ProbeRFB(ctx, dev); rfbErr == nil {
			info.RFBHandshake = true
			info.RFBVersion = ver
		}
	}

	return info, nil
}

// EnsureRunning verifies X11 and x11vnc, starting a temporary loopback-only
// x11vnc process if none is listening yet. Never installs x11vnc automatically.
func (m *LifecycleManager) EnsureRunning(ctx context.Context, dev *device.Device) (device.VNCProbeInfo, error) {
	lk := m.lockFor(dev.ID)
	lk.Lock()
	defer lk.Unlock()
	return m.ensureRunningLocked(ctx, dev)
}

func (m *LifecycleManager) ensureRunningLocked(ctx context.Context, dev *device.Device) (device.VNCProbeInfo, error) {
	info, err := m.ProbeStatus(ctx, dev)
	if err != nil {
		return info, err
	}
	if !info.Installed {
		return info, ErrVNCNotInstalled
	}
	if info.Listening {
		if info.ListenScope == "loopback" && info.RFBHandshake {
			return info, nil
		}
		if info.ListenScope != "loopback" {
			return info, fmt.Errorf("%w: port %d is bound non-loopback (%s)", ErrPortConflict, dev.VNCPort, info.ListenScope)
		}
		// Listening on loopback but RFB handshake failed: port conflict or hung process.
		return info, fmt.Errorf("%w: port %d is listening on loopback but RFB handshake failed", ErrPortConflict, dev.VNCPort)
	}
	if !info.X11Ready {
		return info, fmt.Errorf("%w: %s", ErrX11NotReady, info.X11Error)
	}

	pidFile := pidFileFor(dev.VNCPort)
	var startScript string
	if strings.HasSuffix(info.X11VNCPath, "x0vncserver") {
		startScript = fmt.Sprintf(`
set -e
export DISPLAY=%s
export XAUTHORITY=%s
nohup x0vncserver -display %s -rfbport %d -localhost -SecurityTypes None -AlwaysShared=1 >/tmp/x0vncserver.log 2>&1 &
XPID=$!
echo "$XPID" > %s
`,
			security.ShellQuote(dev.X11Display),
			security.ShellQuote(dev.XauthorityPath),
			security.ShellQuote(dev.X11Display),
			dev.VNCPort,
			security.ShellQuote(pidFile),
		)
	} else {
		noXDamageFlag := ""
		if dev.UseNoXDamage {
			noXDamageFlag = "-noxdamage "
		}
		startScript = fmt.Sprintf(`
set -e
export DISPLAY=%s
nohup x11vnc -display %s -auth %s -forever -shared -rfbport %d -localhost -wait 10 -defer 20 -ncache 0 %s>/tmp/x11vnc.log 2>&1 &
XPID=$!
echo "$XPID" > %s
`,
			security.ShellQuote(dev.X11Display),
			security.ShellQuote(dev.X11Display),
			security.ShellQuote(dev.XauthorityPath),
			dev.VNCPort,
			noXDamageFlag,
			security.ShellQuote(pidFile),
		)
	}

	if res, runErr := m.runner.RunCommand(ctx, dev, "sh -c "+security.ShellQuote(startScript), ""); runErr != nil {
		return info, fmt.Errorf("launch x11vnc: %w (%s)", runErr, strings.TrimSpace(res.Stderr))
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return info, ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
		// Probe lightweight RFB banner over SSH Direct TCP/IP before spawning a
		// full remote shell ProbeStatus on the embedded printer host.
		if _, rfbErr := m.ProbeRFB(ctx, dev); rfbErr != nil {
			continue
		}
		cur, probeErr := m.ProbeStatus(ctx, dev)
		if probeErr == nil && cur.Listening && cur.ListenScope == "loopback" && cur.RFBHandshake {
			return cur, nil
		}
		info = cur
	}

	return info, fmt.Errorf("x11vnc started but RFB handshake did not become ready on 127.0.0.1:%d", dev.VNCPort)
}

// RestartManaged stops the managed x11vnc process (if any) and starts a fresh
// instance with current device parameters (e.g., updated -noxdamage or tuning flags).
func (m *LifecycleManager) RestartManaged(ctx context.Context, dev *device.Device) (device.VNCProbeInfo, error) {
	if err := validateDeviceParams(dev); err != nil {
		return device.VNCProbeInfo{}, err
	}
	lk := m.lockFor(dev.ID)
	lk.Lock()
	defer lk.Unlock()

	if err := m.stopManagedLocked(ctx, dev); err != nil {
		return device.VNCProbeInfo{}, err
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur, probeErr := m.ProbeStatus(ctx, dev)
		if probeErr != nil || !cur.Listening || !cur.ManagedByApp {
			break
		}
		select {
		case <-ctx.Done():
			return cur, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}

	return m.ensureRunningLocked(ctx, dev)
}

// InstallX11VNC installs x11vnc via apt-get ONLY after explicit user authorization.
// Sudo password (if required) is passed via stdin and never written to logs.
func (m *LifecycleManager) InstallX11VNC(ctx context.Context, dev *device.Device, sudoPassword string) error {
	return m.InstallX11VNCWithProgress(ctx, dev, sudoPassword, nil)
}

// InstallX11VNCWithProgress installs x11vnc with staged progress reporting for non-blocking UI feedback.
func (m *LifecycleManager) InstallX11VNCWithProgress(ctx context.Context, dev *device.Device, sudoPassword string, onProgress InstallProgressFunc) error {
	lk := m.lockFor(dev.ID)
	lk.Lock()
	defer lk.Unlock()

	report := func(phase string, progress int, msg string) {
		if onProgress != nil {
			onProgress(phase, progress, msg)
		}
	}

	if err := validateDeviceParams(dev); err != nil {
		return err
	}

	report("checking", 10, "正在检查目标设备状态...")
	// Check if already installed first.
	info, err := m.ProbeStatus(ctx, dev)
	if err == nil && info.Installed {
		report("verified", 90, "检测到 x11vnc 已安装，准备连接")
		return nil
	}

	report("apt_update", 25, "正在通过 apt-get 更新软件源...")
	curProgress := 25
	handleLine := func(_ string, rawLine string) {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			return
		}
		lower := strings.ToLower(line)
		// Never surface sudo password prompt text or sensitive fragments as status messages.
		if strings.Contains(lower, "[sudo]") || strings.Contains(lower, "password for") {
			return
		}
		switch {
		case strings.Contains(lower, "reading package lists") || strings.Contains(lower, "building dependency"):
			if curProgress < 35 {
				curProgress = 35
			}
			report("apt_prepare", curProgress, "正在解析软件包依赖...")
		case strings.HasPrefix(lower, "get:") || strings.HasPrefix(lower, "hit:") || strings.Contains(lower, "fetched"):
			if curProgress < 48 {
				curProgress += 3
			}
			report("apt_download", curProgress, truncateProgressLine("下载安装源: "+line))
		case strings.Contains(lower, "selecting previously unselected") || strings.Contains(lower, "preparing to unpack"):
			if curProgress < 58 {
				curProgress = 58
			}
			report("apt_unpack", curProgress, truncateProgressLine(line))
		case strings.HasPrefix(lower, "unpacking "):
			if curProgress < 70 {
				curProgress += 2
			}
			report("apt_unpack", curProgress, truncateProgressLine(line))
		case strings.HasPrefix(lower, "setting up "):
			if curProgress < 82 {
				curProgress += 3
			}
			report("apt_setup", curProgress, truncateProgressLine(line))
		case strings.Contains(lower, "processing triggers"):
			if curProgress < 86 {
				curProgress = 86
			}
			report("apt_setup", curProgress, "正在完成系统触发器配置...")
		}
	}

	runExec := func(cmd, stdin string) (sshpkg.ExecResult, error) {
		if sr, ok := m.runner.(StreamingRunner); ok {
			return sr.RunCommandStreaming(ctx, dev, cmd, stdin, handleLine)
		}
		return m.runner.RunCommand(ctx, dev, cmd, stdin)
	}

	installCmd := "DEBIAN_FRONTEND=noninteractive apt-get update -qq && (DEBIAN_FRONTEND=noninteractive apt-get install -y tigervnc-scraping-server || DEBIAN_FRONTEND=noninteractive apt-get install -y x11vnc)"
	// Try passwordless sudo first.
	if _, err := runExec("sudo -n bash -c "+security.ShellQuote(installCmd), ""); err == nil {
		report("verifying", 90, "正在校验 x11vnc 可用性...")
		if info, err := m.ProbeStatus(ctx, dev); err == nil && info.Installed {
			return nil
		}
	}
	if sudoPassword == "" {
		return fmt.Errorf("需要 sudo 密码才能安装 x11vnc（可在下方输入 sudo 密码或配置全局默认密码）")
	}

	report("sudo_install", 30, "已提权开始执行 apt-get install -y x11vnc...")
	curProgress = 30
	res, err := runExec("sudo -S -- bash -c "+security.ShellQuote(installCmd), sudoPassword+"\n")
	if err != nil {
		return fmt.Errorf("apt-get install x11vnc failed: %w (%s)", err, strings.TrimSpace(res.Stderr))
	}

	report("verifying", 90, "安装完成，正在验证 x11vnc...")
	info, err = m.ProbeStatus(ctx, dev)
	if err != nil {
		return err
	}
	if !info.Installed {
		return fmt.Errorf("x11vnc still unavailable after installation")
	}
	return nil
}

func truncateProgressLine(s string) string {
	const maxRunes = 96
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes-1]) + "…"
}

// StopManaged stops ONLY the x11vnc process tracked by this platform's PID file.
// Unmanaged processes are never killed.
func (m *LifecycleManager) StopManaged(ctx context.Context, dev *device.Device) error {
	lk := m.lockFor(dev.ID)
	lk.Lock()
	defer lk.Unlock()
	return m.stopManagedLocked(ctx, dev)
}

func (m *LifecycleManager) stopManagedLocked(ctx context.Context, dev *device.Device) error {
	pidFile := pidFileFor(dev.VNCPort)
	script := fmt.Sprintf(`
set +e
if [ ! -f %s ]; then exit 0; fi
MPID=$(cat %s 2>/dev/null | tr -dc '0-9')
if [ -n "$MPID" ] && ps -p "$MPID" -o comm= 2>/dev/null | grep -qE '^(x11vnc|x0vncserver)$'; then
  kill -TERM "$MPID" 2>/dev/null || true
fi
rm -f %s
`, security.ShellQuote(pidFile), security.ShellQuote(pidFile), security.ShellQuote(pidFile))

	_, err := m.runner.RunCommand(ctx, dev, "sh -c "+security.ShellQuote(script), "")
	return err
}

func validateDeviceParams(dev *device.Device) error {
	if dev == nil {
		return fmt.Errorf("device is nil")
	}
	if err := security.ValidatePort(dev.VNCPort, "vnc"); err != nil {
		return err
	}
	if err := security.ValidateX11Display(dev.X11Display); err != nil {
		return err
	}
	return security.ValidateXauthorityPath(dev.XauthorityPath)
}

func parseKVLines(out string) map[string]string {
	m := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if idx := strings.IndexByte(line, '='); idx > 0 {
			m[line[:idx]] = line[idx+1:]
		}
	}
	return m
}
