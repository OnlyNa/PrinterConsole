package audit

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"printer-console/internal/storage"
)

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
