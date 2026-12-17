package application

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"printer-console/internal/config"
	"printer-console/internal/device"
	"printer-console/internal/discovery"
	"printer-console/internal/security"
	"printer-console/internal/storage"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	st, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.DBPath = ":memory:"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sec, err := security.NewSecretStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(cfg, st, sec, log)
	t.Cleanup(func() { svc.Close() })
	return svc
}

func TestCreateDevicePreventsDuplicatesAndAuthorizeBindsSynchronously(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	_, err := svc.CreateDevice(ctx, device.DeviceInput{
		Name:       "Printer-01",
		Host:       "192.168.1.101",
		SSHPort:    22,
		SSHUser:    "anisoprint",
		AuthType:   device.AuthKey,
		MACAddress: "aa:bb:cc:dd:ee:11",
	})
	if err != nil {
		t.Fatalf("initial create failed: %v", err)
	}

	// Duplicate host+port must return DeviceConflictError.
	_, err = svc.CreateDevice(ctx, device.DeviceInput{
		Name:     "Printer-01-dup",
		Host:     "192.168.1.101",
		SSHPort:  22,
		SSHUser:  "anisoprint",
		AuthType: device.AuthKey,
	})
	var conflictErr *DeviceConflictError
	if !errors.As(err, &conflictErr) {
		t.Fatalf("expected DeviceConflictError on duplicate host+port, got %v", err)
	}

	// Different IP but same MAC must also return DeviceConflictError.
	_, err = svc.CreateDevice(ctx, device.DeviceInput{
		Name:       "Printer-01-same-mac",
		Host:       "192.168.1.102",
		SSHPort:    22,
		SSHUser:    "anisoprint",
		AuthType:   device.AuthKey,
		MACAddress: "AA:BB:CC:DD:EE:11",
	})
	if !errors.As(err, &conflictErr) {
		t.Fatalf("expected DeviceConflictError on duplicate MAC, got %v", err)
	}

	// Repeated AuthorizeDiscoveredDevice on same mDNS record must bind synchronously and not duplicate.
	svc.moonraker.HandleMDNSEvent(ctx, discovery.MDNSEvent{
		Kind:        discovery.MDNSEventUpsert,
		ServiceName: "sk3-new",
		Hostname:    "sk3-new.local",
		Port:        7125,
		IPv4s:       []string{"192.168.1.205"},
		TXT:         map[string]string{"uuid": "uuid-205"},
		TTL:         120,
	})
	v1, err := svc.AuthorizeDiscoveredDevice(ctx, "mdns:192.168.1.205:7125", nil)
	if err != nil {
		t.Fatalf("first authorize failed: %v", err)
	}
	if v1.Device.Name != "192.168.1.205" {
		t.Fatalf("expected default authorized name to be PrimaryIP 192.168.1.205, got %q", v1.Device.Name)
	}
	if v1.Device.MDNSHostname != "sk3-new" {
		t.Fatalf("expected MDNSHostname preserved as sk3-new, got %q", v1.Device.MDNSHostname)
	}
	v2, err := svc.AuthorizeDiscoveredDevice(ctx, "mdns:192.168.1.205:7125", nil)
	if err != nil {
		t.Fatalf("second authorize failed: %v", err)
	}
	if v1.Device.ID != v2.Device.ID {
		t.Fatalf("expected repeated authorize to return same device %s, got %s", v1.Device.ID, v2.Device.ID)
	}
}

func TestUpdateDefaultCredentialsSyncModesAndImpact(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	// Device A: inherits default credentials, currently streaming.
	autoFalse := false
	devA, err := svc.CreateDevice(ctx, device.DeviceInput{
		Name:        "Inherited-Streaming",
		Host:        "192.168.10.10",
		SSHPort:     22,
		SSHUser:     "anisoprint",
		AuthType:    device.AuthKey,
		AutoConnect: &autoFalse,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.monitor.UpdateStatus(devA.Device.ID, func(st *device.DeviceStatus) {
		st.StreamState = device.StreamStreaming
		st.ActiveWebStreams = 1
	})

	// Device B: inherits default credentials, currently AUTH_FAILED.
	devB, err := svc.CreateDevice(ctx, device.DeviceInput{
		Name:        "Inherited-AuthFailed",
		Host:        "192.168.10.11",
		SSHPort:     22,
		SSHUser:     "anisoprint",
		AuthType:    device.AuthKey,
		AutoConnect: &autoFalse,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.monitor.UpdateStatus(devB.Device.ID, func(st *device.DeviceStatus) {
		st.SSHState = device.SSHAuthFailed
	})

	// Device C: has custom credential (must never be overwritten by sync).
	devC, err := svc.CreateDevice(ctx, device.DeviceInput{
		Name:        "Custom-Cred",
		Host:        "192.168.10.12",
		SSHPort:     22,
		SSHUser:     "customuser",
		AuthType:    device.AuthPassword,
		Password:    "secret-c",
		AutoConnect: &autoFalse,
	})
	if err != nil {
		t.Fatal(err)
	}

	impact, err := svc.GetDefaultCredentialsImpact(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if impact.TotalDevices != 3 || impact.InheritedDevices != 2 || impact.ActiveStreamingCount != 1 || impact.AuthFailedCount != 1 {
		t.Fatalf("unexpected impact preview: %+v", impact)
	}

	// 1. new_only with a new password must NOT overwrite existing devices even with password set.
	_, err = svc.UpdateDefaultCredentials(ctx, device.DefaultCredentialsInput{
		SSHPort:        2222,
		SSHUser:        "operator",
		AuthType:       device.AuthPassword,
		Password:       "new-global-pw",
		VNCPort:        5900,
		X11Display:     ":0",
		XauthorityPath: "/home/operator/.Xauthority",
		SyncMode:       device.SyncModeNewOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	gotA, _ := svc.GetDevice(ctx, devA.Device.ID)
	if gotA.Device.SSHUser != "anisoprint" || gotA.Device.SSHPort != 22 {
		t.Fatalf("new_only modified existing device A: %+v", gotA.Device)
	}

	// 2. retry_auth_failed must not overwrite device A either.
	_, err = svc.UpdateDefaultCredentials(ctx, device.DefaultCredentialsInput{
		SSHPort:        2222,
		SSHUser:        "operator",
		AuthType:       device.AuthPassword,
		VNCPort:        5900,
		X11Display:     ":0",
		XauthorityPath: "/home/operator/.Xauthority",
		SyncMode:       device.SyncModeRetryAuthFailed,
	})
	if err != nil {
		t.Fatal(err)
	}
	gotA2, _ := svc.GetDevice(ctx, devA.Device.ID)
	if gotA2.Device.SSHUser != "anisoprint" {
		t.Fatalf("retry_auth_failed unexpectedly modified device A user: %+v", gotA2.Device)
	}

	// 3. sync_all_inherited updates devA and devB, leaves devC untouched.
	_, err = svc.UpdateDefaultCredentials(ctx, device.DefaultCredentialsInput{
		SSHPort:        2222,
		SSHUser:        "operator",
		AuthType:       device.AuthPassword,
		VNCPort:        5901,
		X11Display:     ":0",
		XauthorityPath: "/home/operator/.Xauthority",
		SyncMode:       device.SyncModeAllInherited,
	})
	if err != nil {
		t.Fatal(err)
	}
	gotA3, _ := svc.GetDevice(ctx, devA.Device.ID)
	gotB3, _ := svc.GetDevice(ctx, devB.Device.ID)
	gotC3, _ := svc.GetDevice(ctx, devC.Device.ID)
	if gotA3.Device.SSHUser != "operator" || gotA3.Device.SSHPort != 2222 || gotB3.Device.VNCPort != 5901 {
		t.Fatalf("sync_all_inherited did not update inherited devices: A=%+v B=%+v", gotA3.Device, gotB3.Device)
	}
	if gotC3.Device.SSHUser != "customuser" || gotC3.Device.SSHPort != 22 {
		t.Fatalf("sync_all_inherited overwrote custom-credential device C: %+v", gotC3.Device)
	}
}

func TestCreateDeviceInheritsGlobalDefaultCredentials(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	_, err := svc.UpdateDefaultCredentials(ctx, device.DefaultCredentialsInput{
		SSHPort:        2222,
		SSHUser:        "klipper",
		AuthType:       device.AuthPassword,
		Password:       "secret-pass",
		VNCPort:        5902,
		X11Display:     ":1",
		XauthorityPath: "/home/klipper/.Xauthority",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Omitted credential fields should inherit global default credentials.
	v1, err := svc.CreateDevice(ctx, device.DeviceInput{
		Name: "Inherited-Printer",
		Host: "10.0.0.51",
	})
	if err != nil {
		t.Fatal(err)
	}
	if v1.Device.SSHUser != "klipper" || v1.Device.SSHPort != 2222 || v1.Device.AuthType != device.AuthPassword || v1.Device.VNCPort != 5902 || v1.Device.X11Display != ":1" || v1.Device.XauthorityPath != "/home/klipper/.Xauthority" {
		t.Fatalf("expected inherited defaults, got %+v", v1.Device)
	}

	// Explicit custom SSHUser should preserve its own /home/<user>/.Xauthority fallback when xauthority_path is omitted.
	v2, err := svc.CreateDevice(ctx, device.DeviceInput{
		Name:    "CustomUser-Printer",
		Host:    "10.0.0.52",
		SSHUser: "pi",
	})
	if err != nil {
		t.Fatal(err)
	}
	if v2.Device.SSHUser != "pi" || v2.Device.XauthorityPath != "/home/pi/.Xauthority" || v2.Device.VNCPort != 5902 {
		t.Fatalf("expected custom user xauthority + inherited VNC port, got %+v", v2.Device)
	}
}

func TestDefaultDeviceNameIsIPAndSyncsOnDHCP(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	// 1. Manual CreateDevice with empty Name defaults to Host.
	manual, err := svc.CreateDevice(ctx, device.DeviceInput{
		Name: "",
		Host: "192.168.110.42",
	})
	if err != nil {
		t.Fatalf("create device with empty name failed: %v", err)
	}
	if manual.Device.Name != "192.168.110.42" {
		t.Fatalf("expected empty Name to default to Host 192.168.110.42, got %q", manual.Device.Name)
	}

	// 2. AuthorizeDiscoveredDevice with Hostname="anisoprint" defaults to PrimaryIP.
	svc.moonraker.HandleMDNSEvent(ctx, discovery.MDNSEvent{
		Kind:        discovery.MDNSEventUpsert,
		ServiceName: "anisoprint",
		Hostname:    "anisoprint",
		Port:        7125,
		IPv4s:       []string{"192.168.110.66"},
		TXT:         map[string]string{"uuid": "uuid-66"},
		TTL:         120,
	})
	imported, err := svc.AuthorizeDiscoveredDevice(ctx, "mdns:192.168.110.66:7125", nil)
	if err != nil {
		t.Fatalf("authorize failed: %v", err)
	}
	if imported.Device.Name != "192.168.110.66" {
		t.Fatalf("expected mDNS import name=192.168.110.66, got %q", imported.Device.Name)
	}

	// Explicit override name still wins.
	svc.moonraker.HandleMDNSEvent(ctx, discovery.MDNSEvent{
		Kind:        discovery.MDNSEventUpsert,
		ServiceName: "anisoprint",
		Hostname:    "anisoprint",
		Port:        7125,
		IPv4s:       []string{"192.168.110.67"},
		TXT:         map[string]string{"uuid": "uuid-67"},
		TTL:         120,
	})
	custom, err := svc.AuthorizeDiscoveredDevice(ctx, "mdns:192.168.110.67:7125", &device.DeviceInput{
		Name: "东区-07号机",
	})
	if err != nil {
		t.Fatalf("authorize with override name failed: %v", err)
	}
	if custom.Device.Name != "东区-07号机" {
		t.Fatalf("expected override name 东区-07号机, got %q", custom.Device.Name)
	}

	// 3. DHCP address change updates Name when Name == oldHost, preserves custom Name otherwise.
	if err := svc.handleDiscoveredAddressChange(ctx, imported.Device.ID, "192.168.110.66", "192.168.110.166", storage.DiscoveredDeviceRecord{
		UUID: "uuid-66",
		Port: 7125,
	}); err != nil {
		t.Fatalf("address change for default-named device failed: %v", err)
	}
	gotImported, _ := svc.GetDevice(ctx, imported.Device.ID)
	if gotImported.Device.Host != "192.168.110.166" || gotImported.Device.Name != "192.168.110.166" {
		t.Fatalf("expected DHCP change to update default IP name to 192.168.110.166, got host=%q name=%q", gotImported.Device.Host, gotImported.Device.Name)
	}

	if err := svc.handleDiscoveredAddressChange(ctx, custom.Device.ID, "192.168.110.67", "192.168.110.167", storage.DiscoveredDeviceRecord{
		UUID: "uuid-67",
		Port: 7125,
	}); err != nil {
		t.Fatalf("address change for custom-named device failed: %v", err)
	}
	gotCustom, _ := svc.GetDevice(ctx, custom.Device.ID)
	if gotCustom.Device.Host != "192.168.110.167" || gotCustom.Device.Name != "东区-07号机" {
		t.Fatalf("expected custom name preserved after DHCP change, got host=%q name=%q", gotCustom.Device.Host, gotCustom.Device.Name)
	}
}
