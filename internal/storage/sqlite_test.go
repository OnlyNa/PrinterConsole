package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"printer-console/internal/device"
	"printer-console/internal/security"
)

func TestSQLiteDevicePersistenceAndAudit(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	dev := &device.Device{
		ID:             "dev-01",
		Name:           "SK3-01",
		Host:           "192.168.110.235",
		SSHPort:        22,
		SSHUser:        "anisoprint",
		AuthType:       device.AuthKey,
		VNCPort:        5900,
		X11Display:     ":0",
		XauthorityPath: "/home/anisoprint/.Xauthority",
		UseNoXDamage:   true,
		GroupName:      "Lab",
		AIMode:         device.AIReadOnly,
	}
	if err := st.CreateDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	if err := st.TrustHost(ctx, security.KnownHostRecord{
		HostPort:          "192.168.110.235:22",
		KeyType:           "ssh-ed25519",
		FingerprintSHA256: "SHA256:testfp",
		PublicKeyBase64:   "AAAA",
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		_ = st.InsertAudit(ctx, AuditRecord{
			Timestamp: time.Now().UTC(),
			ActorType: "mcp",
			ClientID:  "test-agent",
			DeviceID:  "dev-01",
			Action:    "screen.screenshot",
			Result:    "ok",
		})
	}
	_ = st.Close()

	// Reopen and verify persistence
	st2, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()

	got, err := st2.GetDevice(ctx, "dev-01")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "SK3-01" || got.AIMode != device.AIReadOnly || !got.UseNoXDamage {
		t.Fatalf("unexpected device loaded: %+v", got)
	}
	kh, err := st2.GetKnownHost("192.168.110.235:22")
	if err != nil || kh == nil || kh.FingerprintSHA256 != "SHA256:testfp" {
		t.Fatalf("unexpected known host: %+v, err=%v", kh, err)
	}

	_ = st2.PruneAudit(ctx, 2, 30)
	logs, err := st2.ListAudit(ctx, "dev-01", 10)
	if err != nil || len(logs) != 2 {
		t.Fatalf("expected 2 pruned audit rows, got %d, err=%v", len(logs), err)
	}
}

func TestSQLiteAdditiveMigrationFromV1Schema(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an older v1 devices table without Moonraker columns.
	_, err = st.db.Exec(`DROP TABLE devices;
		CREATE TABLE devices (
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
			use_noxdamage INTEGER NOT NULL DEFAULT 1,
			group_name TEXT NOT NULL DEFAULT '默认分组',
			notes TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL DEFAULT 0,
			ai_mode TEXT NOT NULL DEFAULT 'READ_ONLY',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			last_online_at TEXT
		);
		INSERT INTO devices (id, name, host, ssh_port, ssh_user, created_at, updated_at)
		VALUES ('legacy-1', 'Legacy-SK3', '192.168.110.50', 22, 'anisoprint', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');`)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	st2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("migration reopen failed: %v", err)
	}
	defer st2.Close()

	got, err := st2.GetDevice(context.Background(), "legacy-1")
	if err != nil || got.Host != "192.168.110.50" || !got.AutoConnect {
		t.Fatalf("legacy device migration failed: got=%+v err=%v", got, err)
	}
}

func TestMigrateDefaultAnisoprintNamesRunsOnce(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "migrate-names.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	seed := []*device.Device{
		{ID: "d-1", Name: "anisoprint", Host: "192.168.10.11", SSHPort: 22, SSHUser: "anisoprint", AuthType: device.AuthKey, VNCPort: 5900, X11Display: ":0", XauthorityPath: "/home/anisoprint/.Xauthority", GroupName: "自动发现", AIMode: device.AIReadOnly},
		{ID: "d-2", Name: "Anisoprint.local", Host: "192.168.10.12", SSHPort: 22, SSHUser: "anisoprint", AuthType: device.AuthKey, VNCPort: 5900, X11Display: ":0", XauthorityPath: "/home/anisoprint/.Xauthority", GroupName: "自动发现", AIMode: device.AIReadOnly},
		{ID: "d-3", Name: "东区-01", Host: "192.168.10.13", SSHPort: 22, SSHUser: "anisoprint", AuthType: device.AuthKey, VNCPort: 5900, X11Display: ":0", XauthorityPath: "/home/anisoprint/.Xauthority", GroupName: "自动发现", AIMode: device.AIReadOnly},
	}
	for _, d := range seed {
		if err := st.CreateDevice(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate upgrading an existing database created before migration_default_name_ip_v1 existed.
	if _, err := st.db.ExecContext(ctx, `DELETE FROM settings WHERE key = 'migration_default_name_ip_v1'`); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	st2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen for migration failed: %v", err)
	}

	g1, err := st2.GetDevice(ctx, "d-1")
	if err != nil || g1.Name != "192.168.10.11" {
		t.Fatalf("expected d-1 name=192.168.10.11, got %+v err=%v", g1, err)
	}
	g2, err := st2.GetDevice(ctx, "d-2")
	if err != nil || g2.Name != "192.168.10.12" {
		t.Fatalf("expected d-2 name=192.168.10.12, got %+v err=%v", g2, err)
	}
	g3, err := st2.GetDevice(ctx, "d-3")
	if err != nil || g3.Name != "东区-01" {
		t.Fatalf("expected custom name 东区-01 preserved, got %+v err=%v", g3, err)
	}

	// Manually renaming back to anisoprint later must NOT be overwritten on subsequent opens.
	g1.Name = "anisoprint"
	if err := st2.UpdateDevice(ctx, g1); err != nil {
		t.Fatal(err)
	}
	_ = st2.Close()

	st3, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st3.Close()
	g1Again, err := st3.GetDevice(ctx, "d-1")
	if err != nil || g1Again.Name != "anisoprint" {
		t.Fatalf("expected one-time migration not to re-run, got %+v err=%v", g1Again, err)
	}
}

func TestSQLiteGcodePresetsCRUDAndScoping(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "presets.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx := context.Background()
	pGlobal := &GcodePresetRecord{
		ID:          "p-global",
		DeviceID:    "",
		Name:        "查温度",
		Script:      "M105",
		Description: "查询喷头和热床温度",
		SortOrder:   1,
	}
	pDev1 := &GcodePresetRecord{
		ID:        "p-dev1",
		DeviceID:  "dev-1",
		Name:      "PLA 预热",
		Script:    "M104 S200\nM140 S60",
		SortOrder: 1,
	}
	pDev2 := &GcodePresetRecord{
		ID:       "p-dev2",
		DeviceID: "dev-2",
		Name:     "PETG 预热",
		Script:   "M104 S240\nM140 S80",
	}

	for _, p := range []*GcodePresetRecord{pGlobal, pDev1, pDev2} {
		if err := st.CreateGcodePreset(ctx, p); err != nil {
			t.Fatalf("CreateGcodePreset %s: %v", p.ID, err)
		}
	}

	listDev1, err := st.ListGcodePresets(ctx, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(listDev1) != 2 || listDev1[0].ID != "p-dev1" || listDev1[1].ID != "p-global" {
		t.Fatalf("unexpected dev-1 presets order/content: %+v", listDev1)
	}

	pDev1.Name = "PLA 快速预热"
	pDev1.Script = "M104 S205\nM140 S60"
	if err := st.UpdateGcodePreset(ctx, pDev1); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetGcodePreset(ctx, "p-dev1")
	if err != nil || got.Name != "PLA 快速预热" || got.Script != "M104 S205\nM140 S60" {
		t.Fatalf("unexpected updated preset: %+v err=%v", got, err)
	}

	if err := st.DeleteGcodePreset(ctx, "p-dev1"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetGcodePreset(ctx, "p-dev1"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}
