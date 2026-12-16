package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/net/ipv4"

	"printer-console/internal/device"
	"printer-console/internal/storage"
)

func TestMoonrakerHTTPProbeAndAuthHandling(t *testing.T) {
	// 1. Healthy Moonraker with custom route_prefix and non-7125 port.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/p1/server/info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"moonraker_version": "v0.9.3-12",
					"klippy_state":      "ready",
					"instance_uuid":     "uuid-p1-123",
				},
			})
		case "/p1/machine/system_info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"system_info": map[string]any{
						"host_info": map[string]any{"hostname": "sk3-printer-1"},
						"network": map[string]any{
							"eth0": map[string]any{"mac_address": "aa:bb:cc:dd:ee:01"},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	host, portStr, _ := net.SplitHostPort(u.Host)
	port, _ := strconv.Atoi(portStr)

	res := ProbeMoonrakerHTTP(context.Background(), host, port, 0, "/p1/", 2*time.Second)
	if !res.Reachable || res.AuthRequired || res.Version != "v0.9.3-12" || res.UUID != "uuid-p1-123" || res.MACAddress != "aa:bb:cc:dd:ee:01" {
		t.Fatalf("unexpected probe result: %+v", res)
	}

	// 2. Auth-enabled Moonraker (HTTP 401) must still be marked Reachable + AuthRequired.
	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
	}))
	defer authSrv.Close()
	u2, _ := url.Parse(authSrv.URL)
	h2, p2Str, _ := net.SplitHostPort(u2.Host)
	p2, _ := strconv.Atoi(p2Str)

	resAuth := ProbeMoonrakerHTTP(context.Background(), h2, p2, 0, "", 2*time.Second)
	if !resAuth.Reachable || !resAuth.AuthRequired {
		t.Fatalf("expected Reachable=true, AuthRequired=true on HTTP 401, got %+v", resAuth)
	}

	// 3. Unsafe route_prefix must be sanitized.
	if SanitizeRoutePrefix("../etc/passwd") != "" || SanitizeRoutePrefix("http://evil.com") != "" {
		t.Fatal("unsafe route_prefix was not rejected")
	}
}

func TestInterfaceClassification(t *testing.T) {
	cases := []struct {
		name    string
		flags   net.Flags
		kind    string
		virtual bool
	}{
		{"Ethernet", net.FlagUp | net.FlagMulticast, "ethernet", false},
		{"Wi-Fi", net.FlagUp | net.FlagMulticast, "wifi", false},
		{"vEthernet (WSL)", net.FlagUp | net.FlagMulticast, "wsl", true},
		{"docker0", net.FlagUp | net.FlagMulticast, "docker", true},
		{"WireGuard Tunnel", net.FlagUp | net.FlagMulticast, "vpn", true},
		{"Loopback Pseudo-Interface 1", net.FlagUp | net.FlagLoopback, "loopback", true},
	}
	for _, tc := range cases {
		k, v := classifyInterface(net.Interface{Name: tc.name, Flags: tc.flags})
		if k != tc.kind || v != tc.virtual {
			t.Fatalf("%s: got (%s,%v), want (%s,%v)", tc.name, k, v, tc.kind, tc.virtual)
		}
	}
}

func TestRealMDNSWireParsingAndGoodbye(t *testing.T) {
	b := NewRealMDNSBrowser(30 * time.Second)
	msg := new(dns.Msg)
	fullInst := "sk3-alpha._moonraker._tcp.local."
	msg.Answer = []dns.RR{
		&dns.PTR{Hdr: dns.RR_Header{Name: MoonrakerServiceType, Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120}, Ptr: fullInst},
		&dns.SRV{Hdr: dns.RR_Header{Name: fullInst, Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: 120}, Port: 7125, Target: "sk3-alpha.local."},
		&dns.TXT{Hdr: dns.RR_Header{Name: fullInst, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 120}, Txt: []string{"uuid=abc-123", "version=v0.9.1", "route_prefix=p1"}},
		&dns.A{Hdr: dns.RR_Header{Name: "sk3-alpha.local.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120}, A: net.ParseIP("192.168.110.235")},
	}

	evs := b.parseMessage(msg, "Ethernet", "192.168.110.235")
	if len(evs) != 1 || evs[0].Kind != MDNSEventUpsert || evs[0].Port != 7125 || evs[0].TXT["uuid"] != "abc-123" || evs[0].InterfaceName != "Ethernet" {
		t.Fatalf("unexpected parsed mDNS events: %+v", evs)
	}

	// Cloned-image printer from another IP with identical ServiceName & Hostname must stay distinct.
	cloned := new(dns.Msg)
	cloned.Answer = []dns.RR{
		&dns.PTR{Hdr: dns.RR_Header{Name: MoonrakerServiceType, Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120}, Ptr: fullInst},
		&dns.SRV{Hdr: dns.RR_Header{Name: fullInst, Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: 120}, Port: 7125, Target: "sk3-alpha.local."},
		&dns.TXT{Hdr: dns.RR_Header{Name: fullInst, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 120}, Txt: []string{"uuid=abc-123", "version=v0.9.1"}},
		&dns.A{Hdr: dns.RR_Header{Name: "sk3-alpha.local.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120}, A: net.ParseIP("192.168.110.236")},
	}
	evsClone := b.parseMessage(cloned, "Ethernet", "192.168.110.236")
	if len(evsClone) != 1 || len(evsClone[0].IPv4s) != 1 || evsClone[0].IPv4s[0] != "192.168.110.236" {
		t.Fatalf("expected cloned printer at 192.168.110.236, got %+v", evsClone)
	}

	// Simulate IP change announcement for same service instance.
	msg2 := new(dns.Msg)
	msg2.Answer = []dns.RR{
		&dns.A{Hdr: dns.RR_Header{Name: "sk3-alpha.local.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120}, A: net.ParseIP("192.168.110.248")},
	}
	evs2 := b.parseMessage(msg2, "Ethernet", "192.168.110.235")
	if len(evs2) != 1 || len(evs2[0].IPv4s) != 1 || evs2[0].IPv4s[0] != "192.168.110.248" {
		t.Fatalf("expected updated IPv4 192.168.110.248, got %+v", evs2)
	}

	// Simulate Goodbye packet (TTL=0).
	bye := new(dns.Msg)
	bye.Answer = []dns.RR{
		&dns.PTR{Hdr: dns.RR_Header{Name: MoonrakerServiceType, Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 0}, Ptr: fullInst},
	}
	evs3 := b.parseMessage(bye, "Ethernet", "192.168.110.235")
	if len(evs3) != 1 || evs3[0].Kind != MDNSEventGoodbye {
		t.Fatalf("expected MDNSEventGoodbye, got %+v", evs3)
	}
}

type fakeBrowser struct {
	ch     chan MDNSEvent
	closed atomic.Bool
}

func (f *fakeBrowser) Start(_ context.Context, _ []net.Interface) (<-chan MDNSEvent, error) {
	return f.ch, nil
}
func (f *fakeBrowser) TriggerQuery() error { return nil }
func (f *fakeBrowser) Warning() string     { return "" }
func (f *fakeBrowser) Close() error {
	if f.closed.CompareAndSwap(false, true) {
		close(f.ch)
	}
	return nil
}

func TestMoonrakerManagerDeduplicationConflictAndHealth(t *testing.T) {
	st, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var mu sync.Mutex
	managed := []*device.Device{
		{
			ID:            "dev-1",
			Name:          "SK3-01",
			Host:          "192.0.2.10",
			SSHPort:       22,
			SSHUser:       "anisoprint",
			VNCPort:       5900,
			AIMode:        device.AIReadOnly,
			MoonrakerUUID: "uuid-01",
			MoonrakerPort: 7125,
			AutoConnect:   true,
		},
	}
	_ = st.CreateDevice(context.Background(), managed[0])

	var reachableHosts sync.Map
	reachableHosts.Store("192.0.2.10", true)
	reachableHosts.Store("192.0.2.20", true)

	var conflicts atomic.Int32
	var addrChanges atomic.Int32
	var offlines atomic.Int32
	var onlines atomic.Int32

	mgr := NewMoonrakerManager(st, RegistryHooks{
		ListManagedDevices: func(ctx context.Context) ([]*device.Device, error) {
			mu.Lock()
			defer mu.Unlock()
			cp := make([]*device.Device, len(managed))
			for i, d := range managed {
				c := *d
				cp[i] = &c
			}
			return cp, nil
		},
		IsHostReachable: func(_ context.Context, host string, _ int) bool {
			v, _ := reachableHosts.Load(host)
			b, _ := v.(bool)
			return b
		},
		ProbeMoonraker: func(_ context.Context, ip string, port, _ int, _ string, _ time.Duration) MoonrakerProbeResult {
			v, _ := reachableHosts.Load(ip)
			b, _ := v.(bool)
			if !b {
				return MoonrakerProbeResult{Reachable: false, Error: "offline"}
			}
			return MoonrakerProbeResult{Reachable: true, Version: "v0.9.3"}
		},
		OnIdentityConflict: func(_ storage.DiscoveredDeviceRecord, _ string, _ string) {
			conflicts.Add(1)
		},
		OnAddressChanged: func(devID, oldHost, newHost string, _ storage.DiscoveredDeviceRecord) error {
			mu.Lock()
			managed[0].Host = newHost
			mu.Unlock()
			addrChanges.Add(1)
			return nil
		},
		OnDeviceOffline: func(devID string) {
			offlines.Add(1)
		},
		OnDeviceOnline: func(devID string) {
			onlines.Add(1)
		},
	}, nil)

	fb := &fakeBrowser{ch: make(chan MDNSEvent, 16)}
	mgr.SetBrowserFactory(func(_ time.Duration) MDNSBrowser { return fb })

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		mgr.Close()
	}()
	mgr.Start(ctx)

	// 1. Repeated mDNS announcements for new printer -> only 1 entry!
	evNew := MDNSEvent{
		Kind:          MDNSEventUpsert,
		ServiceName:   "sk3-new",
		Hostname:      "sk3-new.local",
		Port:          7125,
		IPv4s:         []string{"192.0.2.20"},
		TXT:           map[string]string{"uuid": "uuid-new", "version": "v0.9.3"},
		TTL:           120,
		InterfaceName: "eth0",
	}
	mgr.HandleMDNSEvent(ctx, evNew)
	mgr.HandleMDNSEvent(ctx, evNew)
	if list := mgr.ListDiscovered(); len(list) != 1 {
		t.Fatalf("expected deduplicated 1 discovered device, got %d", len(list))
	}

	// 2. Cloned SD card UUID conflict: uuid-01 shows up at 192.0.2.99 while 192.0.2.10 is still reachable!
	reachableHosts.Store("192.0.2.99", true)
	mgr.HandleMDNSEvent(ctx, MDNSEvent{
		Kind:        MDNSEventUpsert,
		ServiceName: "sk3-clone",
		Hostname:    "sk3-clone.local",
		Port:        7125,
		IPv4s:       []string{"192.0.2.99"},
		TXT:         map[string]string{"uuid": "uuid-01"},
		TTL:         120,
	})
	if conflicts.Load() != 1 || addrChanges.Load() != 0 {
		t.Fatalf("expected conflict=1 and addrChanges=0 when old IP still online, got conflicts=%d addr=%d", conflicts.Load(), addrChanges.Load())
	}

	// 3. Legitimate IP change: old IP 192.0.2.10 goes offline, printer announces at 192.0.2.55 -> updates!
	reachableHosts.Store("192.0.2.10", false)
	reachableHosts.Store("192.0.2.55", true)
	mgr.HandleMDNSEvent(ctx, MDNSEvent{
		Kind:        MDNSEventUpsert,
		ServiceName: "sk3-01",
		Hostname:    "sk3-01.local",
		Port:        7125,
		IPv4s:       []string{"192.0.2.55"},
		TXT:         map[string]string{"uuid": "uuid-01"},
		TTL:         120,
	})
	if addrChanges.Load() != 1 || managed[0].Host != "192.0.2.55" {
		t.Fatalf("expected address update to 192.0.2.55, got host=%s changes=%d", managed[0].Host, addrChanges.Load())
	}

	// 4. Health check offline threshold (3 consecutive failures) + recovery!
	mgr.RunHealthChecksOnce(ctx)
	if onlines.Load() != 1 {
		t.Fatalf("expected initial online event, got %d", onlines.Load())
	}
	reachableHosts.Store("192.0.2.55", false)
	mgr.RunHealthChecksOnce(ctx)
	mgr.RunHealthChecksOnce(ctx)
	if offlines.Load() != 0 {
		t.Fatalf("should not mark offline before FailureThreshold=3, got %d", offlines.Load())
	}
	mgr.RunHealthChecksOnce(ctx)
	if offlines.Load() != 1 {
		t.Fatalf("expected offline event after 3 failures, got %d", offlines.Load())
	}
	reachableHosts.Store("192.0.2.55", true)
	mgr.RunHealthChecksOnce(ctx)
	if onlines.Load() != 2 {
		t.Fatalf("expected online recovery event, got %d", onlines.Load())
	}
	_ = fmt.Sprint()
}

func TestLiveMDNSPublisherDiscovery(t *testing.T) {
	_, ifaces, err := InspectInterfaces(nil)
	if err != nil || len(ifaces) == 0 {
		t.Skipf("skipping live multicast mDNS test: no physical multicast interfaces available (%v)", err)
	}

	var pubIP net.IP
	addrs, _ := ifaces[0].Addrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			if v4 := ipn.IP.To4(); v4 != nil && !v4.IsLoopback() && !v4.IsLinkLocalUnicast() {
				pubIP = v4
				break
			}
		}
	}
	if pubIP == nil {
		t.Skip("skipping live multicast mDNS test: selected interface has no IPv4")
	}

	instName := fmt.Sprintf("sk3-mdns-test-%d", time.Now().UnixNano()%100000)
	fullInst := instName + "." + MoonrakerServiceType
	targetHost := instName + ".local."

	browser := NewRealMDNSBrowser(2 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	evCh, err := browser.Start(ctx, []net.Interface{ifaces[0]})
	if err != nil {
		t.Skipf("skipping live multicast mDNS test (browser start failed): %v", err)
	}
	defer browser.Close()

	// Publish real Moonraker mDNS announcement packet onto 224.0.0.251:5353 via ifaces[0].
	pubRaw, err := net.ListenPacket("udp4", "0.0.0.0:0")
	if err != nil {
		t.Skipf("unable to open publisher UDP socket: %v", err)
	}
	defer pubRaw.Close()
	pubPkt := ipv4.NewPacketConn(pubRaw)
	_ = pubPkt.SetMulticastLoopback(true)
	_ = pubPkt.SetMulticastTTL(255)
	wcm := &ipv4.ControlMessage{IfIndex: ifaces[0].Index}

	resp := new(dns.Msg)
	resp.Response = true
	resp.Authoritative = true
	resp.Answer = []dns.RR{
		&dns.PTR{Hdr: dns.RR_Header{Name: MoonrakerServiceType, Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120}, Ptr: fullInst},
		&dns.SRV{Hdr: dns.RR_Header{Name: fullInst, Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: 120}, Port: 7125, Target: targetHost},
		&dns.TXT{Hdr: dns.RR_Header{Name: fullInst, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 120}, Txt: []string{"uuid=live-mdns-uuid-1", "version=v0.9.3-live"}},
		&dns.A{Hdr: dns.RR_Header{Name: targetHost, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120}, A: pubIP},
	}
	wire, err := resp.Pack()
	if err != nil {
		t.Fatal(err)
	}

	// Also verify the per-interface QU unicast-response sockets receive direct Moonraker replies
	// even when port 5353 multicast loopback is restricted by Windows dnscache/firewall.
	for _, qs := range browser.quSockets {
		if udpAddr, ok := qs.conn.LocalAddr().(*net.UDPAddr); ok {
			_, _ = pubRaw.WriteTo(wire, &net.UDPAddr{IP: udpAddr.IP, Port: udpAddr.Port})
		}
	}
	go func() {
		for i := 0; i < 3; i++ {
			_, _ = pubPkt.WriteTo(wire, wcm, mdnsDestIPv4)
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			t.Skipf("no mDNS response received within 5s (host firewall/5353 may be restricted); warning=%s", browser.Warning())
			return
		case ev, ok := <-evCh:
			if !ok {
				return
			}
			if ev.ServiceName == instName && ev.Port == 7125 && ev.TXT["uuid"] == "live-mdns-uuid-1" {
				t.Logf("live multicast mDNS received via iface=%s ip=%v", ev.InterfaceName, ev.IPv4s)
				return
			}
		}
	}
}

func TestClonedImageFleetAndColocatedServices(t *testing.T) {
	st, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	managed := []*device.Device{
		{
			ID:            "dev-197",
			Name:          "01",
			Host:          "192.168.110.197",
			SSHPort:       22,
			SSHUser:       "anisoprint",
			VNCPort:       5900,
			AIMode:        device.AIReadOnly,
			MoonrakerUUID: "a135951142b746eea3b12c4584bf4ff6",
			MoonrakerPort: 7125,
			MACAddress:    "40:fd:f3:22:b5:60",
			AutoConnect:   true,
		},
	}
	_ = st.CreateDevice(context.Background(), managed[0])

	var poisonedIDs []string
	mgr := NewMoonrakerManager(st, RegistryHooks{
		ListManagedDevices: func(ctx context.Context) ([]*device.Device, error) {
			return managed, nil
		},
		IsHostReachable: func(_ context.Context, host string, _ int) bool {
			return host == "192.168.110.197" || host == "192.168.110.215"
		},
		ProbeMoonraker: func(_ context.Context, ip string, port, _ int, _ string, _ time.Duration) MoonrakerProbeResult {
			switch ip {
			case "192.168.110.197":
				return MoonrakerProbeResult{Reachable: true, Version: "0.1.0", MACAddress: "40:fd:f3:22:b5:60", Hostname: "anisoprint"}
			case "192.168.110.215":
				return MoonrakerProbeResult{Reachable: true, Version: "0.1.0", MACAddress: "40:fd:f3:21:c9:88", Hostname: "anisoprint"}
			default:
				return MoonrakerProbeResult{Reachable: false}
			}
		},
		OnIdentityConflict: func(_ storage.DiscoveredDeviceRecord, matchedID string, _ string) {
			if matchedID != "" {
				poisonedIDs = append(poisonedIDs, matchedID)
			}
		},
	}, nil)

	ctx := context.Background()
	// Both printers advertise identical cloned ServiceName, Hostname, and UUID, plus a co-located Harbormaster record.
	mgr.HandleMDNSEvent(ctx, MDNSEvent{
		Kind:        MDNSEventUpsert,
		ServiceName: "Moonraker @ anisoprint",
		Hostname:    "anisoprint.local",
		Port:        7125,
		IPv4s:       []string{"192.168.110.197"},
		TXT:         map[string]string{"uuid": "a135951142b746eea3b12c4584bf4ff6"},
		TTL:         120,
	})
	mgr.HandleMDNSEvent(ctx, MDNSEvent{
		Kind:        MDNSEventUpsert,
		ServiceName: "Harbormaster @ anisoprint",
		Hostname:    "anisoprint.local",
		Port:        7125,
		IPv4s:       []string{"192.168.110.197"},
		TXT:         map[string]string{"uuid": "c35e8a5ea06c44bcac7c2aab3ceeaa43", "version": "0.1.0"},
		TTL:         120,
	})
	mgr.HandleMDNSEvent(ctx, MDNSEvent{
		Kind:        MDNSEventUpsert,
		ServiceName: "Moonraker @ anisoprint",
		Hostname:    "anisoprint.local",
		Port:        7125,
		IPv4s:       []string{"192.168.110.215"},
		TXT:         map[string]string{"uuid": "a135951142b746eea3b12c4584bf4ff6"},
		TTL:         120,
	})

	list := mgr.ListDiscovered()
	if len(list) != 2 {
		t.Fatalf("expected 2 distinct discovered printers (.197 and .215), got %d: %+v", len(list), list)
	}
	if len(poisonedIDs) != 0 {
		t.Fatalf("healthy managed device 01 should not be poisoned by cloned peer, got %v", poisonedIDs)
	}
	byIP := map[string]storage.DiscoveredDeviceRecord{}
	for _, r := range list {
		byIP[r.PrimaryIP] = r
	}
	if byIP["192.168.110.197"].ManagedDeviceID != "dev-197" || byIP["192.168.110.197"].UUID != "a135951142b746eea3b12c4584bf4ff6" {
		t.Fatalf("unexpected .197 record (Harbormaster should merge cleanly keeping Moonraker UUID): %+v", byIP["192.168.110.197"])
	}
	if byIP["192.168.110.215"].ManagedDeviceID != "" || byIP["192.168.110.215"].IdentityConflict {
		t.Fatalf("expected .215 as independent unmanaged device without conflict noise, got %+v", byIP["192.168.110.215"])
	}
}

func TestDeterministicMultiNICSelectionAndStaleLinkCleanup(t *testing.T) {
	// 1. Multi-NIC Moonraker system_info deterministically picks MAC matching probed IP (or wired eth0).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"moonraker_version": "v0.9.3",
					"instance_uuid":     "uuid-multi-nic",
				},
			})
		case "/machine/system_info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"system_info": map[string]any{
						"host_info": map[string]any{"hostname": "dual-nic-printer"},
						"network": map[string]any{
							"lo":      map[string]any{"mac_address": "00:00:00:00:00:00"},
							"docker0": map[string]any{"mac_address": "02:42:ac:11:00:01"},
							"wlan0":   map[string]any{"mac_address": "aa:bb:cc:dd:ee:02", "ip_addresses": []map[string]string{{"address": "192.168.1.50"}}},
							"eth0":    map[string]any{"mac_address": "aa:bb:cc:dd:ee:01", "ip_addresses": []map[string]string{{"address": "10.0.0.10"}}},
						},
					},
				},
			})
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	host, portStr, _ := net.SplitHostPort(u.Host)
	port, _ := strconv.Atoi(portStr)
	for i := 0; i < 10; i++ {
		res := ProbeMoonrakerHTTP(context.Background(), host, port, 0, "", 2*time.Second)
		if res.MACAddress != "aa:bb:cc:dd:ee:01" {
			t.Fatalf("expected deterministic wired MAC aa:bb:cc:dd:ee:01 on iteration %d, got %q", i, res.MACAddress)
		}
		if len(res.AllMACs) != 2 {
			t.Fatalf("expected 2 physical MACs (excluding lo/docker0), got %v", res.AllMACs)
		}
	}

	// 2. When a device migrates IP, superseded discovery records must have ManagedDeviceID cleared.
	st, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var mu sync.Mutex
	dev := &device.Device{
		ID:            "dev-mig",
		Name:          "Mig-01",
		Host:          "192.0.2.10",
		SSHPort:       22,
		SSHUser:       "anisoprint",
		VNCPort:       5900,
		AIMode:        device.AIReadOnly,
		MoonrakerUUID: "uuid-mig",
		MACAddress:    "11:22:33:44:55:66",
		AutoConnect:   true,
	}
	_ = st.CreateDevice(context.Background(), dev)

	var onlineMap sync.Map
	onlineMap.Store("192.0.2.10", true)
	mgr := NewMoonrakerManager(st, RegistryHooks{
		ListManagedDevices: func(ctx context.Context) ([]*device.Device, error) {
			mu.Lock()
			defer mu.Unlock()
			cp := *dev
			return []*device.Device{&cp}, nil
		},
		IsHostReachable: func(_ context.Context, h string, _ int) bool {
			v, _ := onlineMap.Load(h)
			b, _ := v.(bool)
			return b
		},
		ProbeMoonraker: func(_ context.Context, ip string, _ int, _ int, _ string, _ time.Duration) MoonrakerProbeResult {
			return MoonrakerProbeResult{Reachable: true, UUID: "uuid-mig", MACAddress: "11:22:33:44:55:66"}
		},
		OnAddressChanged: func(_, _, newHost string, _ storage.DiscoveredDeviceRecord) error {
			mu.Lock()
			dev.Host = newHost
			mu.Unlock()
			return nil
		},
	}, nil)

	ctx := context.Background()
	mgr.HandleMDNSEvent(ctx, MDNSEvent{Kind: MDNSEventUpsert, ServiceName: "m", Port: 7125, IPv4s: []string{"192.0.2.10"}, TXT: map[string]string{"uuid": "uuid-mig"}, TTL: 120})
	onlineMap.Store("192.0.2.10", false)
	onlineMap.Store("192.0.2.20", true)
	mgr.HandleMDNSEvent(ctx, MDNSEvent{Kind: MDNSEventUpsert, ServiceName: "m", Port: 7125, IPv4s: []string{"192.0.2.20"}, TXT: map[string]string{"uuid": "uuid-mig"}, TTL: 120})

	linkedCount := 0
	for _, r := range mgr.ListDiscovered() {
		if r.ManagedDeviceID == "dev-mig" {
			linkedCount++
			if r.PrimaryIP != "192.0.2.20" {
				t.Fatalf("expected only new IP 192.0.2.20 linked, got %s", r.PrimaryIP)
			}
		}
	}
	if linkedCount != 1 {
		t.Fatalf("expected exactly 1 linked discovery record after migration, got %d", linkedCount)
	}
}
