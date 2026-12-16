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
	svc := NewService(cfg, st, nil, log)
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
	v2, err := svc.AuthorizeDiscoveredDevice(ctx, "mdns:192.168.1.205:7125", nil)
	if err != nil {
		t.Fatalf("second authorize failed: %v", err)
	}
	if v1.Device.ID != v2.Device.ID {
		t.Fatalf("expected repeated authorize to return same device %s, got %s", v1.Device.ID, v2.Device.ID)
	}
}
