package discovery

import (
	"net"
	"testing"
)

func TestExpandCIDRCapAndProbe(t *testing.T) {
	hosts, err := ExpandCIDR("192.168.1.0/30")
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 2 || hosts[0] != "192.168.1.1" || hosts[1] != "192.168.1.2" {
		t.Fatalf("unexpected /30 hosts: %v", hosts)
	}

	if _, err := ExpandCIDR("10.0.0.0/16"); err == nil {
		t.Fatal("expected oversized /16 CIDR to be rejected")
	}

	// Listen on loopback and verify scan discovers it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("SSH-2.0-OpenSSH_8.9p1\r\n"))
			_ = c.Close()
		}
	}()

	port := ln.Addr().(*net.TCPAddr).Port
	mgr := NewManager(nil)
	defer mgr.Close()

	task, err := mgr.StartScan("127.0.0.1/32", port)
	if err != nil {
		t.Fatal(err)
	}
	for {
		cur, ok := mgr.GetTask(task.TaskID)
		if !ok {
			t.Fatal("missing task")
		}
		if cur.Status != "running" {
			if len(cur.Candidates) != 1 || cur.Candidates[0].SSHBanner != "SSH-2.0-OpenSSH_8.9p1" {
				t.Fatalf("unexpected candidates: %+v", cur.Candidates)
			}
			break
		}
	}
}
