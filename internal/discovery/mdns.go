package discovery

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

const (
	MoonrakerServiceType = "_moonraker._tcp.local."
	mdnsPort             = 5353
)

var (
	mdnsGroupIPv4 = net.IPv4(224, 0, 0, 251)
	mdnsGroupIPv6 = net.ParseIP("ff02::fb")
	mdnsDestIPv4  = &net.UDPAddr{IP: mdnsGroupIPv4, Port: mdnsPort}
	mdnsDestIPv6  = &net.UDPAddr{IP: mdnsGroupIPv6, Port: mdnsPort}
)

type MDNSEventKind string

const (
	MDNSEventUpsert  MDNSEventKind = "upsert"
	MDNSEventGoodbye MDNSEventKind = "goodbye"
)

// MDNSEvent represents a parsed _moonraker._tcp.local. service announcement,
// update, or goodbye (TTL=0).
type MDNSEvent struct {
	Kind          MDNSEventKind
	ServiceName   string // instance name without ._moonraker._tcp.local.
	Hostname      string
	Port          int
	IPv4s         []string
	IPv6s         []string
	TXT           map[string]string
	TTL           uint32
	InterfaceName string
}

// MDNSBrowser abstracts continuous mDNS browsing for real LAN and deterministic tests.
type MDNSBrowser interface {
	Start(ctx context.Context, ifaces []net.Interface) (<-chan MDNSEvent, error)
	TriggerQuery() error
	Warning() string
	Close() error
}

// RealMDNSBrowser implements RFC 6762/6763 continuous mDNS browsing using
// miekg/dns + SO_REUSEADDR/SO_REUSEPORT across Windows and Linux interfaces.
// 原生 mDNS 浏览器：支持多网卡绑定、SO_REUSEADDR 复用 5353 端口、
// 持续接收公告并识别 IP 变更与 TTL=0 Goodbye 报文。
type ifaceQuerySocket struct {
	iface net.Interface
	ip    string
	conn  net.PacketConn
}

type RealMDNSBrowser struct {
	mu            sync.Mutex
	queryInterval time.Duration
	ifaces        []net.Interface
	ifaceByIndex  map[int]string
	v4Conn        *ipv4.PacketConn
	v4Raw         net.PacketConn
	quSockets     []ifaceQuerySocket
	v6Conn        *ipv6.PacketConn
	v6Raw         net.PacketConn
	warning       string
	cancel        context.CancelFunc
	wg            sync.WaitGroup

	// Accumulates split PTR/SRV/TXT/A/AAAA packets by full service instance name.
	cacheMu sync.Mutex
	cache   map[string]*mdnsRecordCache
}

type mdnsRecordCache struct {
	serviceName string
	hostname    string
	port        int
	txt         map[string]string
	ipv4        map[string]struct{}
	ipv6        map[string]struct{}
	hostIPv4    map[string]map[string]struct{}
	hostIPv6    map[string]map[string]struct{}
	ttl         uint32
	ifaceName   string
	updatedAt   time.Time
}

func NewRealMDNSBrowser(queryInterval time.Duration) *RealMDNSBrowser {
	if queryInterval <= 0 {
		queryInterval = 30 * time.Second
	}
	return &RealMDNSBrowser{
		queryInterval: queryInterval,
		ifaceByIndex:  make(map[int]string),
		cache:         make(map[string]*mdnsRecordCache),
	}
}

func (b *RealMDNSBrowser) Warning() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.warning
}

func (b *RealMDNSBrowser) Start(ctx context.Context, ifaces []net.Interface) (<-chan MDNSEvent, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if len(ifaces) == 0 {
		return nil, fmt.Errorf("no usable multicast network interfaces available")
	}

	b.ifaces = append([]net.Interface(nil), ifaces...)
	b.ifaceByIndex = make(map[int]string, len(ifaces))
	for _, ifi := range ifaces {
		b.ifaceByIndex[ifi.Index] = ifi.Name
	}

	var warnings []string
	lc := net.ListenConfig{Control: mdnsSocketControl}

	v4Raw, err := lc.ListenPacket(ctx, "udp4", mdnsListenAddrIPv4)
	if err != nil {
		// Fallback to ephemeral port so active QU queries still work even if 5353 is locked.
		warnings = append(warnings, fmt.Sprintf("UDP 5353 bind failed (%v); passive mDNS announcements unavailable, using active query fallback", err))
		v4Raw, err = lc.ListenPacket(ctx, "udp4", "0.0.0.0:0")
		if err != nil {
			return nil, fmt.Errorf("open mDNS udp4 socket: %w", err)
		}
	}
	v4Conn := ipv4.NewPacketConn(v4Raw)
	_ = v4Conn.SetControlMessage(ipv4.FlagInterface, true)
	_ = v4Conn.SetMulticastTTL(255)

	joinedV4 := 0
	for i := range ifaces {
		if jErr := v4Conn.JoinGroup(&ifaces[i], &net.UDPAddr{IP: mdnsGroupIPv4}); jErr != nil {
			warnings = append(warnings, fmt.Sprintf("IPv4 JoinGroup %s: %v", ifaces[i].Name, jErr))
		} else {
			joinedV4++
		}
	}
	if joinedV4 == 0 && len(ifaces) > 0 {
		warnings = append(warnings, "failed to join IPv4 mDNS multicast group 224.0.0.251 on any selected interface")
	}
	b.v4Raw = v4Raw
	b.v4Conn = v4Conn

	// Per-interface ephemeral UDP4 sockets bound directly to each selected interface's
	// IPv4 address. On Windows, binding 0.0.0.0:0 fails to steer multicast queries out
	// of the target Wi-Fi/Ethernet NIC and misses unicast QU replies; binding <ifaceIP>:0
	// guarantees source-interface routing and direct unicast reply delivery.
	var quSockets []ifaceQuerySocket
	for _, ifi := range ifaces {
		addrs, addrErr := ifi.Addrs()
		if addrErr != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() {
				continue
			}
			s, sErr := net.ListenPacket("udp4", net.JoinHostPort(v4.String(), "0"))
			if sErr != nil {
				continue
			}
			quSockets = append(quSockets, ifaceQuerySocket{
				iface: ifi,
				ip:    v4.String(),
				conn:  s,
			})
			break
		}
	}
	b.quSockets = quSockets

	// Best-effort IPv6 mDNS listener.
	if v6Raw, err := lc.ListenPacket(ctx, "udp6", fmt.Sprintf("[::]:%d", mdnsPort)); err == nil {
		v6Conn := ipv6.NewPacketConn(v6Raw)
		_ = v6Conn.SetControlMessage(ipv6.FlagInterface, true)
		_ = v6Conn.SetMulticastHopLimit(255)
		for i := range ifaces {
			_ = v6Conn.JoinGroup(&ifaces[i], &net.UDPAddr{IP: mdnsGroupIPv6})
		}
		b.v6Raw = v6Raw
		b.v6Conn = v6Conn
	}

	b.warning = strings.Join(warnings, "; ")

	runCtx, cancel := context.WithCancel(ctx)
	b.cancel = cancel

	out := make(chan MDNSEvent, 64)
	msgCh := make(chan incomingDNS, 64)

	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer close(out)
		b.processLoop(runCtx, msgCh, out)
	}()

	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		b.readV4Loop(runCtx, v4Conn, msgCh)
	}()

	for _, qs := range b.quSockets {
		qs := qs
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			b.readPacketLoop(runCtx, qs.conn, qs.iface.Name, msgCh)
		}()
	}

	if b.v6Conn != nil {
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			b.readV6Loop(runCtx, b.v6Conn, msgCh)
		}()
	}

	// Burst initial queries for fast 3-5s startup discovery, then periodic queries.
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		_ = b.TriggerQuery()
		for _, delay := range []time.Duration{1 * time.Second, 2 * time.Second} {
			select {
			case <-runCtx.Done():
				return
			case <-time.After(delay):
				_ = b.TriggerQuery()
			}
		}
		ticker := time.NewTicker(b.queryInterval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				_ = b.TriggerQuery()
			}
		}
	}()

	return out, nil
}

func (b *RealMDNSBrowser) Close() error {
	b.mu.Lock()
	cancel := b.cancel
	v4Raw := b.v4Raw
	quSockets := b.quSockets
	v6Raw := b.v6Raw
	b.cancel = nil
	b.v4Raw = nil
	b.v4Conn = nil
	b.quSockets = nil
	b.v6Raw = nil
	b.v6Conn = nil
	b.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if v4Raw != nil {
		_ = v4Raw.Close()
	}
	for _, qs := range quSockets {
		_ = qs.conn.Close()
	}
	if v6Raw != nil {
		_ = v6Raw.Close()
	}
	b.wg.Wait()
	return nil
}

func (b *RealMDNSBrowser) TriggerQuery() error {
	qm := new(dns.Msg)
	qm.SetQuestion(MoonrakerServiceType, dns.TypePTR)
	qm.RecursionDesired = false
	bufQM, err := qm.Pack()
	if err != nil {
		return err
	}

	// RFC 6762 §5.4 QU bit (0x8000) requests unicast response directly to each
	// interface-bound socket, bypassing shared port-5353 contention on Windows.
	qu := new(dns.Msg)
	qu.Question = []dns.Question{{Name: MoonrakerServiceType, Qtype: dns.TypePTR, Qclass: dns.ClassINET | 0x8000}}
	bufQU, err := qu.Pack()
	if err != nil {
		return err
	}

	b.mu.Lock()
	v4 := b.v4Conn
	quSockets := append([]ifaceQuerySocket(nil), b.quSockets...)
	v6 := b.v6Conn
	ifaces := append([]net.Interface(nil), b.ifaces...)
	b.mu.Unlock()

	var sent int
	var lastErr error
	if v4 != nil {
		var wcm ipv4.ControlMessage
		for _, ifi := range ifaces {
			wcm.IfIndex = ifi.Index
			if _, err := v4.WriteTo(bufQM, &wcm, mdnsDestIPv4); err != nil {
				lastErr = err
			} else {
				sent++
			}
		}
	}
	for _, qs := range quSockets {
		if _, err := qs.conn.WriteTo(bufQU, mdnsDestIPv4); err != nil {
			lastErr = err
		} else {
			sent++
		}
	}
	if v6 != nil {
		var wcm ipv6.ControlMessage
		for _, ifi := range ifaces {
			wcm.IfIndex = ifi.Index
			if _, err := v6.WriteTo(bufQM, &wcm, mdnsDestIPv6); err == nil {
				sent++
			}
		}
	}
	if sent == 0 && lastErr != nil {
		return lastErr
	}
	return nil
}

type incomingDNS struct {
	msg       *dns.Msg
	ifaceName string
	srcIP     string
}

func extractUDPAddrIP(addr net.Addr) string {
	if u, ok := addr.(*net.UDPAddr); ok && u.IP != nil {
		return u.IP.String()
	}
	return ""
}

func (b *RealMDNSBrowser) readPacketLoop(ctx context.Context, conn net.PacketConn, ifaceName string, out chan<- incomingDNS) {
	buf := make([]byte, 65535)
	for {
		n, src, err := conn.ReadFrom(buf)
		if err != nil {
			return
		}
		var msg dns.Msg
		if err := msg.Unpack(buf[:n]); err != nil {
			continue
		}
		select {
		case out <- incomingDNS{msg: &msg, ifaceName: ifaceName, srcIP: extractUDPAddrIP(src)}:
		case <-ctx.Done():
			return
		}
	}
}

func (b *RealMDNSBrowser) readV4Loop(ctx context.Context, conn *ipv4.PacketConn, out chan<- incomingDNS) {
	buf := make([]byte, 65535)
	for {
		n, cm, src, err := conn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			return
		}
		var msg dns.Msg
		if err := msg.Unpack(buf[:n]); err != nil {
			continue
		}
		ifName := ""
		if cm != nil {
			ifName = b.ifaceByIndex[cm.IfIndex]
		}
		select {
		case out <- incomingDNS{msg: &msg, ifaceName: ifName, srcIP: extractUDPAddrIP(src)}:
		case <-ctx.Done():
			return
		}
	}
}

func (b *RealMDNSBrowser) readV6Loop(ctx context.Context, conn *ipv6.PacketConn, out chan<- incomingDNS) {
	buf := make([]byte, 65535)
	for {
		n, cm, src, err := conn.ReadFrom(buf)
		if err != nil {
			return
		}
		var msg dns.Msg
		if err := msg.Unpack(buf[:n]); err != nil {
			continue
		}
		ifName := ""
		if cm != nil {
			ifName = b.ifaceByIndex[cm.IfIndex]
		}
		select {
		case out <- incomingDNS{msg: &msg, ifaceName: ifName, srcIP: extractUDPAddrIP(src)}:
		case <-ctx.Done():
			return
		}
	}
}

func (b *RealMDNSBrowser) processLoop(ctx context.Context, in <-chan incomingDNS, out chan<- MDNSEvent) {
	for {
		select {
		case <-ctx.Done():
			return
		case pkt := <-in:
			events := b.parseMessage(pkt.msg, pkt.ifaceName, pkt.srcIP)
			for _, ev := range events {
				select {
				case out <- ev:
				case <-ctx.Done():
					return
				}
			}
		}
	}
}

func (b *RealMDNSBrowser) parseMessage(msg *dns.Msg, ifaceName, srcIP string) []MDNSEvent {
	sections := make([]dns.RR, 0, len(msg.Answer)+len(msg.Ns)+len(msg.Extra))
	sections = append(sections, msg.Answer...)
	sections = append(sections, msg.Ns...)
	sections = append(sections, msg.Extra...)

	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()

	touched := make(map[string]bool)
	goodbyes := make(map[string]bool)
	hostV4 := make(map[string][]string)
	hostV6 := make(map[string][]string)

	// Scope cache key by source IP so multiple printers cloned from the same image
	// (sharing identical service name & hostname) do not overwrite each other.
	makeCacheKey := func(fullInst string) string {
		return srcIP + "|" + strings.ToLower(fullInst)
	}

	ensureEntry := func(fullInst string) (string, *mdnsRecordCache) {
		ck := makeCacheKey(fullInst)
		rec, ok := b.cache[ck]
		if !ok {
			instName := strings.TrimSuffix(fullInst, "."+MoonrakerServiceType)
			instName = strings.TrimSuffix(instName, ".")
			instName = unescapeDNSLabel(instName)
			rec = &mdnsRecordCache{
				serviceName: instName,
				txt:         make(map[string]string),
				ipv4:        make(map[string]struct{}),
				ipv6:        make(map[string]struct{}),
				hostIPv4:    make(map[string]map[string]struct{}),
				hostIPv6:    make(map[string]map[string]struct{}),
			}
			b.cache[ck] = rec
		}
		if ifaceName != "" {
			rec.ifaceName = ifaceName
		}
		rec.updatedAt = time.Now()
		return ck, rec
	}

	for _, rr := range sections {
		switch r := rr.(type) {
		case *dns.PTR:
			if !strings.EqualFold(r.Hdr.Name, MoonrakerServiceType) {
				continue
			}
			ck, rec := ensureEntry(r.Ptr)
			if r.Hdr.Ttl == 0 {
				goodbyes[ck] = true
			} else {
				rec.ttl = r.Hdr.Ttl
				touched[ck] = true
			}
		case *dns.SRV:
			if !strings.HasSuffix(strings.ToLower(r.Hdr.Name), strings.ToLower(MoonrakerServiceType)) {
				continue
			}
			ck, rec := ensureEntry(r.Hdr.Name)
			if r.Hdr.Ttl == 0 {
				goodbyes[ck] = true
			} else {
				rec.hostname = strings.ToLower(strings.TrimSuffix(r.Target, "."))
				rec.port = int(r.Port)
				rec.ttl = r.Hdr.Ttl
				touched[ck] = true
			}
		case *dns.TXT:
			if !strings.HasSuffix(strings.ToLower(r.Hdr.Name), strings.ToLower(MoonrakerServiceType)) {
				continue
			}
			ck, rec := ensureEntry(r.Hdr.Name)
			if r.Hdr.Ttl > 0 {
				for _, kv := range r.Txt {
					if idx := strings.IndexByte(kv, '='); idx > 0 {
						k := strings.ToLower(strings.TrimSpace(kv[:idx]))
						v := strings.TrimSpace(kv[idx+1:])
						rec.txt[k] = v
					}
				}
				touched[ck] = true
			}
		case *dns.A:
			if r.Hdr.Ttl == 0 {
				continue
			}
			host := strings.ToLower(strings.TrimSuffix(r.Hdr.Name, "."))
			hostV4[host] = append(hostV4[host], r.A.String())
		case *dns.AAAA:
			if r.Hdr.Ttl == 0 {
				continue
			}
			host := strings.ToLower(strings.TrimSuffix(r.Hdr.Name, "."))
			hostV6[host] = append(hostV6[host], r.AAAA.String())
		}
	}

	// Attach A / AAAA records ONLY to entries from the same source IP (or when srcIP=="").
	if len(hostV4) > 0 || len(hostV6) > 0 {
		prefix := srcIP + "|"
		for ck, rec := range b.cache {
			if !strings.HasPrefix(ck, prefix) || rec.hostname == "" {
				continue
			}
			if ips, ok := hostV4[rec.hostname]; ok {
				rec.ipv4 = make(map[string]struct{}, len(ips))
				for _, ip := range ips {
					rec.ipv4[ip] = struct{}{}
				}
				touched[ck] = true
			}
			if ips, ok := hostV6[rec.hostname]; ok {
				rec.ipv6 = make(map[string]struct{}, len(ips))
				for _, ip := range ips {
					rec.ipv6[ip] = struct{}{}
				}
				touched[ck] = true
			}
		}
	}

	// Evict stale mDNS cache entries that never sent a TTL=0 goodbye.
	if len(b.cache) > 64 {
		cutoff := time.Now().Add(-10 * time.Minute)
		for ck, rec := range b.cache {
			if !touched[ck] && !goodbyes[ck] && rec.updatedAt.Before(cutoff) {
				delete(b.cache, ck)
			}
		}
	}

	var out []MDNSEvent
	for ck := range goodbyes {
		rec := b.cache[ck]
		if rec != nil {
			out = append(out, MDNSEvent{
				Kind:          MDNSEventGoodbye,
				ServiceName:   rec.serviceName,
				Hostname:      rec.hostname,
				Port:          rec.port,
				IPv4s:         mapKeysSorted(rec.ipv4),
				IPv6s:         mapKeysSorted(rec.ipv6),
				InterfaceName: rec.ifaceName,
				TTL:           0,
			})
			delete(b.cache, ck)
		}
		delete(touched, ck)
	}

	for ck := range touched {
		rec := b.cache[ck]
		if rec == nil {
			continue
		}
		if rec.port == 0 || (len(rec.ipv4) == 0 && len(rec.ipv6) == 0) {
			instFQDN := rec.serviceName + "." + MoonrakerServiceType
			if rec.hostname == "" {
				go b.queryInstance(instFQDN)
			} else {
				go b.queryHostAddress(rec.hostname)
			}
			continue
		}
		v4s := mapKeysSorted(rec.ipv4)
		v6s := mapKeysSorted(rec.ipv6)
		txtCopy := make(map[string]string, len(rec.txt))
		for k, v := range rec.txt {
			txtCopy[k] = v
		}
		out = append(out, MDNSEvent{
			Kind:          MDNSEventUpsert,
			ServiceName:   rec.serviceName,
			Hostname:      rec.hostname,
			Port:          rec.port,
			IPv4s:         v4s,
			IPv6s:         v6s,
			TXT:           txtCopy,
			TTL:           rec.ttl,
			InterfaceName: rec.ifaceName,
		})
	}
	return out
}

func (b *RealMDNSBrowser) queryInstance(fullInst string) {
	m := new(dns.Msg)
	m.Question = []dns.Question{
		{Name: fullInst, Qtype: dns.TypeSRV, Qclass: dns.ClassINET},
		{Name: fullInst, Qtype: dns.TypeTXT, Qclass: dns.ClassINET},
	}
	_ = b.sendRawQuery(m)
}

func (b *RealMDNSBrowser) queryHostAddress(hostname string) {
	fqdn := strings.TrimSuffix(hostname, ".") + "."
	m := new(dns.Msg)
	m.Question = []dns.Question{
		{Name: fqdn, Qtype: dns.TypeA, Qclass: dns.ClassINET},
		{Name: fqdn, Qtype: dns.TypeAAAA, Qclass: dns.ClassINET},
	}
	_ = b.sendRawQuery(m)
}

func (b *RealMDNSBrowser) sendRawQuery(m *dns.Msg) error {
	buf, err := m.Pack()
	if err != nil {
		return err
	}
	b.mu.Lock()
	v4 := b.v4Conn
	ifaces := append([]net.Interface(nil), b.ifaces...)
	b.mu.Unlock()
	if v4 != nil {
		var wcm ipv4.ControlMessage
		for _, ifi := range ifaces {
			wcm.IfIndex = ifi.Index
			_, _ = v4.WriteTo(buf, &wcm, mdnsDestIPv4)
		}
	}
	return nil
}

func mapKeysSorted(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	// deterministic order
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func unescapeDNSLabel(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			b.WriteByte(s[i])
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
