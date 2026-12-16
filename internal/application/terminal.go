package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	gossh "golang.org/x/crypto/ssh"

	"printer-console/internal/security"
	"printer-console/internal/storage"
)

const maxTerminalCommandBytes = 16 * 1024

// TerminalSessionInfo describes the remote target and initial working directory
// for a Web debugging terminal session.
type TerminalSessionInfo struct {
	DeviceID   string `json:"device_id"`
	Host       string `json:"host"`
	SSHUser    string `json:"ssh_user"`
	InitialCwd string `json:"initial_cwd"`
}

// TerminalExecResult captures the outcome and updated working directory of one command.
type TerminalExecResult struct {
	Cwd        string `json:"cwd"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	Cancelled  bool   `json:"cancelled"`
}

// ResolveTerminalInitialCwd verifies SSH reachability for the device and returns its
// default login working directory.
func (s *Service) ResolveTerminalInitialCwd(ctx context.Context, deviceID string) (TerminalSessionInfo, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return TerminalSessionInfo{}, err
	}

	res, err := s.ssh.RunCommand(ctx, dev, "pwd", "")
	if err != nil {
		var exitErr *gossh.ExitError
		if !errors.As(err, &exitErr) && !errors.Is(err, context.Canceled) {
			s.classifySSHError(deviceID, err)
		}
		return TerminalSessionInfo{}, err
	}

	cwd := strings.TrimSpace(res.Stdout)
	if idx := strings.LastIndexByte(cwd, '\n'); idx >= 0 {
		cwd = strings.TrimSpace(cwd[idx+1:])
	}
	return TerminalSessionInfo{
		DeviceID:   dev.ID,
		Host:       dev.Host,
		SSHUser:    dev.SSHUser,
		InitialCwd: cwd,
	}, nil
}

// RunTerminalCommand executes one shell command over the device's pooled SSH connection,
// streaming stdout/stderr lines in real time, preserving working directory changes across
// invocations, and recording a redacted audit log entry.
func (s *Service) RunTerminalCommand(
	ctx context.Context,
	deviceID, clientID, cwd, command string,
	onLine func(stream, line string),
) (TerminalExecResult, error) {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return TerminalExecResult{Cwd: cwd, ExitCode: -1}, fmt.Errorf("command cannot be empty")
	}
	if len(command) > maxTerminalCommandBytes {
		return TerminalExecResult{Cwd: cwd, ExitCode: -1}, fmt.Errorf("command exceeds maximum length (%d bytes)", maxTerminalCommandBytes)
	}
	if clientID == "" {
		clientID = "web-operator"
	}

	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return TerminalExecResult{Cwd: cwd, ExitCode: -1}, err
	}

	marker := "__PC_PWD_" + strings.ReplaceAll(uuid.NewString(), "-", "") + "__:"
	wrapped := buildTerminalWrapper(cwd, command, marker)

	var (
		mu       sync.Mutex
		finished bool
		nextCwd  = cwd
	)

	filteredOnLine := func(stream, line string) {
		mu.Lock()
		if finished {
			mu.Unlock()
			return
		}
		mu.Unlock()

		if stream == "stdout" {
			if idx := strings.Index(line, marker); idx >= 0 {
				prefix := line[:idx]
				parsed := strings.TrimSpace(line[idx+len(marker):])
				if parsed != "" {
					mu.Lock()
					nextCwd = parsed
					mu.Unlock()
				}
				if prefix != "" && onLine != nil {
					onLine(stream, prefix)
				}
				return
			}
		}
		if onLine != nil {
			onLine(stream, line)
		}
	}

	startedAt := time.Now()
	execRes, execErr := s.ssh.RunCommandStreaming(ctx, dev, wrapped, "", filteredOnLine)
	durMs := time.Since(startedAt).Milliseconds()

	mu.Lock()
	finished = true
	resolvedCwd := nextCwd
	mu.Unlock()

	cancelled := errors.Is(execErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
	result := TerminalExecResult{
		Cwd:        resolvedCwd,
		ExitCode:   execRes.ExitCode,
		DurationMs: durMs,
		Cancelled:  cancelled,
	}

	auditResult := "ok"
	auditErr := ""
	if cancelled {
		auditResult = "cancelled"
		auditErr = "cancelled by operator"
		result.Cwd = cwd
	} else if execErr != nil {
		var exitErr *gossh.ExitError
		if errors.As(execErr, &exitErr) {
			auditResult = "nonzero"
			auditErr = fmt.Sprintf("exit status %d", result.ExitCode)
		} else {
			auditResult = "error"
			auditErr = execErr.Error()
			s.classifySSHError(deviceID, execErr)
		}
	}

	s.audit.Record(context.Background(), storage.AuditRecord{
		ActorType:     "web",
		ClientID:      clientID,
		DeviceID:      deviceID,
		Action:        "terminal.exec",
		ParamsSummary: fmt.Sprintf("cmd=%s cwd=%s exit=%d ms=%d", security.RedactText(trimmed), result.Cwd, result.ExitCode, durMs),
		Result:        auditResult,
		ErrorMsg:      auditErr,
	})

	if cancelled {
		return result, context.Canceled
	}
	var exitErr *gossh.ExitError
	if execErr != nil && !errors.As(execErr, &exitErr) {
		return result, execErr
	}
	return result, nil
}

func buildTerminalWrapper(cwd, command, marker string) string {
	var b strings.Builder
	b.WriteString("export SYSTEMD_PAGER= PAGER=cat\n")
	if strings.TrimSpace(cwd) != "" {
		b.WriteString("cd -- ")
		b.WriteString(security.ShellQuote(cwd))
		b.WriteString(" || exit $?\n")
	}
	b.WriteString("{\n")
	b.WriteString(command)
	if !strings.HasSuffix(command, "\n") {
		b.WriteByte('\n')
	}
	b.WriteString("}\n")
	b.WriteString("__pc_ec=$?\n")
	b.WriteString("printf '%s%s\\n' ")
	b.WriteString(security.ShellQuote(marker))
	b.WriteString(" \"$(pwd)\"\n")
	b.WriteString("exit $__pc_ec\n")
	return b.String()
}
