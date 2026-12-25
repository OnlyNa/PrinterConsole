package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"printer-console/internal/device"
	"printer-console/internal/security"
)

var ErrNotFound = errors.New("record not found")

// AuditRecord represents one persisted audit log entry.
type AuditRecord struct {
	ID            int64     `json:"id"`
	Timestamp     time.Time `json:"timestamp"`
	ActorType     string    `json:"actor_type"` // web | mcp | system
	ClientID      string    `json:"client_id"`
	DeviceID      string    `json:"device_id"`
	LeaseID       string    `json:"lease_id,omitempty"`
	Action        string    `json:"action"`
	ParamsSummary string    `json:"params_summary,omitempty"`
	Result        string    `json:"result"` // ok | denied | error
	ErrorMsg      string    `json:"error_msg,omitempty"`
}

// Store encapsulates SQLite persistence using pure-Go modernc.org/sqlite.
// Single writer connection (SetMaxOpenConns(1)) + WAL prevents SQLITE_BUSY under
// concurrent HTTP, WebSocket, and MCP access.
type Store struct {
	db *sql.DB
}

// Open opens (or creates) the SQLite database and runs schema migrations.
func Open(dbPath string) (*Store, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	dsn := dbPath
	if dbPath != ":memory:" {
		dsn = fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-8000)&_pragma=foreign_keys(ON)", filepath.ToSlash(dbPath))
	} else {
		dsn = "file::memory:?_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)"
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) migrate(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS firmware_tasks (task_id TEXT NOT NULL, device_id TEXT NOT NULL, payload BLOB NOT NULL, PRIMARY KEY(task_id,device_id));`,
		`CREATE TABLE IF NOT EXISTS devices (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			host TEXT NOT NULL,
			ssh_port INTEGER NOT NULL DEFAULT 22,
			ssh_user TEXT NOT NULL,
			auth_type TEXT NOT NULL DEFAULT 'key',
			ssh_key_path TEXT NOT NULL DEFAULT '',
			credential_ref TEXT NOT NULL DEFAULT '',
			vnc_port INTEGER NOT NULL DEFAULT 5900,
			x11_display TEXT NOT NULL DEFAULT ':0',
			xauthority_path TEXT NOT NULL DEFAULT '/home/anisoprint/.Xauthority',
			use_noxdamage INTEGER NOT NULL DEFAULT 0,
			group_name TEXT NOT NULL DEFAULT '默认分组',
			notes TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL DEFAULT 0,
			ai_mode TEXT NOT NULL DEFAULT 'READ_ONLY',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			last_online_at TEXT
		);`,
		`CREATE TABLE IF NOT EXISTS known_hosts (
			host_port TEXT PRIMARY KEY,
			key_type TEXT NOT NULL,
			fingerprint_sha256 TEXT NOT NULL,
			public_key_base64 TEXT NOT NULL,
			trusted_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS audit_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp TEXT NOT NULL,
			actor_type TEXT NOT NULL,
			client_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			lease_id TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			params_summary TEXT NOT NULL DEFAULT '',
			result TEXT NOT NULL,
			error_msg TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE INDEX IF NOT EXISTS idx_audit_logs_ts ON audit_logs(timestamp DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_audit_logs_dev ON audit_logs(device_id, id DESC);`,
		`CREATE TABLE IF NOT EXISTS settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS discovered_devices (
			discovery_id TEXT PRIMARY KEY,
			service_name TEXT NOT NULL,
			hostname TEXT NOT NULL DEFAULT '',
			uuid TEXT NOT NULL DEFAULT '',
			primary_ip TEXT NOT NULL DEFAULT '',
			ipv4_json TEXT NOT NULL DEFAULT '[]',
			ipv6_json TEXT NOT NULL DEFAULT '[]',
			port INTEGER NOT NULL DEFAULT 7125,
			https_port INTEGER NOT NULL DEFAULT 0,
			route_prefix TEXT NOT NULL DEFAULT '',
			version TEXT NOT NULL DEFAULT '',
			mac_address TEXT NOT NULL DEFAULT '',
			interface_name TEXT NOT NULL DEFAULT '',
			discovery_source TEXT NOT NULL DEFAULT 'moonraker_mdns',
			moonraker_reachable INTEGER NOT NULL DEFAULT 0,
			moonraker_auth_required INTEGER NOT NULL DEFAULT 0,
			moonraker_error TEXT NOT NULL DEFAULT '',
			discovery_state TEXT NOT NULL DEFAULT 'DISCOVERED',
			network_state TEXT NOT NULL DEFAULT 'UNKNOWN',
			managed_device_id TEXT NOT NULL DEFAULT '',
			identity_conflict INTEGER NOT NULL DEFAULT 0,
			conflict_reason TEXT NOT NULL DEFAULT '',
			ttl INTEGER NOT NULL DEFAULT 120,
			first_seen TEXT NOT NULL,
			last_seen TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS gcode_presets (
			id TEXT PRIMARY KEY,
			device_id TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL,
			script TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_gcode_presets_dev ON gcode_presets(device_id, sort_order, created_at);`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate sqlite: %w", err)
		}
	}
	if err := s.ensureDeviceColumns(ctx); err != nil {
		return err
	}
	return s.migrateDefaultAnisoprintNames(ctx)
}

func (s *Store) migrateDefaultAnisoprintNames(ctx context.Context) error {
	const migrationKey = "migration_default_name_ip_v1"
	if _, ok, err := s.GetSetting(ctx, migrationKey); err != nil {
		return fmt.Errorf("check %s: %w", migrationKey, err)
	} else if ok {
		return nil
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `
		UPDATE devices
		SET name = TRIM(host), updated_at = ?
		WHERE LOWER(TRIM(name)) IN ('anisoprint', 'anisoprint.local')
		  AND TRIM(host) != ''`, now); err != nil {
		return fmt.Errorf("migrate default anisoprint names: %w", err)
	}
	if err := s.SetSetting(ctx, migrationKey, "1"); err != nil {
		return fmt.Errorf("record %s: %w", migrationKey, err)
	}
	return nil
}

func (s *Store) ensureDeviceColumns(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(devices)`)
	if err != nil {
		return err
	}
	existing := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		existing[name] = true
	}
	rows.Close()

	addCols := []struct {
		name string
		ddl  string
	}{
		{"moonraker_uuid", "TEXT NOT NULL DEFAULT ''"},
		{"moonraker_port", "INTEGER NOT NULL DEFAULT 0"},
		{"moonraker_https_port", "INTEGER NOT NULL DEFAULT 0"},
		{"moonraker_route_prefix", "TEXT NOT NULL DEFAULT ''"},
		{"moonraker_version", "TEXT NOT NULL DEFAULT ''"},
		{"firmware_version", "TEXT NOT NULL DEFAULT ''"},
		{"mdns_service_name", "TEXT NOT NULL DEFAULT ''"},
		{"mdns_hostname", "TEXT NOT NULL DEFAULT ''"},
		{"mac_address", "TEXT NOT NULL DEFAULT ''"},
		{"known_ips", "TEXT NOT NULL DEFAULT '[]'"},
		{"known_macs", "TEXT NOT NULL DEFAULT '[]'"},
		{"hardware_sn", "TEXT NOT NULL DEFAULT ''"},
		{"auto_connect", "INTEGER NOT NULL DEFAULT 1"},
		{"discovery_source", "TEXT NOT NULL DEFAULT 'manual'"},
	}
	for _, col := range addCols {
		if !existing[col.name] {
			if _, err := s.db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE devices ADD COLUMN %s %s", col.name, col.ddl)); err != nil {
				return fmt.Errorf("alter devices add %s: %w", col.name, err)
			}
		}
	}
	return nil
}

func (s *Store) CreateDevice(ctx context.Context, d *device.Device) error {
	now := time.Now().UTC()
	if d.CreatedAt.IsZero() {
		d.CreatedAt = now
	}
	d.UpdatedAt = now
	var lastOnline sql.NullString
	if d.LastOnlineAt != nil {
		lastOnline = sql.NullString{String: d.LastOnlineAt.UTC().Format(time.RFC3339Nano), Valid: true}
	}
	if d.DiscoverySource == "" {
		d.DiscoverySource = "manual"
	}
	knownIPsJSON, _ := json.Marshal(d.KnownIPs)
	knownMACsJSON, _ := json.Marshal(d.KnownMACs)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO devices (
			id, name, host, ssh_port, ssh_user, auth_type, ssh_key_path, credential_ref,
			vnc_port, x11_display, xauthority_path, use_noxdamage, group_name, notes,
			sort_order, ai_mode,
			moonraker_uuid, moonraker_port, moonraker_https_port, moonraker_route_prefix,
			moonraker_version, firmware_version, mdns_service_name, mdns_hostname, mac_address, known_ips, known_macs, hardware_sn,
			auto_connect, discovery_source,
			created_at, updated_at, last_online_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.Name, d.Host, d.SSHPort, d.SSHUser, string(d.AuthType), d.SSHKeyPath, d.CredentialRef,
		d.VNCPort, d.X11Display, d.XauthorityPath, boolToInt(d.UseNoXDamage), d.GroupName, d.Notes,
		d.SortOrder, string(d.AIMode),
		d.MoonrakerUUID, d.MoonrakerPort, d.MoonrakerHTTPSPort, d.MoonrakerRoutePrefix,
		d.MoonrakerVersion, d.FirmwareVersion, d.MDNSServiceName, d.MDNSHostname, d.MACAddress, string(knownIPsJSON), string(knownMACsJSON), d.HardwareSN,
		boolToInt(d.AutoConnect), d.DiscoverySource,
		d.CreatedAt.UTC().Format(time.RFC3339Nano), d.UpdatedAt.UTC().Format(time.RFC3339Nano), lastOnline,
	)
	return err
}

func (s *Store) UpdateDevice(ctx context.Context, d *device.Device) error {
	d.UpdatedAt = time.Now().UTC()
	if d.DiscoverySource == "" {
		d.DiscoverySource = "manual"
	}
	knownIPsJSON, _ := json.Marshal(d.KnownIPs)
	knownMACsJSON, _ := json.Marshal(d.KnownMACs)
	res, err := s.db.ExecContext(ctx, `
		UPDATE devices SET
			name = ?, host = ?, ssh_port = ?, ssh_user = ?, auth_type = ?, ssh_key_path = ?,
			credential_ref = ?, vnc_port = ?, x11_display = ?, xauthority_path = ?,
			use_noxdamage = ?, group_name = ?, notes = ?, sort_order = ?, ai_mode = ?,
			moonraker_uuid = ?, moonraker_port = ?, moonraker_https_port = ?, moonraker_route_prefix = ?,
			moonraker_version = ?, firmware_version = ?, mdns_service_name = ?, mdns_hostname = ?, mac_address = ?,
			known_ips = ?, known_macs = ?, hardware_sn = ?,
			auto_connect = ?, discovery_source = ?, updated_at = ?
		WHERE id = ?`,
		d.Name, d.Host, d.SSHPort, d.SSHUser, string(d.AuthType), d.SSHKeyPath,
		d.CredentialRef, d.VNCPort, d.X11Display, d.XauthorityPath,
		boolToInt(d.UseNoXDamage), d.GroupName, d.Notes, d.SortOrder, string(d.AIMode),
		d.MoonrakerUUID, d.MoonrakerPort, d.MoonrakerHTTPSPort, d.MoonrakerRoutePrefix,
		d.MoonrakerVersion, d.FirmwareVersion, d.MDNSServiceName, d.MDNSHostname, d.MACAddress,
		string(knownIPsJSON), string(knownMACsJSON), d.HardwareSN,
		boolToInt(d.AutoConnect), d.DiscoverySource,
		d.UpdatedAt.UTC().Format(time.RFC3339Nano), d.ID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) UpdateLastOnline(ctx context.Context, deviceID string, ts time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE devices SET last_online_at = ? WHERE id = ?`, ts.UTC().Format(time.RFC3339Nano), deviceID)
	return err
}

func (s *Store) DeleteDevice(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM devices WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) GetDevice(ctx context.Context, id string) (*device.Device, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, host, ssh_port, ssh_user, auth_type, ssh_key_path, credential_ref,
		       vnc_port, x11_display, xauthority_path, use_noxdamage, group_name, notes,
		       sort_order, ai_mode,
		       moonraker_uuid, moonraker_port, moonraker_https_port, moonraker_route_prefix,
		       moonraker_version, firmware_version, mdns_service_name, mdns_hostname, mac_address, known_ips, known_macs, hardware_sn,
		       auto_connect, discovery_source,
		       created_at, updated_at, last_online_at
		FROM devices WHERE id = ?`, id)
	d, err := scanDevice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return d, err
}

func (s *Store) ListDevices(ctx context.Context) ([]*device.Device, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, host, ssh_port, ssh_user, auth_type, ssh_key_path, credential_ref,
		       vnc_port, x11_display, xauthority_path, use_noxdamage, group_name, notes,
		       sort_order, ai_mode,
		       moonraker_uuid, moonraker_port, moonraker_https_port, moonraker_route_prefix,
		       moonraker_version, firmware_version, mdns_service_name, mdns_hostname, mac_address, known_ips, known_macs, hardware_sn,
		       auto_connect, discovery_source,
		       created_at, updated_at, last_online_at
		FROM devices
		ORDER BY sort_order ASC, created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*device.Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func scanDevice(sc scanner) (*device.Device, error) {
	var (
		d             device.Device
		authType      string
		aiMode        string
		noXDamage     int
		autoConnect   int
		knownIPsJSON  string
		knownMACsJSON string
		createdStr    string
		updatedStr    string
		lastStr       sql.NullString
	)
	if err := sc.Scan(
		&d.ID, &d.Name, &d.Host, &d.SSHPort, &d.SSHUser, &authType, &d.SSHKeyPath, &d.CredentialRef,
		&d.VNCPort, &d.X11Display, &d.XauthorityPath, &noXDamage, &d.GroupName, &d.Notes,
		&d.SortOrder, &aiMode,
		&d.MoonrakerUUID, &d.MoonrakerPort, &d.MoonrakerHTTPSPort, &d.MoonrakerRoutePrefix,
		&d.MoonrakerVersion, &d.FirmwareVersion, &d.MDNSServiceName, &d.MDNSHostname, &d.MACAddress, &knownIPsJSON, &knownMACsJSON, &d.HardwareSN,
		&autoConnect, &d.DiscoverySource,
		&createdStr, &updatedStr, &lastStr,
	); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(knownIPsJSON), &d.KnownIPs)
	_ = json.Unmarshal([]byte(knownMACsJSON), &d.KnownMACs)
	d.AuthType = device.AuthType(authType)
	d.AIMode = device.AIMode(aiMode)
	d.UseNoXDamage = noXDamage != 0
	d.AutoConnect = autoConnect != 0
	d.HasCredential = d.CredentialRef != ""
	if t, err := time.Parse(time.RFC3339Nano, createdStr); err == nil {
		d.CreatedAt = t
	}
	if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
		d.UpdatedAt = t
	}
	if lastStr.Valid && lastStr.String != "" {
		if t, err := time.Parse(time.RFC3339Nano, lastStr.String); err == nil {
			d.LastOnlineAt = &t
		}
	}
	return &d, nil
}

// GetKnownHost implements security.HostKeyStore.
func (s *Store) GetKnownHost(hostPort string) (*security.KnownHostRecord, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var rec security.KnownHostRecord
	err := s.db.QueryRowContext(ctx, `
		SELECT host_port, key_type, fingerprint_sha256, public_key_base64, trusted_at
		FROM known_hosts WHERE host_port = ?`, hostPort).
		Scan(&rec.HostPort, &rec.KeyType, &rec.FingerprintSHA256, &rec.PublicKeyBase64, &rec.TrustedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *Store) TrustHost(ctx context.Context, rec security.KnownHostRecord) error {
	if rec.TrustedAt == "" {
		rec.TrustedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO known_hosts (host_port, key_type, fingerprint_sha256, public_key_base64, trusted_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(host_port) DO UPDATE SET
			key_type = excluded.key_type,
			fingerprint_sha256 = excluded.fingerprint_sha256,
			public_key_base64 = excluded.public_key_base64,
			trusted_at = excluded.trusted_at`,
		rec.HostPort, rec.KeyType, rec.FingerprintSHA256, rec.PublicKeyBase64, rec.TrustedAt,
	)
	return err
}

func (s *Store) ListKnownHosts(ctx context.Context) ([]security.KnownHostRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT host_port, key_type, fingerprint_sha256, public_key_base64, trusted_at
		FROM known_hosts ORDER BY trusted_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []security.KnownHostRecord
	for rows.Next() {
		var r security.KnownHostRecord
		if err := rows.Scan(&r.HostPort, &r.KeyType, &r.FingerprintSHA256, &r.PublicKeyBase64, &r.TrustedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) DeleteKnownHost(ctx context.Context, hostPort string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM known_hosts WHERE host_port = ?`, hostPort)
	return err
}

func (s *Store) InsertAudit(ctx context.Context, rec AuditRecord) error {
	if rec.Timestamp.IsZero() {
		rec.Timestamp = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO audit_logs (timestamp, actor_type, client_id, device_id, lease_id, action, params_summary, result, error_msg)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.Timestamp.UTC().Format(time.RFC3339Nano),
		rec.ActorType, rec.ClientID, rec.DeviceID, rec.LeaseID, rec.Action, rec.ParamsSummary, rec.Result, rec.ErrorMsg,
	)
	return err
}

func (s *Store) PruneAudit(ctx context.Context, maxRows int, maxAgeDays int) error {
	if maxAgeDays > 0 {
		cutoff := time.Now().UTC().AddDate(0, 0, -maxAgeDays).Format(time.RFC3339Nano)
		if _, err := s.db.ExecContext(ctx, `DELETE FROM audit_logs WHERE timestamp < ?`, cutoff); err != nil {
			return err
		}
	}
	if maxRows > 0 {
		if _, err := s.db.ExecContext(ctx, `
			DELETE FROM audit_logs WHERE id < (
				SELECT id FROM audit_logs ORDER BY id DESC LIMIT 1 OFFSET ?
			)`, maxRows-1); err != nil {
			return err
		}
	}
	return nil
}

// AuditQuery filters and paginates audit records in SQLite.
type AuditQuery struct {
	DeviceID  string
	Action    string
	ActorType string
	Result    string
	Query     string
	Since     string
	Until     string
	Limit     int
	Offset    int
}

func (s *Store) QueryAudit(ctx context.Context, q AuditQuery) ([]AuditRecord, int, error) {
	limit := q.Limit
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}

	var conds []string
	var args []any
	if v := strings.TrimSpace(q.DeviceID); v != "" {
		conds = append(conds, "device_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(q.Action); v != "" {
		conds = append(conds, "action = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(q.ActorType); v != "" {
		conds = append(conds, "actor_type = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(q.Result); v != "" {
		conds = append(conds, "result = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(q.Since); v != "" {
		conds = append(conds, "timestamp >= ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(q.Until); v != "" {
		conds = append(conds, "timestamp <= ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(q.Query); v != "" {
		like := "%" + v + "%"
		conds = append(conds, "(action LIKE ? OR params_summary LIKE ? OR error_msg LIKE ? OR client_id LIKE ? OR device_id LIKE ?)")
		args = append(args, like, like, like, like, like)
	}

	whereClause := ""
	if len(conds) > 0 {
		whereClause = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_logs`+whereClause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	listArgs := append(append([]any(nil), args...), limit, offset)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, timestamp, actor_type, client_id, device_id, lease_id, action, params_summary, result, error_msg
		FROM audit_logs`+whereClause+` ORDER BY id DESC LIMIT ? OFFSET ?`, listArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var out []AuditRecord
	for rows.Next() {
		var r AuditRecord
		var tsStr string
		if err := rows.Scan(&r.ID, &tsStr, &r.ActorType, &r.ClientID, &r.DeviceID, &r.LeaseID, &r.Action, &r.ParamsSummary, &r.Result, &r.ErrorMsg); err != nil {
			return nil, 0, err
		}
		if t, err := time.Parse(time.RFC3339Nano, tsStr); err == nil {
			r.Timestamp = t
		}
		out = append(out, r)
	}
	if out == nil {
		out = []AuditRecord{}
	}
	return out, total, rows.Err()
}

func (s *Store) ListAudit(ctx context.Context, deviceID string, limit int) ([]AuditRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	out, _, err := s.QueryAudit(ctx, AuditQuery{DeviceID: deviceID, Limit: limit})
	return out, err
}

func (s *Store) GetSetting(ctx context.Context, key string) (string, bool, error) {
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, now,
	)
	return err
}

// DiscoveredDeviceRecord stores persistent metadata for Moonraker mDNS discovered printers.
type DiscoveredDeviceRecord struct {
	DiscoveryID           string    `json:"discovery_id"`
	ServiceName           string    `json:"service_name"`
	Hostname              string    `json:"hostname"`
	UUID                  string    `json:"uuid,omitempty"`
	PrimaryIP             string    `json:"primary_ip"`
	IPv4Addresses         []string  `json:"ipv4_addresses"`
	IPv6Addresses         []string  `json:"ipv6_addresses"`
	Port                  int       `json:"port"`
	HTTPSPort             int       `json:"https_port,omitempty"`
	RoutePrefix           string    `json:"route_prefix,omitempty"`
	Version               string    `json:"version,omitempty"`
	FirmwareVersion       string    `json:"firmware_version,omitempty"`
	MACAddress            string    `json:"mac_address,omitempty"`
	InterfaceName         string    `json:"interface_name,omitempty"`
	DiscoverySource       string    `json:"discovery_source"`
	MoonrakerReachable    bool      `json:"moonraker_reachable"`
	MoonrakerAuthRequired bool      `json:"moonraker_auth_required"`
	MoonrakerError        string    `json:"moonraker_error,omitempty"`
	DiscoveryState        string    `json:"discovery_state"`
	NetworkState          string    `json:"network_state"`
	ManagedDeviceID       string    `json:"managed_device_id,omitempty"`
	IdentityConflict      bool      `json:"identity_conflict"`
	ConflictReason        string    `json:"conflict_reason,omitempty"`
	TTL                   uint32    `json:"ttl"`
	FirstSeen             time.Time `json:"first_seen"`
	LastSeen              time.Time `json:"last_seen"`
}

func (s *Store) UpsertDiscoveredDevice(ctx context.Context, r *DiscoveredDeviceRecord) error {
	if r.FirstSeen.IsZero() {
		r.FirstSeen = time.Now().UTC()
	}
	if r.LastSeen.IsZero() {
		r.LastSeen = time.Now().UTC()
	}
	v4JSON, _ := json.Marshal(r.IPv4Addresses)
	v6JSON, _ := json.Marshal(r.IPv6Addresses)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO discovered_devices (
			discovery_id, service_name, hostname, uuid, primary_ip, ipv4_json, ipv6_json,
			port, https_port, route_prefix, version, mac_address, interface_name, discovery_source,
			moonraker_reachable, moonraker_auth_required, moonraker_error, discovery_state, network_state,
			managed_device_id, identity_conflict, conflict_reason, ttl, first_seen, last_seen
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(discovery_id) DO UPDATE SET
			service_name = excluded.service_name,
			hostname = excluded.hostname,
			uuid = excluded.uuid,
			primary_ip = excluded.primary_ip,
			ipv4_json = excluded.ipv4_json,
			ipv6_json = excluded.ipv6_json,
			port = excluded.port,
			https_port = excluded.https_port,
			route_prefix = excluded.route_prefix,
			version = excluded.version,
			mac_address = excluded.mac_address,
			interface_name = excluded.interface_name,
			discovery_source = excluded.discovery_source,
			moonraker_reachable = excluded.moonraker_reachable,
			moonraker_auth_required = excluded.moonraker_auth_required,
			moonraker_error = excluded.moonraker_error,
			discovery_state = excluded.discovery_state,
			network_state = excluded.network_state,
			managed_device_id = excluded.managed_device_id,
			identity_conflict = excluded.identity_conflict,
			conflict_reason = excluded.conflict_reason,
			ttl = excluded.ttl,
			last_seen = excluded.last_seen`,
		r.DiscoveryID, r.ServiceName, r.Hostname, r.UUID, r.PrimaryIP, string(v4JSON), string(v6JSON),
		r.Port, r.HTTPSPort, r.RoutePrefix, r.Version, r.MACAddress, r.InterfaceName, r.DiscoverySource,
		boolToInt(r.MoonrakerReachable), boolToInt(r.MoonrakerAuthRequired), r.MoonrakerError, r.DiscoveryState, r.NetworkState,
		r.ManagedDeviceID, boolToInt(r.IdentityConflict), r.ConflictReason, r.TTL,
		r.FirstSeen.UTC().Format(time.RFC3339Nano), r.LastSeen.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) ListDiscoveredDevices(ctx context.Context) ([]*DiscoveredDeviceRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT discovery_id, service_name, hostname, uuid, primary_ip, ipv4_json, ipv6_json,
		       port, https_port, route_prefix, version, mac_address, interface_name, discovery_source,
		       moonraker_reachable, moonraker_auth_required, moonraker_error, discovery_state, network_state,
		       managed_device_id, identity_conflict, conflict_reason, ttl, first_seen, last_seen
		FROM discovered_devices ORDER BY last_seen DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*DiscoveredDeviceRecord
	for rows.Next() {
		var (
			r                                 DiscoveredDeviceRecord
			v4JSON, v6JSON, firstStr, lastStr string
			mrReach, mrAuth, conflict         int
		)
		if err := rows.Scan(
			&r.DiscoveryID, &r.ServiceName, &r.Hostname, &r.UUID, &r.PrimaryIP, &v4JSON, &v6JSON,
			&r.Port, &r.HTTPSPort, &r.RoutePrefix, &r.Version, &r.MACAddress, &r.InterfaceName, &r.DiscoverySource,
			&mrReach, &mrAuth, &r.MoonrakerError, &r.DiscoveryState, &r.NetworkState,
			&r.ManagedDeviceID, &conflict, &r.ConflictReason, &r.TTL, &firstStr, &lastStr,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(v4JSON), &r.IPv4Addresses)
		_ = json.Unmarshal([]byte(v6JSON), &r.IPv6Addresses)
		r.MoonrakerReachable = mrReach != 0
		r.MoonrakerAuthRequired = mrAuth != 0
		r.IdentityConflict = conflict != 0
		if t, err := time.Parse(time.RFC3339Nano, firstStr); err == nil {
			r.FirstSeen = t
		}
		if t, err := time.Parse(time.RFC3339Nano, lastStr); err == nil {
			r.LastSeen = t
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}

func (s *Store) DeleteDiscoveredDevice(ctx context.Context, discoveryID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM discovered_devices WHERE discovery_id = ?`, discoveryID)
	return err
}

// GcodePresetRecord stores a saved custom G-code command or multi-line script.
// Empty DeviceID indicates a global preset shared across all printers.
type GcodePresetRecord struct {
	ID          string    `json:"id"`
	DeviceID    string    `json:"device_id"`
	Name        string    `json:"name"`
	Script      string    `json:"script"`
	Description string    `json:"description,omitempty"`
	SortOrder   int       `json:"sort_order"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (s *Store) CreateGcodePreset(ctx context.Context, p *GcodePresetRecord) error {
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	p.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO gcode_presets (id, device_id, name, script, description, sort_order, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.DeviceID, p.Name, p.Script, p.Description, p.SortOrder,
		p.CreatedAt.UTC().Format(time.RFC3339Nano), p.UpdatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func (s *Store) GetGcodePreset(ctx context.Context, id string) (*GcodePresetRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, device_id, name, script, description, sort_order, created_at, updated_at
		FROM gcode_presets WHERE id = ?`, id)
	var p GcodePresetRecord
	var createdStr, updatedStr string
	if err := row.Scan(&p.ID, &p.DeviceID, &p.Name, &p.Script, &p.Description, &p.SortOrder, &createdStr, &updatedStr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if t, err := time.Parse(time.RFC3339Nano, createdStr); err == nil {
		p.CreatedAt = t
	}
	if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
		p.UpdatedAt = t
	}
	return &p, nil
}

func (s *Store) ListGcodePresets(ctx context.Context, deviceID string) ([]*GcodePresetRecord, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(deviceID) != "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, device_id, name, script, description, sort_order, created_at, updated_at
			FROM gcode_presets
			WHERE device_id = '' OR device_id = ?
			ORDER BY CASE WHEN device_id = '' THEN 1 ELSE 0 END, sort_order ASC, created_at ASC`, strings.TrimSpace(deviceID))
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, device_id, name, script, description, sort_order, created_at, updated_at
			FROM gcode_presets
			ORDER BY CASE WHEN device_id = '' THEN 0 ELSE 1 END, sort_order ASC, created_at ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]*GcodePresetRecord, 0)
	for rows.Next() {
		var p GcodePresetRecord
		var createdStr, updatedStr string
		if err := rows.Scan(&p.ID, &p.DeviceID, &p.Name, &p.Script, &p.Description, &p.SortOrder, &createdStr, &updatedStr); err != nil {
			return nil, err
		}
		if t, err := time.Parse(time.RFC3339Nano, createdStr); err == nil {
			p.CreatedAt = t
		}
		if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
			p.UpdatedAt = t
		}
		out = append(out, &p)
	}
	return out, rows.Err()
}

func (s *Store) UpdateGcodePreset(ctx context.Context, p *GcodePresetRecord) error {
	p.UpdatedAt = time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `
		UPDATE gcode_presets
		SET device_id = ?, name = ?, script = ?, description = ?, sort_order = ?, updated_at = ?
		WHERE id = ?`,
		p.DeviceID, p.Name, p.Script, p.Description, p.SortOrder,
		p.UpdatedAt.UTC().Format(time.RFC3339Nano), p.ID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteGcodePreset(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM gcode_presets WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
