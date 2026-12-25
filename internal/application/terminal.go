package application

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	gossh "golang.org/x/crypto/ssh"

	"printer-console/internal/ssh"
	"printer-console/internal/storage"
)

// TerminalPTYSession represents an active interactive SSH PTY terminal session
// for a managed device, including lifecycle auditing.
type TerminalPTYSession struct {
	DeviceID  string
	Host      string
	SSHUser   string
	ClientID  string
	svc       *Service
	shell     *ssh.PTYShell
	startedAt time.Time
	closeOnce sync.Once
}

// OpenTerminalPTY opens an interactive SSH PTY shell on the target device and
// records a session-open audit log entry.
func (s *Service) OpenTerminalPTY(
	ctx context.Context,
	deviceID, clientID string,
	cols, rows int,
) (*TerminalPTYSession, error) {
	if s.Firmware.Busy(deviceID) {
		return nil, errors.New("固件任务尚未完成")
	}
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return nil, err
	}
	if clientID == "" {
		clientID = "web-operator"
	}

	shell, err := s.ssh.StartPTYShell(ctx, dev, "xterm-256color", cols, rows)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			s.classifySSHError(deviceID, err)
		}
		s.audit.Record(context.Background(), storage.AuditRecord{
			ActorType:     "web",
			ClientID:      clientID,
			DeviceID:      deviceID,
			Action:        "terminal.pty.open",
			ParamsSummary: fmt.Sprintf("cols=%d rows=%d", cols, rows),
			Result:        "error",
			ErrorMsg:      err.Error(),
		})
		return nil, err
	}

	s.audit.Record(context.Background(), storage.AuditRecord{
		ActorType:     "web",
		ClientID:      clientID,
		DeviceID:      deviceID,
		Action:        "terminal.pty.open",
		ParamsSummary: fmt.Sprintf("cols=%d rows=%d", cols, rows),
		Result:        "ok",
	})

	return &TerminalPTYSession{
		DeviceID:  dev.ID,
		Host:      dev.Host,
		SSHUser:   dev.SSHUser,
		ClientID:  clientID,
		svc:       s,
		shell:     shell,
		startedAt: time.Now(),
	}, nil
}

// Output returns the combined PTY stdout/stderr byte stream.
func (t *TerminalPTYSession) Output() io.Reader {
	return t.shell.Output()
}

// Write forwards raw input bytes to the remote shell stdin.
func (t *TerminalPTYSession) Write(p []byte) (int, error) {
	if t.svc.Firmware.Busy(t.DeviceID) {
		return 0, errors.New("固件任务尚未完成")
	}
	return t.shell.Write(p)
}

// Resize updates the remote PTY dimensions.
func (t *TerminalPTYSession) Resize(cols, rows int) error {
	return t.shell.Resize(cols, rows)
}

// Wait blocks until the remote shell terminates and returns its exit error.
func (t *TerminalPTYSession) Wait() error {
	return t.shell.Wait()
}

// Close terminates the PTY session idempotently and records a session-close audit log.
func (t *TerminalPTYSession) Close(reason string, exitErr error) {
	t.closeOnce.Do(func() {
		_ = t.shell.Close()

		durMs := time.Since(t.startedAt).Milliseconds()
		exitCode := 0
		auditResult := "ok"
		auditErr := ""

		if exitErr != nil {
			var ee *gossh.ExitError
			if errors.As(exitErr, &ee) {
				exitCode = ee.ExitStatus()
				if exitCode != 0 {
					auditResult = "nonzero"
					auditErr = fmt.Sprintf("exit status %d", exitCode)
				}
			} else {
				exitCode = -1
				auditResult = "error"
				auditErr = exitErr.Error()
			}
		}

		if reason == "" {
			reason = "closed"
		}

		t.svc.audit.Record(context.Background(), storage.AuditRecord{
			ActorType:     "web",
			ClientID:      t.ClientID,
			DeviceID:      t.DeviceID,
			Action:        "terminal.pty.close",
			ParamsSummary: fmt.Sprintf("reason=%s exit=%d ms=%d", reason, exitCode, durMs),
			Result:        auditResult,
			ErrorMsg:      auditErr,
		})
	})
}
