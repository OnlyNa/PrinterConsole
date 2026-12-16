package control

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"printer-console/internal/device"
)

func TestControlManagerLeasePriorityAndSessionBinding(t *testing.T) {
	var revokedCount atomic.Int32
	mgr := NewManager(200*time.Millisecond, nil, nil)
	defer mgr.Close()

	mgr.RegisterRevokeHook("test", func(lease Lease, reason string) {
		revokedCount.Add(1)
	})

	devReadOnly := &device.Device{ID: "d1", AIMode: device.AIReadOnly}
	if _, err := mgr.Acquire(context.Background(), devReadOnly, OwnerMCP, "mcp:s1", "agent", false); !errors.Is(err, ErrControlDenied) {
		t.Fatalf("expected ErrControlDenied for READ_ONLY device, got %v", err)
	}

	devInteractive := &device.Device{ID: "d1", AIMode: device.AIInteractive}
	aiLease, err := mgr.Acquire(context.Background(), devInteractive, OwnerMCP, "mcp:s1", "agent", false)
	if err != nil {
		t.Fatal(err)
	}

	// Another MCP session cannot steal lease.
	if _, err := mgr.Acquire(context.Background(), devInteractive, OwnerMCP, "mcp:s2", "agent2", false); !errors.Is(err, ErrControlBusy) {
		t.Fatalf("expected ErrControlBusy, got %v", err)
	}

	// Spoofing lease_id from another session must fail AuthorizeSession.
	if _, err := mgr.AuthorizeSession(devInteractive, aiLease.LeaseID, OwnerMCP, "mcp:s2"); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatalf("expected ErrLeaseInvalid for wrong session, got %v", err)
	}

	// Valid session succeeds.
	if _, err := mgr.AuthorizeSession(devInteractive, aiLease.LeaseID, OwnerMCP, "mcp:s1"); err != nil {
		t.Fatalf("expected AuthorizeSession to pass, got %v", err)
	}

	// Human web operator automatically preempts AI lease.
	webLease, err := mgr.Acquire(context.Background(), devInteractive, OwnerWeb, "web:w1", "operator", false)
	if err != nil {
		t.Fatalf("expected human takeover to succeed: %v", err)
	}
	if sum := webLease.Summary(); sum == nil || sum.OwnerSessionID != "web:w1" {
		t.Fatalf("expected OwnerSessionID=web:w1 in Summary, got %+v", sum)
	}
	if revokedCount.Load() == 0 {
		t.Fatal("expected revoke hook to fire when AI lease was preempted")
	}

	// Old AI lease must immediately fail subsequent actions.
	if _, err := mgr.AuthorizeSession(devInteractive, aiLease.LeaseID, OwnerMCP, "mcp:s1"); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatalf("expected old AI lease to be invalid after takeover, got %v", err)
	}

	// AI cannot preempt human lease.
	if _, err := mgr.Acquire(context.Background(), devInteractive, OwnerMCP, "mcp:s1", "agent", false); !errors.Is(err, ErrHumanPriority) {
		t.Fatalf("expected ErrHumanPriority, got %v", err)
	}

	// Web session check helper
	if !mgr.HasSessionWriteLease("d1", "web:w1") {
		t.Fatal("expected web:w1 to have active write lease")
	}
	if mgr.HasSessionWriteLease("d1", "web:other") {
		t.Fatal("unexpected write lease for web:other")
	}

	// Wait for TTL expiry
	time.Sleep(300 * time.Millisecond)
	mgr.reapExpired()
	if _, err := mgr.AuthorizeSession(devInteractive, webLease.LeaseID, OwnerWeb, "web:w1"); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatalf("expected expired lease to fail, got %v", err)
	}
}
