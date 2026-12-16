package discovery

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const maxScanHosts = 1024

// LocalSubnet represents an active non-loopback IPv4 interface subnet on this host.
type LocalSubnet struct {
	Interface string `json:"interface"`
	IP        string `json:"ip"`
	CIDR      string `json:"cidr"`
}

// CandidateDevice is an unverified host discovered with an open SSH port.
type CandidateDevice struct {
	Host      string `json:"host"`
	SSHPort   int    `json:"ssh_port"`
	Hostname  string `json:"hostname,omitempty"`
	SSHBanner string `json:"ssh_banner,omitempty"`
	Reachable bool   `json:"reachable"`
}

// ScanTask tracks the progress and results of an authorized CIDR scan.
type ScanTask struct {
	TaskID     string            `json:"task_id"`
	CIDR       string            `json:"cidr"`
	SSHPort    int               `json:"ssh_port"`
	Status     string            `json:"status"` // running | completed | cancelled | failed
	Total      int               `json:"total"`
	Scanned    int               `json:"scanned"`
	Candidates []CandidateDevice `json:"candidates"`
	Error      string            `json:"error,omitempty"`
	StartedAt  time.Time         `json:"started_at"`
	FinishedAt *time.Time        `json:"finished_at,omitempty"`
}

// Manager runs user-initiated, bounded, cancellable LAN SSH port scans.
type Manager struct {
	mu       sync.RWMutex
	tasks    map[string]*ScanTask
	cancels  map[string]context.CancelFunc
	onUpdate func(ScanTask)
}

func NewManager(onUpdate func(ScanTask)) *Manager {
	return &Manager{
		tasks:    make(map[string]*ScanTask),
		cancels:  make(map[string]context.CancelFunc),
		onUpdate: onUpdate,
	}
}

func (m *Manager) Close() {
	m.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(m.cancels))
	for _, fn := range m.cancels {
		cancels = append(cancels, fn)
	}
	m.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

// ListLocalSubnets detects active local IPv4 subnets (capped to /24 for safety).
func ListLocalSubnets() ([]LocalSubnet, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []LocalSubnet
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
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
			ones, bits := ipNet.Mask.Size()
			if bits != 32 {
				continue
			}
			// Clamp wide masks to /24 by default to keep suggested scans fast and safe.
			if ones < 24 {
				ones = 24
			}
			addr, ok := netip.AddrFromSlice(v4)
			if !ok {
				continue
			}
			pfx := netip.PrefixFrom(addr, ones).Masked()
			out = append(out, LocalSubnet{
				Interface: iface.Name,
				IP:        v4.String(),
				CIDR:      pfx.String(),
			})
		}
	}
	return out, nil
}

// ExpandCIDR expands an IPv4 CIDR into host addresses, enforcing a 1024-host cap.
func ExpandCIDR(cidr string) ([]string, error) {
	pfx, err := netip.ParsePrefix(strings.TrimSpace(cidr))
	if err != nil {
		return nil, fmt.Errorf("invalid CIDR %q: %w", cidr, err)
	}
	if !pfx.Addr().Is4() {
		return nil, fmt.Errorf("only IPv4 CIDR scans are supported")
	}
	pfx = pfx.Masked()
	bits := 32 - pfx.Bits()
	if bits > 10 {
		return nil, fmt.Errorf("CIDR range too large (%s); maximum allowed is /22 (1024 hosts)", cidr)
	}

	var hosts []string
	for addr := pfx.Addr(); pfx.Contains(addr); addr = addr.Next() {
		hosts = append(hosts, addr.String())
		if len(hosts) > maxScanHosts {
			return nil, fmt.Errorf("CIDR range exceeds %d hosts", maxScanHosts)
		}
	}
	// Trim network & broadcast addresses for prefixes wider than /31.
	if pfx.Bits() <= 30 && len(hosts) > 2 {
		hosts = hosts[1 : len(hosts)-1]
	}
	return hosts, nil
}

func (m *Manager) StartScan(cidr string, sshPort int) (*ScanTask, error) {
	if sshPort <= 0 || sshPort > 65535 {
		sshPort = 22
	}
	hosts, err := ExpandCIDR(cidr)
	if err != nil {
		return nil, err
	}

	taskID := "scan-" + uuid.NewString()[:10]
	ctx, cancel := context.WithCancel(context.Background())

	task := &ScanTask{
		TaskID:     taskID,
		CIDR:       cidr,
		SSHPort:    sshPort,
		Status:     "running",
		Total:      len(hosts),
		Candidates: []CandidateDevice{},
		StartedAt:  time.Now().UTC(),
	}

	m.mu.Lock()
	m.tasks[taskID] = task
	m.cancels[taskID] = cancel
	cp := cloneTask(task)
	m.mu.Unlock()

	go m.runScan(ctx, taskID, hosts, sshPort)
	return &cp, nil
}

func (m *Manager) GetTask(taskID string) (*ScanTask, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.tasks[taskID]
	if !ok {
		return nil, false
	}
	cp := cloneTask(t)
	return &cp, true
}

func (m *Manager) CancelTask(taskID string) bool {
	m.mu.Lock()
	cancel, ok := m.cancels[taskID]
	t := m.tasks[taskID]
	m.mu.Unlock()
	if !ok || t == nil {
		return false
	}
	cancel()
	return true
}

func (m *Manager) runScan(ctx context.Context, taskID string, hosts []string, sshPort int) {
	const workers = 32
	jobs := make(chan string, len(hosts))
	for _, h := range hosts {
		jobs <- h
	}
	close(jobs)

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for host := range jobs {
				if ctx.Err() != nil {
					return
				}
				cand, found := probeSSHHost(ctx, host, sshPort)
				m.mu.Lock()
				t := m.tasks[taskID]
				if t != nil {
					t.Scanned++
					if found {
						t.Candidates = append(t.Candidates, cand)
					}
				}
				shouldEmit := t != nil && (found || t.Scanned%16 == 0 || t.Scanned == t.Total)
				var snap ScanTask
				if shouldEmit {
					snap = cloneTask(t)
				}
				m.mu.Unlock()
				if shouldEmit && m.onUpdate != nil {
					m.onUpdate(snap)
				}
			}
		}()
	}

	wg.Wait()

	now := time.Now().UTC()
	m.mu.Lock()
	t := m.tasks[taskID]
	delete(m.cancels, taskID)
	var final SnapOrNil
	if t != nil {
		if ctx.Err() != nil {
			t.Status = "cancelled"
		} else {
			t.Status = "completed"
		}
		t.FinishedAt = &now
		sort.Slice(t.Candidates, func(i, j int) bool {
			return t.Candidates[i].Host < t.Candidates[j].Host
		})
		cp := cloneTask(t)
		final.task = &cp
	}
	m.mu.Unlock()

	if final.task != nil && m.onUpdate != nil {
		m.onUpdate(*final.task)
	}
}

type SnapOrNil struct {
	task *ScanTask
}

func cloneTask(t *ScanTask) ScanTask {
	cp := *t
	cp.Candidates = append([]CandidateDevice(nil), t.Candidates...)
	return cp
}

func probeSSHHost(ctx context.Context, host string, sshPort int) (CandidateDevice, bool) {
	addr := net.JoinHostPort(host, strconv.Itoa(sshPort))
	dialer := &net.Dialer{Timeout: 450 * time.Millisecond}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return CandidateDevice{}, false
	}
	defer conn.Close()

	_ = conn.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
	line, _ := bufio.NewReader(conn).ReadString('\n')
	banner := strings.TrimSpace(line)

	var hostname string
	lookupCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	if names, err := net.DefaultResolver.LookupAddr(lookupCtx, host); err == nil && len(names) > 0 {
		hostname = strings.TrimSuffix(names[0], ".")
	}

	return CandidateDevice{
		Host:      host,
		SSHPort:   sshPort,
		Hostname:  hostname,
		SSHBanner: banner,
		Reachable: true,
	}, true
}
