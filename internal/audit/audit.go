package audit

import (
	"context"
	"log/slog"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"printer-console/internal/storage"
)

var (
	bearerPattern     = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{6,}`)
	kvSecretPattern   = regexp.MustCompile(`(?i)\b(password|passwd|pwd|token|secret|api[_-]?key|passphrase)\s*[:=]\s*([^\s,;]+)`)
	privateKeyPattern = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
)

// RedactText strips tokens, passwords, and private key blocks before persistence or export.
func RedactText(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return raw
	}
	out := privateKeyPattern.ReplaceAllString(raw, "[REDACTED_PRIVATE_KEY]")
	out = bearerPattern.ReplaceAllString(out, "$1 [REDACTED]")
	out = kvSecretPattern.ReplaceAllString(out, "$1=[REDACTED]")
	return out
}

// Logger writes structured redacted audit events into SQLite and slog.
type Logger struct {
	store      *storage.Store
	log        *slog.Logger
	maxRows    int
	maxAgeDays int
	writeCount atomic.Int64
}

func NewLogger(store *storage.Store, log *slog.Logger, maxRows, maxAgeDays int) *Logger {
	if log == nil {
		log = slog.Default()
	}
	return &Logger{
		store:      store,
		log:        log,
		maxRows:    maxRows,
		maxAgeDays: maxAgeDays,
	}
}

// Record logs an audit event. Callers must pass pre-redacted ParamsSummary (e.g.
// never include passwords, private keys, tokens, or raw typed text).
func (l *Logger) Record(ctx context.Context, rec storage.AuditRecord) {
	if rec.Timestamp.IsZero() {
		rec.Timestamp = time.Now().UTC()
	}
	rec.ParamsSummary = RedactText(rec.ParamsSummary)
	rec.ErrorMsg = RedactText(rec.ErrorMsg)
	l.log.Info("audit",
		"actor_type", rec.ActorType,
		"client_id", rec.ClientID,
		"device_id", rec.DeviceID,
		"lease_id", rec.LeaseID,
		"action", rec.Action,
		"params", rec.ParamsSummary,
		"result", rec.Result,
		"error", rec.ErrorMsg,
	)
	if l.store == nil {
		return
	}
	dbCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := l.store.InsertAudit(dbCtx, rec); err != nil {
		l.log.Warn("failed to persist audit record", "err", err)
		return
	}
	if l.writeCount.Add(1)%200 == 0 {
		_ = l.store.PruneAudit(dbCtx, l.maxRows, l.maxAgeDays)
	}
}
