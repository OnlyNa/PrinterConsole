package ssh

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"

	"printer-console/internal/device"
	"printer-console/internal/security"
)

var (
	ErrAuthFailed = errors.New("ssh authentication failed")
)

// ExecResult captures stdout, stderr, and exit code of a remote command.
type ExecResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

const keepaliveFreshWindow = 10 * time.Second

type pooledConn struct {
	client      *gossh.Client
	agentConn   io.ReadWriteCloser
	fingerprint string
	lastOK      atomic.Int64
}

func (p *pooledConn) touch() {
	if p == nil {
		return
	}
	p.lastOK.Store(time.Now().UnixNano())
}

func (p *pooledConn) isFresh(window time.Duration) bool {
	if p == nil {
		return false
	}
	ts := p.lastOK.Load()
	return ts > 0 && time.Since(time.Unix(0, ts)) < window
}

// Manager maintains one reusable SSH client per device while allowing multiple
// independent SSH channels (command execution and Direct TCP/IP VNC tunnels).
// 每设备复用单条 SSH 连接并按设备加锁串行化建连，避免并发连接风暴与重复握手。
type Manager struct {
	mu          sync.Mutex
	conns       map[string]*pooledConn
	connecting  map[string]*sync.Mutex
	hostStore   security.HostKeyStore
	secretStore *security.SecretStore
	dialTimeout time.Duration
}

func NewManager(hostStore security.HostKeyStore, secretStore *security.SecretStore) *Manager {
	return &Manager{
		conns:       make(map[string]*pooledConn),
		connecting:  make(map[string]*sync.Mutex),
		hostStore:   hostStore,
		secretStore: secretStore,
		dialTimeout: 10 * time.Second,
	}
}

func (m *Manager) deviceLock(deviceID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	lk, ok := m.connecting[deviceID]
	if !ok {
		lk = &sync.Mutex{}
		m.connecting[deviceID] = lk
	}
	return lk
}

// EnsureConnected returns an active *ssh.Client for the device, connecting or
// reconnecting if necessary. Host key verification is strictly enforced.
func (m *Manager) EnsureConnected(ctx context.Context, dev *device.Device) (*gossh.Client, error) {
	if dev == nil {
		return nil, fmt.Errorf("device is nil")
	}

	lk := m.deviceLock(dev.ID)
	lk.Lock()
	defer lk.Unlock()

	m.mu.Lock()
	existing := m.conns[dev.ID]
	m.mu.Unlock()

	if existing != nil {
		if existing.isFresh(keepaliveFreshWindow) {
			return existing.client, nil
		}
		if isClientAlive(existing.client) {
			existing.touch()
			return existing.client, nil
		}
		m.dropConn(dev.ID, existing)
	}

	pc, err := m.dial(ctx, dev)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	m.conns[dev.ID] = pc
	m.mu.Unlock()
	return pc.client, nil
}

func isClientAlive(c *gossh.Client) bool {
	if c == nil {
		return false
	}
	ch := make(chan error, 1)
	go func() {
		_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
		ch <- err
	}()
	select {
	case err := <-ch:
		return err == nil
	case <-time.After(2 * time.Second):
		return false
	}
}

func (m *Manager) dial(ctx context.Context, dev *device.Device) (*pooledConn, error) {
	authMethods, agentConn, err := m.buildAuthMethods(dev)
	if err != nil {
		return nil, err
	}

	cfg := &gossh.ClientConfig{
		Config: gossh.Config{
			Ciphers: []string{
				"aes128-gcm@openssh.com",
				"chacha20-poly1305@openssh.com",
				"aes256-gcm@openssh.com",
				"aes128-ctr",
				"aes256-ctr",
			},
		},
		User:            dev.SSHUser,
		Auth:            authMethods,
		HostKeyCallback: security.NewHostKeyCallback(m.hostStore),
		Timeout:         m.dialTimeout,
	}

	addr := net.JoinHostPort(dev.Host, strconv.Itoa(dev.SSHPort))
	dialer := &net.Dialer{Timeout: m.dialTimeout, KeepAlive: 15 * time.Second}
	netConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		if agentConn != nil {
			_ = agentConn.Close()
		}
		return nil, fmt.Errorf("tcp dial %s: %w", addr, err)
	}
	if tc, ok := netConn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}

	// Tie SSH handshake to context deadline.
	if dl, ok := ctx.Deadline(); ok {
		_ = netConn.SetDeadline(dl)
	} else {
		_ = netConn.SetDeadline(time.Now().Add(m.dialTimeout))
	}

	sshConn, chans, reqs, err := gossh.NewClientConn(netConn, addr, cfg)
	if err != nil {
		_ = netConn.Close()
		if agentConn != nil {
			_ = agentConn.Close()
		}
		var untrusted *security.HostKeyUntrustedError
		var mismatch *security.HostKeyMismatchError
		if errors.As(err, &untrusted) || errors.As(err, &mismatch) {
			return nil, err
		}
		if strings.Contains(strings.ToLower(err.Error()), "unable to authenticate") {
			return nil, fmt.Errorf("%w: %v", ErrAuthFailed, err)
		}
		return nil, err
	}
	_ = netConn.SetDeadline(time.Time{})

	client := gossh.NewClient(sshConn, chans, reqs)
	pc := &pooledConn{client: client, agentConn: agentConn}
	pc.touch()
	return pc, nil
}

func (m *Manager) buildAuthMethods(dev *device.Device) ([]gossh.AuthMethod, io.ReadWriteCloser, error) {
	var methods []gossh.AuthMethod
	var openedAgent io.ReadWriteCloser

	addKeyFile := func(path string, passphrase string) bool {
		if path == "" {
			return false
		}
		keyBytes, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		var signer gossh.Signer
		if passphrase != "" {
			signer, err = gossh.ParsePrivateKeyWithPassphrase(keyBytes, []byte(passphrase))
		} else {
			signer, err = gossh.ParsePrivateKey(keyBytes)
		}
		if err != nil {
			return false
		}
		methods = append(methods, gossh.PublicKeys(signer))
		return true
	}

	var storedSecret string
	if dev.CredentialRef != "" && m.secretStore != nil {
		if sec, err := m.secretStore.Get(dev.CredentialRef); err == nil {
			storedSecret = sec
		}
	} else if m.secretStore != nil {
		// Fall back to user-configured global default credential for devices without
		// a per-device credential override.
		if sec, err := m.secretStore.Get(device.DefaultCredentialSecretRef); err == nil {
			storedSecret = sec
		}
	}

	// Priority: explicit/default SSH keys and SSH agent first, password only if configured.
	if dev.SSHKeyPath != "" {
		addKeyFile(expandHome(dev.SSHKeyPath), storedSecret)
	}
	if dev.AuthType == device.AuthKey || dev.AuthType == device.AuthAgent {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			for _, name := range []string{"id_ed25519", "id_rsa"} {
				cand := filepath.Join(home, ".ssh", name)
				if cand != expandHome(dev.SSHKeyPath) {
					addKeyFile(cand, "")
				}
			}
		}
		if ac, err := dialAgentConn(); err == nil {
			openedAgent = ac
			ag := agent.NewClient(ac)
			methods = append(methods, gossh.PublicKeysCallback(ag.Signers))
		}
	}

	if storedSecret != "" && (dev.AuthType == device.AuthPassword || dev.CredentialRef == "") {
		pw := storedSecret
		methods = append(methods, gossh.Password(pw))
		methods = append(methods, gossh.KeyboardInteractive(func(user, instruction string, questions []string, echos []bool) ([]string, error) {
			ans := make([]string, len(questions))
			for i := range ans {
				ans[i] = pw
			}
			return ans, nil
		}))
	}

	if len(methods) == 0 {
		if openedAgent != nil {
			_ = openedAgent.Close()
		}
		return nil, nil, fmt.Errorf("%w: no usable SSH key, agent, or credential configured", ErrAuthFailed)
	}
	return methods, openedAgent, nil
}

func expandHome(p string) string {
	if p == "" || p[0] != '~' {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if len(p) == 1 {
		return home
	}
	if p[1] == '/' || p[1] == '\\' {
		return filepath.Join(home, p[2:])
	}
	return p
}

// PTYShell represents an interactive remote SSH shell backed by a pseudo-terminal.
type PTYShell struct {
	session   *gossh.Session
	stdin     io.WriteCloser
	pr        *io.PipeReader
	pw        *io.PipeWriter
	doneCh    chan struct{}
	waitErr   error
	closeOnce sync.Once
}

func normalizePTYSize(cols, rows int) (int, int) {
	if cols <= 0 {
		cols = 80
	} else if cols < 10 {
		cols = 10
	} else if cols > 500 {
		cols = 500
	}
	if rows <= 0 {
		rows = 24
	} else if rows < 4 {
		rows = 4
	} else if rows > 200 {
		rows = 200
	}
	return cols, rows
}

// StartPTYShell opens an interactive PTY shell on the device's pooled SSH connection.
func (m *Manager) StartPTYShell(ctx context.Context, dev *device.Device, term string, cols, rows int) (*PTYShell, error) {
	if strings.TrimSpace(term) == "" {
		term = "xterm-256color"
	}
	cols, rows = normalizePTYSize(cols, rows)

	client, err := m.EnsureConnected(ctx, dev)
	if err != nil {
		return nil, err
	}

	sess, err := client.NewSession()
	if err != nil {
		// Stale pooled connection: invalidate once and retry.
		m.CloseDevice(dev.ID)
		client, err = m.EnsureConnected(ctx, dev)
		if err != nil {
			return nil, err
		}
		sess, err = client.NewSession()
		if err != nil {
			return nil, err
		}
	}

	modes := gossh.TerminalModes{
		gossh.ECHO:          1,
		gossh.TTY_OP_ISPEED: 14400,
		gossh.TTY_OP_OSPEED: 14400,
	}
	if err := sess.RequestPty(term, rows, cols, modes); err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("request pty: %w", err)
	}

	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("open stdin pipe: %w", err)
	}

	pr, pw := io.Pipe()
	sess.Stdout = pw
	sess.Stderr = pw

	if err := sess.Shell(); err != nil {
		_ = stdin.Close()
		_ = pw.Close()
		_ = pr.Close()
		_ = sess.Close()
		return nil, fmt.Errorf("start shell: %w", err)
	}

	shell := &PTYShell{
		session: sess,
		stdin:   stdin,
		pr:      pr,
		pw:      pw,
		doneCh:  make(chan struct{}),
	}

	go func() {
		shell.waitErr = sess.Wait()
		close(shell.doneCh)
		_ = pw.Close()
	}()

	return shell, nil
}

// Output returns a stream of combined PTY stdout/stderr bytes.
func (s *PTYShell) Output() io.Reader {
	return s.pr
}

// Write forwards raw terminal input bytes to the remote shell stdin.
func (s *PTYShell) Write(p []byte) (int, error) {
	if s.stdin == nil {
		return 0, io.ErrClosedPipe
	}
	return s.stdin.Write(p)
}

// Resize notifies the remote PTY of updated terminal dimensions.
func (s *PTYShell) Resize(cols, rows int) error {
	cols, rows = normalizePTYSize(cols, rows)
	return s.session.WindowChange(rows, cols)
}

// Wait blocks until the remote shell exits and returns its exit error, if any.
func (s *PTYShell) Wait() error {
	<-s.doneCh
	return s.waitErr
}

// Close terminates the PTY shell and releases underlying pipes and session resources.
func (s *PTYShell) Close() error {
	s.closeOnce.Do(func() {
		if s.stdin != nil {
			_ = s.stdin.Close()
		}
		_ = s.session.Signal(gossh.SIGHUP)
		_ = s.session.Close()
		_ = s.pw.Close()
		_ = s.pr.Close()
	})
	return nil
}

// RunCommand executes a fixed-template command on the remote printer with context timeout.
func (m *Manager) RunCommand(ctx context.Context, dev *device.Device, command string, stdin string) (ExecResult, error) {
	return m.RunCommandStreaming(ctx, dev, command, stdin, nil)
}

// RunCommandStreaming executes a remote command and optionally streams stdout/stderr lines
// cleanly so callers can surface live installation progress without losing buffered output.
func (m *Manager) RunCommandStreaming(ctx context.Context, dev *device.Device, command string, stdin string, onLine func(stream, line string)) (ExecResult, error) {
	client, err := m.EnsureConnected(ctx, dev)
	if err != nil {
		return ExecResult{}, err
	}

	sess, err := client.NewSession()
	if err != nil {
		// Stale pooled connection: invalidate once and retry.
		m.CloseDevice(dev.ID)
		client, err = m.EnsureConnected(ctx, dev)
		if err != nil {
			return ExecResult{}, err
		}
		sess, err = client.NewSession()
		if err != nil {
			return ExecResult{}, err
		}
	}
	defer sess.Close()

	var stdout, stderr bytes.Buffer
	var bufMu sync.Mutex
	var pipeWG sync.WaitGroup
	if onLine != nil {
		outPipe, errOut := sess.StdoutPipe()
		errPipe, errErr := sess.StderrPipe()
		if errOut == nil && errErr == nil {
			pump := func(name string, r io.Reader, dst *bytes.Buffer) {
				defer pipeWG.Done()
				sc := bufio.NewScanner(r)
				sc.Buffer(make([]byte, 0, 16*1024), 128*1024)
				for sc.Scan() {
					line := sc.Text()
					bufMu.Lock()
					dst.WriteString(line)
					dst.WriteByte('\n')
					bufMu.Unlock()
					onLine(name, line)
				}
			}
			pipeWG.Add(2)
			go pump("stdout", outPipe, &stdout)
			go pump("stderr", errPipe, &stderr)
		} else {
			sess.Stdout = &stdout
			sess.Stderr = &stderr
		}
	} else {
		sess.Stdout = &stdout
		sess.Stderr = &stderr
	}

	if stdin != "" {
		sess.Stdin = strings.NewReader(stdin)
	}

	done := make(chan error, 1)
	go func() {
		err := sess.Run(command)
		pipeWG.Wait()
		done <- err
	}()

	select {
	case <-ctx.Done():
		_ = sess.Signal(gossh.SIGKILL)
		_ = sess.Close()
		return ExecResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: -1}, ctx.Err()
	case err := <-done:
		bufMu.Lock()
		res := ExecResult{
			Stdout:   stdout.String(),
			Stderr:   stderr.String(),
			ExitCode: 0,
		}
		bufMu.Unlock()
		if err != nil {
			var exitErr *gossh.ExitError
			if errors.As(err, &exitErr) {
				res.ExitCode = exitErr.ExitStatus()
				return res, err
			}
			res.ExitCode = -1
			return res, err
		}
		return res, nil
	}
}

// RunCommandStreamStdout streams remote command stdout directly into an io.Writer
// without buffering large archives (e.g. log tarballs) in memory.
func (m *Manager) RunCommandStreamStdout(ctx context.Context, dev *device.Device, command string, stdout io.Writer) error {
	client, err := m.EnsureConnected(ctx, dev)
	if err != nil {
		return err
	}

	sess, err := client.NewSession()
	if err != nil {
		m.CloseDevice(dev.ID)
		client, err = m.EnsureConnected(ctx, dev)
		if err != nil {
			return err
		}
		sess, err = client.NewSession()
		if err != nil {
			return err
		}
	}
	defer sess.Close()

	var stderr bytes.Buffer
	sess.Stdout = stdout
	sess.Stderr = &stderr

	done := make(chan error, 1)
	go func() {
		done <- sess.Run(command)
	}()

	select {
	case <-ctx.Done():
		_ = sess.Signal(gossh.SIGKILL)
		_ = sess.Close()
		return ctx.Err()
	case err := <-done:
		if err != nil {
			errMsg := strings.TrimSpace(stderr.String())
			if errMsg != "" {
				return fmt.Errorf("%w: %s", err, errMsg)
			}
			return err
		}
		return nil
	}
}

func (m *Manager) touchDevice(deviceID string) {
	m.mu.Lock()
	pc := m.conns[deviceID]
	m.mu.Unlock()
	if pc != nil {
		pc.touch()
	}
}

// DialTCP opens an independent SSH Direct TCP/IP channel to the target remote
// loopback address (e.g., 127.0.0.1:5900), without creating any local TCP port.
func (m *Manager) DialTCP(ctx context.Context, dev *device.Device, remoteAddr string) (net.Conn, error) {
	dialOnce := func(client *gossh.Client) (net.Conn, error) {
		type dialRes struct {
			conn net.Conn
			err  error
		}
		ch := make(chan dialRes, 1)
		go func() {
			c, e := client.Dial("tcp", remoteAddr)
			ch <- dialRes{conn: c, err: e}
		}()

		select {
		case <-ctx.Done():
			go func() {
				r := <-ch
				if r.conn != nil {
					_ = r.conn.Close()
				}
			}()
			return nil, ctx.Err()
		case r := <-ch:
			if r.err != nil {
				return nil, r.err
			}
			return r.conn, nil
		}
	}

	client, err := m.EnsureConnected(ctx, dev)
	if err != nil {
		return nil, err
	}
	conn, err := dialOnce(client)
	if err == nil {
		m.touchDevice(dev.ID)
		return conn, nil
	}
	if ctx.Err() == nil && !isClientAlive(client) {
		m.CloseDevice(dev.ID)
		client, err = m.EnsureConnected(ctx, dev)
		if err != nil {
			return nil, err
		}
		conn, err = dialOnce(client)
		if err == nil {
			m.touchDevice(dev.ID)
			return conn, nil
		}
	}
	return nil, err
}

// IsConnected returns whether an active SSH client exists in the pool.
func (m *Manager) IsConnected(deviceID string) bool {
	m.mu.Lock()
	pc := m.conns[deviceID]
	m.mu.Unlock()
	return pc != nil
}

// ProbeHostKeyMatches connects to newHost:sshPort solely to inspect its SSH server
// host key and verify whether it cryptographically matches expectedPubB64.
// Returns the probed KnownHostRecord if matched, or HostKeyMismatchError if different.
func (m *Manager) ProbeHostKeyMatches(ctx context.Context, newHost string, sshPort int, expected security.KnownHostRecord) (security.KnownHostRecord, error) {
	addr := net.JoinHostPort(newHost, strconv.Itoa(sshPort))
	hostPort := knownhosts.Normalize(addr)

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return security.KnownHostRecord{}, fmt.Errorf("probe SSH host key %s: %w", addr, err)
	}
	defer rawConn.Close()
	_ = rawConn.SetDeadline(time.Now().Add(5 * time.Second))

	var captured gossh.PublicKey
	errSentinel := errors.New("host-key-captured")
	cfg := &gossh.ClientConfig{
		User: "probe",
		HostKeyCallback: func(_ string, _ net.Addr, key gossh.PublicKey) error {
			captured = key
			return errSentinel
		},
		Timeout: 5 * time.Second,
	}

	sshConn, chans, reqs, hsErr := gossh.NewClientConn(rawConn, addr, cfg)
	if hsErr == nil && sshConn != nil {
		go gossh.DiscardRequests(reqs)
		go func() {
			for ch := range chans {
				_ = ch.Reject(gossh.Prohibited, "probe")
			}
		}()
		_ = sshConn.Close()
	}

	if captured == nil {
		return security.KnownHostRecord{}, fmt.Errorf("did not receive SSH host key from %s: %v", addr, hsErr)
	}

	actualB64 := base64.StdEncoding.EncodeToString(captured.Marshal())
	actualFP := gossh.FingerprintSHA256(captured)
	if actualB64 != expected.PublicKeyBase64 {
		return security.KnownHostRecord{}, &security.HostKeyMismatchError{
			HostPort:            hostPort,
			KeyType:             captured.Type(),
			ExpectedFingerprint: expected.FingerprintSHA256,
			ActualFingerprint:   actualFP,
			ActualPublicKeyB64:  actualB64,
		}
	}

	return security.KnownHostRecord{
		HostPort:          hostPort,
		KeyType:           captured.Type(),
		FingerprintSHA256: actualFP,
		PublicKeyBase64:   actualB64,
		TrustedAt:         time.Now().UTC().Format(time.RFC3339Nano),
	}, nil
}

func (m *Manager) dropConn(deviceID string, pc *pooledConn) {
	m.mu.Lock()
	if m.conns[deviceID] == pc {
		delete(m.conns, deviceID)
	}
	m.mu.Unlock()
	if pc != nil {
		if pc.client != nil {
			_ = pc.client.Close()
		}
		if pc.agentConn != nil {
			_ = pc.agentConn.Close()
		}
	}
}

// CloseDevice closes and removes the cached SSH connection for a device.
func (m *Manager) CloseDevice(deviceID string) {
	m.mu.Lock()
	pc := m.conns[deviceID]
	delete(m.conns, deviceID)
	m.mu.Unlock()
	if pc != nil {
		if pc.client != nil {
			_ = pc.client.Close()
		}
		if pc.agentConn != nil {
			_ = pc.agentConn.Close()
		}
	}
}

// CloseAll shuts down all pooled SSH connections cleanly.
func (m *Manager) CloseAll() {
	m.mu.Lock()
	conns := make([]*pooledConn, 0, len(m.conns))
	for id, pc := range m.conns {
		conns = append(conns, pc)
		delete(m.conns, id)
	}
	m.mu.Unlock()
	for _, pc := range conns {
		if pc.client != nil {
			_ = pc.client.Close()
		}
		if pc.agentConn != nil {
			_ = pc.agentConn.Close()
		}
	}
}

// RunWithInput transfers a bounded-memory stream on its own SSH channel.
// Never retry a command after it may have started.
func (m *Manager) RunWithInput(ctx context.Context, dev *device.Device, cmd string, src io.Reader) ([]byte, error) {
	return m.RunWithInputStream(ctx, dev, cmd, src, nil)
}

type lineWriter struct {
	buf     bytes.Buffer
	partial []byte
	onLine  func(string)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	if w.onLine == nil {
		return len(p), nil
	}
	w.partial = append(w.partial, p...)
	for {
		idx := bytes.IndexByte(w.partial, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimSpace(string(w.partial[:idx]))
		remaining := w.partial[idx+1:]
		w.partial = append(w.partial[:0], remaining...)
		if line != "" {
			w.onLine(line)
		}
	}
	return len(p), nil
}

// RunWithInputStream transfers a bounded-memory stream on its own SSH channel
// and invokes onLine for each newline-delimited stdout line as it arrives.
func (m *Manager) RunWithInputStream(ctx context.Context, dev *device.Device, cmd string, src io.Reader, onLine func(string)) ([]byte, error) {
	client, err := m.EnsureConnected(ctx, dev)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	// A stalled SSH channel open has no per-channel cancellation API.
	stopOpen := context.AfterFunc(ctx, func() { _ = client.Close() })
	sess, err := client.NewSession()
	stopOpen()
	if err != nil {
		m.CloseDevice(dev.ID)
		return nil, err
	}
	defer sess.Close()
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	stdout := &lineWriter{onLine: onLine}
	sess.Stdout = stdout
	sess.Stdin = src
	stop := context.AfterFunc(ctx, func() { _ = sess.Close() })
	defer stop()
	// Wait for the stdin pump to stop before returning ownership to the caller.
	err = sess.Run(cmd)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return stdout.buf.Bytes(), nil
}
