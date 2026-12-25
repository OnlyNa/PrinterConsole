package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"printer-console/internal/device"
	"printer-console/internal/security"
	"printer-console/internal/storage"
)

const discoveryConfigKey = "discovery.config"

// DiscoveryConfig controls Moonraker mDNS auto-discovery and health monitoring.
type DiscoveryConfig struct {
	Enabled                   bool     `json:"enabled"`
	AutoConnectAuthorized     bool     `json:"auto_connect_authorized"`
	SelectedInterfaces        []string `json:"selected_interfaces"`
	InitialWindowSec          int      `json:"initial_window_sec"`
	QueryIntervalSec          int      `json:"query_interval_sec"`
	HTTPProbeTimeoutSec       int      `json:"http_probe_timeout_sec"`
	HealthCheckIntervalSec    int      `json:"health_check_interval_sec"`
	FailureThreshold          int      `json:"failure_threshold"`
	MaxConcurrentHealthChecks int      `json:"max_concurrent_health_checks"`
	MaxConcurrentSSH          int      `json:"max_concurrent_ssh"`
	MaxConcurrentAutoVNC      int      `json:"max_concurrent_auto_vnc"`
}

func DefaultDiscoveryConfig() DiscoveryConfig {
	return DiscoveryConfig{
		Enabled:                   true,
		AutoConnectAuthorized:     true,
		SelectedInterfaces:        []string{},
		InitialWindowSec:          4,
		QueryIntervalSec:          30,
		HTTPProbeTimeoutSec:       3,
		HealthCheckIntervalSec:    15,
		FailureThreshold:          3,
		MaxConcurrentHealthChecks: 10,
		MaxConcurrentSSH:          6,
		MaxConcurrentAutoVNC:      4,
	}
}

func (c *DiscoveryConfig) Normalize() {
	if c.InitialWindowSec <= 0 {
		c.InitialWindowSec = 4
	}
	if c.QueryIntervalSec < 5 {
		c.QueryIntervalSec = 30
	}
	if c.HTTPProbeTimeoutSec <= 0 {
		c.HTTPProbeTimeoutSec = 3
	}
	if c.HealthCheckIntervalSec < 3 {
		c.HealthCheckIntervalSec = 15
	}
	if c.FailureThreshold <= 0 {
		c.FailureThreshold = 3
	}
	if c.MaxConcurrentHealthChecks <= 0 {
		c.MaxConcurrentHealthChecks = 10
	}
	if c.MaxConcurrentSSH <= 0 {
		c.MaxConcurrentSSH = 6
	}
	if c.MaxConcurrentAutoVNC <= 0 {
		c.MaxConcurrentAutoVNC = 4
	}
}

// ServiceStatus summarizes the runtime state of Moonraker auto-discovery.
type ServiceStatus struct {
	Running               bool       `json:"running"`
	Enabled               bool       `json:"enabled"`
	AutoConnectAuthorized bool       `json:"auto_connect_authorized"`
	ActiveInterfaces      []string   `json:"active_interfaces"`
	Warning               string     `json:"warning,omitempty"`
	LastRefreshAt         *time.Time `json:"last_refresh_at,omitempty"`
	LastCompletedAt       *time.Time `json:"last_completed_at,omitempty"`
	DiscoveredTotal       int        `json:"discovered_total"`
	UnmanagedCount        int        `json:"unmanaged_count"`
	ConflictCount         int        `json:"conflict_count"`
}

// RegistryHooks connects MoonrakerManager to application device registry,
// SSH/VNC recovery, and event broadcasting without circular package dependencies.
type RegistryHooks struct {
	ListManagedDevices     func(ctx context.Context) ([]*device.Device, error)
	IsHostReachable        func(ctx context.Context, host string, port int) bool
	ProbeMoonraker         func(ctx context.Context, ip string, port, httpsPort int, routePrefix string, timeout time.Duration) MoonrakerProbeResult
	OnEvent                func(eventType, deviceID string, payload any)
	OnDeviceDiscovered     func(rec storage.DiscoveredDeviceRecord)
	OnIdentityConflict     func(rec storage.DiscoveredDeviceRecord, matchedDeviceID, reason string)
	OnAddressChanged       func(devID, oldHost, newHost string, rec storage.DiscoveredDeviceRecord) error
	OnManagedMetadataSync  func(devID string, rec storage.DiscoveredDeviceRecord)
	OnDeviceOnline         func(devID string)
	OnDeviceOffline        func(devID string)
	OnDiscoveryStateChange func(devID string, state device.DiscoveryState)
}

// MoonrakerManager manages continuous _moonraker._tcp.local. mDNS discovery,
// HTTP verification, identity matching/conflict detection, and health polling.
type MoonrakerManager struct {
	store          *storage.Store
	hooks          RegistryHooks
	browserFactory func(queryInterval time.Duration) MDNSBrowser
	log            *slog.Logger

	mu             sync.RWMutex
	cfg            DiscoveryConfig
	running        bool
	activeIfaces   []string
	lastIfaceKey   string
	warning        string
	lastRefreshAt  *time.Time
	lastCompleteAt *time.Time
	records        map[string]*storage.DiscoveredDeviceRecord
	lastProbeAt    map[string]time.Time
	managedFails   map[string]int
	managedOnline  map[string]bool
	discFails      map[string]int

	browserMu    sync.Mutex
	browser      MDNSBrowser
	browseCtx    context.Context
	browseCan    context.CancelFunc
	eventLocksMu sync.Mutex
	eventLocks   map[string]*sync.Mutex

	rootCtx context.Context
	rootCan context.CancelFunc
	wg      sync.WaitGroup
}

func NewMoonrakerManager(store *storage.Store, hooks RegistryHooks, log *slog.Logger) *MoonrakerManager {
	if log == nil {
		log = slog.Default()
	}
	if hooks.ProbeMoonraker == nil {
		hooks.ProbeMoonraker = ProbeMoonrakerHTTP
	}
	if hooks.IsHostReachable == nil {
		hooks.IsHostReachable = defaultTCPReachable
	}

	cfg := DefaultDiscoveryConfig()
	if store != nil {
		if raw, ok, err := store.GetSetting(context.Background(), discoveryConfigKey); err == nil && ok {
			_ = json.Unmarshal([]byte(raw), &cfg)
		}
	}
	cfg.Normalize()

	m := &MoonrakerManager{
		store:         store,
		hooks:         hooks,
		log:           log,
		cfg:           cfg,
		records:       make(map[string]*storage.DiscoveredDeviceRecord),
		lastProbeAt:   make(map[string]time.Time),
		managedFails:  make(map[string]int),
		managedOnline: make(map[string]bool),
		discFails:     make(map[string]int),
		eventLocks:    make(map[string]*sync.Mutex),
		browserFactory: func(d time.Duration) MDNSBrowser {
			return NewRealMDNSBrowser(d)
		},
	}

	if store != nil {
		if saved, err := store.ListDiscoveredDevices(context.Background()); err == nil {
			for _, rec := range saved {
				// On restart, previously seen entries start STALE until fresh announcement/probe.
				rec.DiscoveryState = string(device.DiscoveryStale)
				m.records[rec.DiscoveryID] = rec
			}
		}
	}
	return m
}

// SetBrowserFactory overrides the mDNS browser constructor (used in tests with mock publishers).
func (m *MoonrakerManager) SetBrowserFactory(fn func(queryInterval time.Duration) MDNSBrowser) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.browserFactory = fn
}

func (m *MoonrakerManager) Start(ctx context.Context) {
	m.mu.Lock()
	if m.rootCtx != nil {
		m.mu.Unlock()
		return
	}
	m.rootCtx, m.rootCan = context.WithCancel(ctx)
	enabled := m.cfg.Enabled
	m.mu.Unlock()

	if enabled {
		m.startBrowser()
	}

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.backgroundLoop()
	}()
}

func (m *MoonrakerManager) Close() {
	m.mu.Lock()
	can := m.rootCan
	m.rootCan = nil
	m.rootCtx = nil
	m.mu.Unlock()

	m.stopBrowser()
	if can != nil {
		can()
	}
	m.wg.Wait()
}

func (m *MoonrakerManager) GetConfig() DiscoveryConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cp := m.cfg
	cp.SelectedInterfaces = append([]string(nil), m.cfg.SelectedInterfaces...)
	return cp
}

func (m *MoonrakerManager) UpdateConfig(ctx context.Context, next DiscoveryConfig) (DiscoveryConfig, error) {
	next.Normalize()
	if m.store != nil {
		raw, err := json.Marshal(next)
		if err != nil {
			return next, err
		}
		if err := m.store.SetSetting(ctx, discoveryConfigKey, string(raw)); err != nil {
			return next, err
		}
	}

	m.mu.Lock()
	prev := m.cfg
	m.cfg = next
	rootActive := m.rootCtx != nil
	m.mu.Unlock()

	if rootActive {
		if !next.Enabled {
			m.stopBrowser()
		} else if !prev.Enabled || !equalStringSlices(prev.SelectedInterfaces, next.SelectedInterfaces) || prev.QueryIntervalSec != next.QueryIntervalSec {
			m.stopBrowser()
			m.startBrowser()
		}
	}
	return next, nil
}

func (m *MoonrakerManager) GetStatus() ServiceStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	st := ServiceStatus{
		Running:               m.running,
		Enabled:               m.cfg.Enabled,
		AutoConnectAuthorized: m.cfg.AutoConnectAuthorized,
		ActiveInterfaces:      append([]string(nil), m.activeIfaces...),
		Warning:               m.warning,
		LastRefreshAt:         m.lastRefreshAt,
		LastCompletedAt:       m.lastCompleteAt,
		DiscoveredTotal:       len(m.records),
	}
	for _, r := range m.records {
		if r.ManagedDeviceID == "" {
			st.UnmanagedCount++
		}
		if r.IdentityConflict {
			st.ConflictCount++
		}
	}
	return st
}

func (m *MoonrakerManager) ListDiscovered() []storage.DiscoveredDeviceRecord {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]storage.DiscoveredDeviceRecord, 0, len(m.records))
	for _, r := range m.records {
		cp := *r
		cp.IPv4Addresses = append([]string(nil), r.IPv4Addresses...)
		cp.IPv6Addresses = append([]string(nil), r.IPv6Addresses...)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ManagedDeviceID != out[j].ManagedDeviceID {
			return out[i].ManagedDeviceID == ""
		}
		return out[i].LastSeen.After(out[j].LastSeen)
	})
	return out
}

func (m *MoonrakerManager) GetDiscovered(discoveryID string) (*storage.DiscoveredDeviceRecord, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.records[discoveryID]
	if !ok {
		return nil, false
	}
	cp := *r
	cp.IPv4Addresses = append([]string(nil), r.IPv4Addresses...)
	cp.IPv6Addresses = append([]string(nil), r.IPv6Addresses...)
	return &cp, true
}

// BindManagedDevice synchronously associates a discovered record with a managed device ID
// and optionally clears stale links from previous records pointing to that device.
func (m *MoonrakerManager) BindManagedDevice(ctx context.Context, discoveryID, deviceID string, clearOtherLinks bool) {
	m.mu.Lock()
	var updated []*storage.DiscoveredDeviceRecord
	if r, ok := m.records[discoveryID]; ok {
		r.ManagedDeviceID = deviceID
		r.IdentityConflict = false
		r.ConflictReason = ""
		cp := *r
		cp.IPv4Addresses = append([]string(nil), r.IPv4Addresses...)
		cp.IPv6Addresses = append([]string(nil), r.IPv6Addresses...)
		updated = append(updated, &cp)
	}
	if clearOtherLinks && deviceID != "" {
		for id, r := range m.records {
			if id != discoveryID && r.ManagedDeviceID == deviceID {
				r.ManagedDeviceID = ""
				r.IdentityConflict = false
				r.ConflictReason = ""
				cp := *r
				cp.IPv4Addresses = append([]string(nil), r.IPv4Addresses...)
				cp.IPv6Addresses = append([]string(nil), r.IPv6Addresses...)
				updated = append(updated, &cp)
			}
		}
	}
	m.mu.Unlock()

	if m.store != nil {
		for _, cp := range updated {
			_ = m.store.UpsertDiscoveredDevice(ctx, cp)
		}
	}
}

func (m *MoonrakerManager) ListInterfaces() ([]NetworkInterfaceInfo, error) {
	cfg := m.GetConfig()
	infos, _, err := InspectInterfaces(cfg.SelectedInterfaces)
	return infos, err
}

func (m *MoonrakerManager) Refresh(ctx context.Context) error {
	now := time.Now().UTC()
	m.mu.Lock()
	m.lastRefreshAt = &now
	enabled := m.cfg.Enabled
	window := time.Duration(m.cfg.InitialWindowSec) * time.Second
	m.mu.Unlock()

	if !enabled {
		return fmt.Errorf("automatic Moonraker discovery is disabled in settings")
	}

	m.emitEvent("discovery.started", "", map[string]any{"timestamp": now})

	m.browserMu.Lock()
	b := m.browser
	m.browserMu.Unlock()

	if b == nil {
		m.startBrowser()
		m.browserMu.Lock()
		b = m.browser
		m.browserMu.Unlock()
	}
	if b == nil {
		errMsg := m.GetStatus().Warning
		if errMsg == "" {
			errMsg = "mDNS discovery browser could not start"
		}
		m.emitEvent("discovery.error", "", map[string]any{"error": errMsg})
		return fmt.Errorf("%s", errMsg)
	}

	if err := b.TriggerQuery(); err != nil {
		m.emitEvent("discovery.error", "", map[string]any{"error": err.Error()})
		return err
	}

	go func() {
		select {
		case <-time.After(window):
		case <-ctx.Done():
			return
		}
		doneAt := time.Now().UTC()
		m.mu.Lock()
		m.lastCompleteAt = &doneAt
		m.mu.Unlock()
		m.emitEvent("discovery.completed", "", m.GetStatus())
	}()
	return nil
}

// RefreshDeviceAddress actively queries mDNS and Moonraker HTTP for a specific
// managed device and returns its latest record/status.
func (m *MoonrakerManager) RefreshDeviceAddress(ctx context.Context, dev *device.Device) (*storage.DiscoveredDeviceRecord, error) {
	if dev == nil {
		return nil, fmt.Errorf("device is nil")
	}
	_ = m.Refresh(ctx)
	select {
	case <-time.After(1500 * time.Millisecond):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	m.mu.RLock()
	var matched *storage.DiscoveredDeviceRecord
	for _, r := range m.records {
		if r.ManagedDeviceID == dev.ID || (dev.MoonrakerUUID != "" && r.UUID == dev.MoonrakerUUID) {
			cp := *r
			matched = &cp
			break
		}
	}
	m.mu.RUnlock()
	if matched != nil {
		return matched, nil
	}
	// Fallback direct Moonraker HTTP check on known host/port.
	port := dev.MoonrakerPort
	if port == 0 {
		port = 7125
	}
	res := m.hooks.ProbeMoonraker(ctx, dev.Host, port, dev.MoonrakerHTTPSPort, dev.MoonrakerRoutePrefix, 3*time.Second)
	if !res.Reachable {
		return nil, fmt.Errorf("no mDNS announcement found and Moonraker API unreachable at %s:%d", dev.Host, port)
	}
	return &storage.DiscoveredDeviceRecord{
		DiscoveryID:           "direct:" + dev.ID,
		ServiceName:           dev.MDNSServiceName,
		Hostname:              firstNonEmpty(res.Hostname, dev.MDNSHostname),
		UUID:                  firstNonEmpty(res.UUID, dev.MoonrakerUUID),
		PrimaryIP:             dev.Host,
		IPv4Addresses:         []string{dev.Host},
		Port:                  port,
		Version:               res.Version,
		MACAddress:            res.MACAddress,
		DiscoverySource:       "direct_http",
		MoonrakerReachable:    true,
		MoonrakerAuthRequired: res.AuthRequired,
		DiscoveryState:        string(device.DiscoveryDiscovered),
		NetworkState:          string(device.ReachabilityOnline),
		ManagedDeviceID:       dev.ID,
		LastSeen:              time.Now().UTC(),
	}, nil
}

func (m *MoonrakerManager) startBrowser() {
	m.browserMu.Lock()
	defer m.browserMu.Unlock()

	if m.browser != nil {
		return
	}

	m.mu.RLock()
	rootCtx := m.rootCtx
	cfg := m.cfg
	factory := m.browserFactory
	m.mu.RUnlock()
	if rootCtx == nil {
		return
	}

	infos, ifaces, err := InspectInterfaces(cfg.SelectedInterfaces)
	if err != nil {
		m.mu.Lock()
		m.running = false
		m.warning = fmt.Sprintf("enumerate network interfaces failed: %v", err)
		m.mu.Unlock()
		return
	}

	ifaceNames := make([]string, 0, len(ifaces))
	for _, ifi := range ifaces {
		ifaceNames = append(ifaceNames, ifi.Name)
	}
	ifaceKey := InterfaceSnapshotKey(infos)

	if len(ifaces) == 0 {
		m.mu.Lock()
		m.running = false
		m.activeIfaces = nil
		m.lastIfaceKey = ifaceKey
		m.warning = "未找到可用的组播局域网接口（mDNS 不可用，请检查网络连接或使用手动添加 IP）"
		m.mu.Unlock()
		return
	}

	bCtx, bCan := context.WithCancel(rootCtx)
	browser := factory(time.Duration(cfg.QueryIntervalSec) * time.Second)
	evCh, err := browser.Start(bCtx, ifaces)
	if err != nil {
		bCan()
		m.mu.Lock()
		m.running = false
		m.activeIfaces = ifaceNames
		m.lastIfaceKey = ifaceKey
		m.warning = fmt.Sprintf("mDNS 启动失败（可能受防火墙或 5353 端口限制，仍可手动添加 IP）: %v", err)
		m.mu.Unlock()
		m.emitEvent("discovery.error", "", map[string]any{"error": m.warning})
		return
	}

	now := time.Now().UTC()
	m.browser = browser
	m.browseCtx = bCtx
	m.browseCan = bCan

	m.mu.Lock()
	m.running = true
	m.activeIfaces = ifaceNames
	m.lastIfaceKey = ifaceKey
	m.warning = browser.Warning()
	m.lastRefreshAt = &now
	m.mu.Unlock()

	m.emitEvent("discovery.started", "", map[string]any{"interfaces": ifaceNames, "timestamp": now})

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		sem := make(chan struct{}, 8)
		var eventWG sync.WaitGroup
		defer eventWG.Wait()
		for {
			select {
			case <-bCtx.Done():
				return
			case ev, ok := <-evCh:
				if !ok {
					return
				}
				select {
				case sem <- struct{}{}:
				case <-bCtx.Done():
					return
				}
				eventWG.Add(1)
				go func(e MDNSEvent) {
					defer eventWG.Done()
					defer func() { <-sem }()
					lk := m.mdnsEventLock(e)
					lk.Lock()
					defer lk.Unlock()
					m.HandleMDNSEvent(bCtx, e)
				}(ev)
			}
		}
	}()

	// Emit discovery.completed after initial discovery window.
	window := time.Duration(cfg.InitialWindowSec) * time.Second
	go func() {
		select {
		case <-time.After(window):
			done := time.Now().UTC()
			m.mu.Lock()
			m.lastCompleteAt = &done
			m.mu.Unlock()
			m.emitEvent("discovery.completed", "", m.GetStatus())
		case <-bCtx.Done():
		}
	}()
}

func (m *MoonrakerManager) stopBrowser() {
	m.browserMu.Lock()
	b := m.browser
	can := m.browseCan
	m.browser = nil
	m.browseCtx = nil
	m.browseCan = nil
	m.browserMu.Unlock()

	if can != nil {
		can()
	}
	if b != nil {
		_ = b.Close()
	}
	m.mu.Lock()
	m.running = false
	m.mu.Unlock()
}

func (m *MoonrakerManager) backgroundLoop() {
	cfg := m.GetConfig()
	healthInterval := time.Duration(cfg.HealthCheckIntervalSec) * time.Second
	if healthInterval < 3*time.Second {
		healthInterval = 15 * time.Second
	}

	healthTicker := time.NewTicker(healthInterval)
	ifaceTicker := time.NewTicker(10 * time.Second)
	defer healthTicker.Stop()
	defer ifaceTicker.Stop()

	for {
		m.mu.RLock()
		ctx := m.rootCtx
		m.mu.RUnlock()
		if ctx == nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ifaceTicker.C:
			m.checkInterfaceChanges()
		case <-healthTicker.C:
			m.runHealthChecks(ctx)
		}
	}
}

func (m *MoonrakerManager) checkInterfaceChanges() {
	cfg := m.GetConfig()
	if !cfg.Enabled {
		return
	}
	infos, _, err := InspectInterfaces(cfg.SelectedInterfaces)
	if err != nil {
		return
	}
	nextKey := InterfaceSnapshotKey(infos)
	m.mu.RLock()
	prevKey := m.lastIfaceKey
	running := m.running
	m.mu.RUnlock()

	if nextKey != prevKey || (!running && nextKey != "") {
		m.log.Info("network interfaces changed, restarting mDNS discovery", "interfaces_key", nextKey)
		m.stopBrowser()
		m.startBrowser()
	}
}

func (m *MoonrakerManager) mdnsEventLock(ev MDNSEvent) *sync.Mutex {
	port := ev.Port
	if port <= 0 {
		port = 7125
	}
	key := selectPreferredIP(ev.IPv4s, ev.IPv6s)
	if key == "" {
		key = strings.ToLower(ev.ServiceName)
	}
	key = fmt.Sprintf("%s:%d", key, port)
	m.eventLocksMu.Lock()
	defer m.eventLocksMu.Unlock()
	if m.eventLocks == nil {
		m.eventLocks = make(map[string]*sync.Mutex)
	}
	lk, ok := m.eventLocks[key]
	if !ok {
		lk = &sync.Mutex{}
		m.eventLocks[key] = lk
	}
	return lk
}

// HandleMDNSEvent processes a single Moonraker mDNS announcement, update, or goodbye.
// Exported for deterministic simulation in integration tests.
func (m *MoonrakerManager) HandleMDNSEvent(ctx context.Context, ev MDNSEvent) {
	if ev.ServiceName == "" {
		return
	}
	port := ev.Port
	if port <= 0 {
		port = 7125
	}
	primaryIP := selectPreferredIP(ev.IPv4s, ev.IPv6s)
	now := time.Now().UTC()

	if ev.Kind == MDNSEventGoodbye {
		m.mu.Lock()
		var targets []*storage.DiscoveredDeviceRecord
		if primaryIP != "" {
			discID := fmt.Sprintf("mdns:%s:%d", primaryIP, port)
			if rec, ok := m.records[discID]; ok {
				targets = append(targets, rec)
			}
		} else {
			for _, rec := range m.records {
				if strings.EqualFold(rec.ServiceName, ev.ServiceName) && (ev.Port == 0 || rec.Port == ev.Port) {
					targets = append(targets, rec)
				}
			}
		}
		var snapshots []storage.DiscoveredDeviceRecord
		for _, rec := range targets {
			rec.DiscoveryState = string(device.DiscoveryNotDiscovered)
			rec.TTL = 0
			snapshots = append(snapshots, *rec)
		}
		m.mu.Unlock()

		for i := range snapshots {
			cp := snapshots[i]
			if m.store != nil {
				_ = m.store.UpsertDiscoveredDevice(ctx, &cp)
			}
			if cp.ManagedDeviceID != "" && m.hooks.OnDiscoveryStateChange != nil {
				m.hooks.OnDiscoveryStateChange(cp.ManagedDeviceID, device.DiscoveryNotDiscovered)
			}
		}
		return
	}

	if primaryIP == "" {
		return
	}

	// Cloned system images (e.g. anisoprint fleet) share identical ServiceName, Hostname,
	// and Moonraker UUID; keying discovered records by primary IP + port keeps each physical
	// printer distinct while merging co-located _moonraker._tcp records (e.g. Harbormaster + Moonraker)
	// on the same host.
	discID := fmt.Sprintf("mdns:%s:%d", primaryIP, port)

	txtUUID := strings.TrimSpace(ev.TXT["uuid"])
	txtVersion := strings.TrimSpace(ev.TXT["version"])
	txtRoute := SanitizeRoutePrefix(ev.TXT["route_prefix"])
	txtHTTPS, _ := strconv.Atoi(strings.TrimSpace(ev.TXT["https_port"]))

	m.mu.Lock()
	existing := m.records[discID]
	cfg := m.cfg
	lastProbed := m.lastProbeAt[discID]
	needHTTPProbe := existing == nil ||
		existing.PrimaryIP != primaryIP ||
		existing.Port != port ||
		now.Sub(lastProbed) >= time.Duration(cfg.HealthCheckIntervalSec)*time.Second
	if needHTTPProbe {
		m.lastProbeAt[discID] = now
	}
	m.mu.Unlock()

	var probeRes MoonrakerProbeResult
	if needHTTPProbe {
		probeRes = m.hooks.ProbeMoonraker(ctx, primaryIP, port, txtHTTPS, txtRoute, time.Duration(cfg.HTTPProbeTimeoutSec)*time.Second)
	} else if existing != nil {
		probeRes = MoonrakerProbeResult{
			Reachable:    existing.MoonrakerReachable,
			AuthRequired: existing.MoonrakerAuthRequired,
			Version:      existing.Version,
			UUID:         existing.UUID,
			MACAddress:   existing.MACAddress,
			Hostname:     existing.Hostname,
			Error:        existing.MoonrakerError,
		}
	}

	finalUUID := firstNonEmpty(txtUUID, probeRes.UUID)
	finalVersion := firstNonEmpty(probeRes.Version, txtVersion)
	finalHostname := firstNonEmpty(strings.TrimSuffix(ev.Hostname, ".local"), probeRes.Hostname, ev.ServiceName)
	netState := string(device.ReachabilityOnline)
	if needHTTPProbe && !probeRes.Reachable {
		// mDNS packet just arrived so host is on network, check if Moonraker HTTP refused vs offline.
		if !m.hooks.IsHostReachable(ctx, primaryIP, port) {
			netState = string(device.ReachabilityOffline)
		}
	}

	m.mu.Lock()
	rec, existed := m.records[discID]
	var prevCopy storage.DiscoveredDeviceRecord
	if existed {
		prevCopy = *rec
	} else {
		rec = &storage.DiscoveredDeviceRecord{
			DiscoveryID:     discID,
			DiscoverySource: "moonraker_mdns",
			FirstSeen:       now,
		}
		m.records[discID] = rec
	}

	// Prefer the Moonraker service record over co-located companion services (e.g. Harbormaster)
	// on the same IP:port so UUID/ServiceName do not oscillate on every mDNS refresh.
	preferNew := isPreferredMoonrakerService(rec.ServiceName, ev.ServiceName)
	if preferNew || rec.ServiceName == "" {
		rec.ServiceName = ev.ServiceName
		if finalUUID != "" {
			rec.UUID = finalUUID
		}
		if finalVersion != "" {
			rec.Version = finalVersion
		}
	} else {
		if rec.UUID == "" && finalUUID != "" {
			rec.UUID = finalUUID
		}
		if rec.Version == "" && finalVersion != "" {
			rec.Version = finalVersion
		}
	}
	rec.Hostname = finalHostname
	rec.PrimaryIP = primaryIP
	rec.IPv4Addresses = append([]string(nil), ev.IPv4s...)
	rec.IPv6Addresses = append([]string(nil), ev.IPv6s...)
	rec.Port = port
	rec.HTTPSPort = txtHTTPS
	rec.RoutePrefix = txtRoute
	if probeRes.FirmwareVersion != "" {
		rec.FirmwareVersion = probeRes.FirmwareVersion
	}
	if probeRes.MACAddress != "" {
		rec.MACAddress = probeRes.MACAddress
	}
	if ev.InterfaceName != "" {
		rec.InterfaceName = ev.InterfaceName
	}
	rec.MoonrakerReachable = probeRes.Reachable
	rec.MoonrakerAuthRequired = probeRes.AuthRequired
	rec.MoonrakerError = probeRes.Error
	rec.DiscoveryState = string(device.DiscoveryDiscovered)
	rec.NetworkState = netState
	rec.TTL = ev.TTL
	rec.LastSeen = now
	m.discFails[discID] = 0

	snapshot := *rec
	snapshot.IPv4Addresses = append([]string(nil), rec.IPv4Addresses...)
	snapshot.IPv6Addresses = append([]string(nil), rec.IPv6Addresses...)
	m.mu.Unlock()

	// Reconcile against managed Device Registry.
	m.reconcileWithManaged(ctx, &snapshot, existed, prevCopy)

	m.mu.Lock()
	if cur, ok := m.records[discID]; ok {
		cur.ManagedDeviceID = snapshot.ManagedDeviceID
		cur.IdentityConflict = snapshot.IdentityConflict
		cur.ConflictReason = snapshot.ConflictReason
	}
	m.mu.Unlock()

	if m.store != nil {
		_ = m.store.UpsertDiscoveredDevice(ctx, &snapshot)
	}

	if !existed || recordMeaningfullyChanged(prevCopy, snapshot) {
		if m.hooks.OnDeviceDiscovered != nil && snapshot.ManagedDeviceID == "" {
			m.hooks.OnDeviceDiscovered(snapshot)
		}
		m.emitEvent("device.discovered", snapshot.ManagedDeviceID, snapshot)
	}
}

func isPreferredMoonrakerService(existingName, candidateName string) bool {
	if existingName == "" {
		return true
	}
	existingIsMoonraker := strings.HasPrefix(strings.ToLower(existingName), "moonraker")
	candidateIsMoonraker := strings.HasPrefix(strings.ToLower(candidateName), "moonraker")
	if existingIsMoonraker && !candidateIsMoonraker {
		return false
	}
	return true
}

func (m *MoonrakerManager) reconcileWithManaged(ctx context.Context, rec *storage.DiscoveredDeviceRecord, existed bool, prev storage.DiscoveredDeviceRecord) {
	if m.hooks.ListManagedDevices == nil {
		return
	}
	managed, err := m.hooks.ListManagedDevices(ctx)
	if err != nil {
		return
	}

	var uuidMatches []*device.Device
	var hostMatches []*device.Device
	var macMatches []*device.Device
	var hostNameMatches []*device.Device

	deviceHasMAC := func(d *device.Device, mac string) bool {
		if mac == "" {
			return false
		}
		if d.MACAddress != "" && strings.EqualFold(d.MACAddress, mac) {
			return true
		}
		for _, km := range d.KnownMACs {
			if km != "" && strings.EqualFold(km, mac) {
				return true
			}
		}
		return false
	}

	for _, d := range managed {
		if rec.UUID != "" && d.MoonrakerUUID != "" && d.MoonrakerUUID == rec.UUID {
			uuidMatches = append(uuidMatches, d)
		}
		if containsIP(rec.IPv4Addresses, d.Host) || containsIP(rec.IPv6Addresses, d.Host) || d.Host == rec.PrimaryIP {
			hostMatches = append(hostMatches, d)
		}
		if deviceHasMAC(d, rec.MACAddress) {
			macMatches = append(macMatches, d)
		}
		if rec.Hostname != "" && d.MDNSHostname != "" && strings.EqualFold(rec.Hostname, d.MDNSHostname) {
			hostNameMatches = append(hostNameMatches, d)
		}
	}

	// 1. Hardware MAC address uniquely identifies a physical printer even across cloned-image UUIDs.
	if len(macMatches) > 1 {
		rec.ManagedDeviceID = ""
		rec.IdentityConflict = true
		rec.ConflictReason = fmt.Sprintf("发现 %d 条已管理设备记录共享相同 MAC (%s)，请人工核实重复记录", len(macMatches), rec.MACAddress)
		m.notifyConflict(rec, macMatches[0].ID, prev)
		return
	}
	if len(macMatches) == 1 {
		target := macMatches[0]
		if target.Host == rec.PrimaryIP || containsIP(rec.IPv4Addresses, target.Host) || containsIP(rec.IPv6Addresses, target.Host) {
			rec.ManagedDeviceID = target.ID
			rec.IdentityConflict = false
			rec.ConflictReason = ""
			if m.hooks.OnManagedMetadataSync != nil {
				m.hooks.OnManagedMetadataSync(target.ID, *rec)
			}
			return
		}
		if m.hooks.IsHostReachable(ctx, target.Host, target.SSHPort) {
			rec.IdentityConflict = true
			rec.ConflictReason = fmt.Sprintf("发现同 MAC 设备 %s，但原地址 %s 仍在线", rec.PrimaryIP, target.Host)
			m.notifyConflict(rec, target.ID, prev)
			return
		}
		m.migrateManagedAddress(ctx, rec, target, prev)
		return
	}

	// 2. Exact Host IP match (verify hardware MAC and UUID have not changed on this IP).
	if len(hostMatches) > 1 {
		rec.ManagedDeviceID = ""
		rec.IdentityConflict = true
		rec.ConflictReason = fmt.Sprintf("发现 %d 条已管理设备记录使用相同 IP (%s)，请人工核实重复记录", len(hostMatches), rec.PrimaryIP)
		m.notifyConflict(rec, hostMatches[0].ID, prev)
		return
	}
	if len(hostMatches) == 1 {
		hostMatch := hostMatches[0]
		if rec.MACAddress != "" && hostMatch.MACAddress != "" && !deviceHasMAC(hostMatch, rec.MACAddress) {
			rec.IdentityConflict = true
			rec.ConflictReason = fmt.Sprintf("IP %s 当前绑定设备 %s (MAC=%s) 与探测 MAC=%s 不一致", rec.PrimaryIP, hostMatch.Name, hostMatch.MACAddress, rec.MACAddress)
			m.notifyConflict(rec, hostMatch.ID, prev)
			return
		}
		// Co-located companion services (e.g. Harbormaster) share the host IP with a different service UUID;
		// only treat a UUID mismatch as a conflict when neither hardware MAC nor companion service explains it.
		isCompanion := !strings.HasPrefix(strings.ToLower(rec.ServiceName), "moonraker") && strings.Contains(strings.ToLower(rec.ServiceName), "harbormaster")
		if rec.UUID != "" && hostMatch.MoonrakerUUID != "" && hostMatch.MoonrakerUUID != rec.UUID && !isCompanion && !deviceHasMAC(hostMatch, rec.MACAddress) {
			rec.IdentityConflict = true
			rec.ConflictReason = fmt.Sprintf("IP %s 当前绑定设备 %s (UUID=%s) 与广播 UUID=%s 不一致", rec.PrimaryIP, hostMatch.Name, hostMatch.MoonrakerUUID, rec.UUID)
			m.notifyConflict(rec, hostMatch.ID, prev)
			return
		}
		rec.ManagedDeviceID = hostMatch.ID
		rec.IdentityConflict = false
		rec.ConflictReason = ""
		if m.hooks.OnManagedMetadataSync != nil {
			m.hooks.OnManagedMetadataSync(hostMatch.ID, *rec)
		}
		return
	}

	// 3. UUID match(es) without IP/MAC match -> check if cloned system image or legitimate DHCP move.
	if len(uuidMatches) >= 1 {
		// If rec has a hardware MAC and a managed match lacks a cached MAC yet, probe once on live host
		// so a cold-start mDNS burst from a cloned peer does not poison a healthy managed device.
		for _, target := range uuidMatches {
			if rec.MACAddress != "" && target.MACAddress == "" && m.hooks.ProbeMoonraker != nil && m.hooks.IsHostReachable(ctx, target.Host, maxPort(target.MoonrakerPort, 7125)) {
				probeTarget := m.hooks.ProbeMoonraker(ctx, target.Host, maxPort(target.MoonrakerPort, 7125), target.MoonrakerHTTPSPort, target.MoonrakerRoutePrefix, 2*time.Second)
				if probeTarget.MACAddress != "" {
					target.MACAddress = probeTarget.MACAddress
				}
			}
		}

		// Check if every UUID match has a proven-different hardware MAC -> cloned OS image peer.
		if rec.MACAddress != "" {
			allDistinctMAC := true
			for _, d := range uuidMatches {
				if d.MACAddress == "" || strings.EqualFold(d.MACAddress, rec.MACAddress) {
					allDistinctMAC = false
					break
				}
			}
			if allDistinctMAC {
				// Distinct hardware MAC proves this is an independent cloned-image printer;
				// keep it unmanaged so it can be added independently without flagging a conflict.
				rec.ManagedDeviceID = ""
				rec.IdentityConflict = false
				rec.ConflictReason = ""
				return
			}
		}

		if len(uuidMatches) > 1 {
			rec.IdentityConflict = true
			rec.ConflictReason = fmt.Sprintf("检测到多个已管理设备使用相同 Moonraker UUID (%s)，可能为克隆系统镜像，请人工核对后再合并", rec.UUID)
			m.notifyConflict(rec, uuidMatches[0].ID, prev)
			return
		}

		target := uuidMatches[0]
		if m.hooks.IsHostReachable(ctx, target.Host, target.SSHPort) {
			rec.IdentityConflict = true
			rec.ConflictReason = fmt.Sprintf("发现同 UUID (%s) 新地址 %s，但原地址 %s 仍在线，疑似多台设备重复 UUID", rec.UUID, rec.PrimaryIP, target.Host)
			m.notifyConflict(rec, target.ID, prev)
			return
		}
		m.migrateManagedAddress(ctx, rec, target, prev)
		return
	}

	// 4. Hostname fallback ONLY when UUID and MAC are both absent.
	if rec.UUID == "" && rec.MACAddress == "" && len(hostNameMatches) == 1 {
		target := hostNameMatches[0]
		if m.hooks.IsHostReachable(ctx, target.Host, target.SSHPort) {
			rec.IdentityConflict = true
			rec.ConflictReason = fmt.Sprintf("发现同名设备 %s，但原地址 %s 仍在线", rec.PrimaryIP, target.Host)
			m.notifyConflict(rec, target.ID, prev)
			return
		}
		m.migrateManagedAddress(ctx, rec, target, prev)
		return
	}

	// New unmanaged discovered printer.
	rec.ManagedDeviceID = ""
	rec.IdentityConflict = false
	rec.ConflictReason = ""
}

func (m *MoonrakerManager) migrateManagedAddress(ctx context.Context, rec *storage.DiscoveredDeviceRecord, target *device.Device, prev storage.DiscoveredDeviceRecord) {
	oldHost := target.Host
	if m.hooks.OnAddressChanged != nil {
		if err := m.hooks.OnAddressChanged(target.ID, oldHost, rec.PrimaryIP, *rec); err != nil {
			rec.IdentityConflict = true
			rec.ConflictReason = fmt.Sprintf("新地址 %s 身份校验失败 (%v)，已拒绝自动继承原设备 %s 的信任关系", rec.PrimaryIP, err, target.Name)
			m.notifyConflict(rec, target.ID, prev)
			return
		}
	}
	rec.ManagedDeviceID = target.ID
	rec.IdentityConflict = false
	rec.ConflictReason = ""
	m.clearSupersededManagedLinks(ctx, target.ID, rec.DiscoveryID)
	m.emitEvent("device.address_changed", target.ID, map[string]any{
		"device_id": target.ID,
		"old_host":  oldHost,
		"new_host":  rec.PrimaryIP,
		"uuid":      rec.UUID,
	})
}

func (m *MoonrakerManager) clearSupersededManagedLinks(ctx context.Context, deviceID, activeDiscoveryID string) {
	if deviceID == "" {
		return
	}
	m.mu.Lock()
	var cleared []*storage.DiscoveredDeviceRecord
	for id, r := range m.records {
		if id != activeDiscoveryID && r.ManagedDeviceID == deviceID {
			r.ManagedDeviceID = ""
			r.IdentityConflict = false
			r.ConflictReason = ""
			cp := *r
			cp.IPv4Addresses = append([]string(nil), r.IPv4Addresses...)
			cp.IPv6Addresses = append([]string(nil), r.IPv6Addresses...)
			cleared = append(cleared, &cp)
		}
	}
	m.mu.Unlock()
	if m.store != nil {
		for _, cp := range cleared {
			_ = m.store.UpsertDiscoveredDevice(ctx, cp)
		}
	}
}

func maxPort(p, fallback int) int {
	if p > 0 {
		return p
	}
	return fallback
}

func (m *MoonrakerManager) notifyConflict(rec *storage.DiscoveredDeviceRecord, matchedID string, prev storage.DiscoveredDeviceRecord) {
	if !prev.IdentityConflict || prev.ConflictReason != rec.ConflictReason {
		if m.hooks.OnIdentityConflict != nil {
			m.hooks.OnIdentityConflict(*rec, matchedID, rec.ConflictReason)
		}
		m.emitEvent("device.identity_conflict", matchedID, map[string]any{
			"discovery_id": rec.DiscoveryID,
			"device_id":    matchedID,
			"primary_ip":   rec.PrimaryIP,
			"uuid":         rec.UUID,
			"reason":       rec.ConflictReason,
		})
	}
}

// RunHealthChecksOnce executes one bounded pass of health & TTL staleness checks
// (exported for deterministic unit/integration testing).
func (m *MoonrakerManager) RunHealthChecksOnce(ctx context.Context) {
	m.runHealthChecks(ctx)
}

func (m *MoonrakerManager) runHealthChecks(ctx context.Context) {
	cfg := m.GetConfig()
	now := time.Now().UTC()

	// 1. Mark stale mDNS entries based on TTL / query interval.
	m.mu.Lock()
	var discList []*storage.DiscoveredDeviceRecord
	var staleUpserts []*storage.DiscoveredDeviceRecord
	var staleDeviceIDs []string
	for _, r := range m.records {
		staleAfter := time.Duration(r.TTL) * time.Second
		if staleAfter < time.Duration(cfg.QueryIntervalSec*3)*time.Second {
			staleAfter = time.Duration(cfg.QueryIntervalSec*3) * time.Second
		}
		if r.DiscoveryState == string(device.DiscoveryDiscovered) && now.Sub(r.LastSeen) > staleAfter {
			r.DiscoveryState = string(device.DiscoveryStale)
			if m.store != nil {
				cp := *r
				cp.IPv4Addresses = append([]string(nil), r.IPv4Addresses...)
				cp.IPv6Addresses = append([]string(nil), r.IPv6Addresses...)
				staleUpserts = append(staleUpserts, &cp)
			}
			if r.ManagedDeviceID != "" {
				staleDeviceIDs = append(staleDeviceIDs, r.ManagedDeviceID)
			}
		}
		cp := *r
		discList = append(discList, &cp)
	}
	m.mu.Unlock()

	for _, cp := range staleUpserts {
		_ = m.store.UpsertDiscoveredDevice(ctx, cp)
	}
	if m.hooks.OnDiscoveryStateChange != nil {
		for _, devID := range staleDeviceIDs {
			m.hooks.OnDiscoveryStateChange(devID, device.DiscoveryStale)
		}
	}

	sem := make(chan struct{}, cfg.MaxConcurrentHealthChecks)
	var wg sync.WaitGroup

	// 2. Probe discovered unmanaged entries.
	for _, r := range discList {
		if r.ManagedDeviceID != "" || r.PrimaryIP == "" {
			continue
		}
		wg.Add(1)
		go func(rec *storage.DiscoveredDeviceRecord) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			probe := m.hooks.ProbeMoonraker(ctx, rec.PrimaryIP, rec.Port, rec.HTTPSPort, rec.RoutePrefix, time.Duration(cfg.HTTPProbeTimeoutSec)*time.Second)
			alive := probe.Reachable || m.hooks.IsHostReachable(ctx, rec.PrimaryIP, rec.Port)

			m.mu.Lock()
			cur, ok := m.records[rec.DiscoveryID]
			if !ok {
				m.mu.Unlock()
				return
			}
			prevNet := cur.NetworkState
			if alive {
				m.discFails[rec.DiscoveryID] = 0
				cur.NetworkState = string(device.ReachabilityOnline)
				cur.MoonrakerReachable = probe.Reachable
				cur.MoonrakerAuthRequired = probe.AuthRequired
				if probe.Version != "" {
					cur.Version = probe.Version
				}
			} else {
				m.discFails[rec.DiscoveryID]++
				if m.discFails[rec.DiscoveryID] >= cfg.FailureThreshold {
					cur.NetworkState = string(device.ReachabilityOffline)
					cur.MoonrakerReachable = false
				}
			}
			changed := cur.NetworkState != prevNet
			snap := *cur
			m.mu.Unlock()

			if changed && m.store != nil {
				_ = m.store.UpsertDiscoveredDevice(ctx, &snap)
			}
		}(r)
	}

	// 3. Probe all managed devices (combining Moonraker HTTP if known + SSH TCP port).
	if m.hooks.ListManagedDevices != nil {
		if devs, err := m.hooks.ListManagedDevices(ctx); err == nil {
			for _, dev := range devs {
				wg.Add(1)
				go func(d *device.Device) {
					defer wg.Done()
					select {
					case sem <- struct{}{}:
						defer func() { <-sem }()
					case <-ctx.Done():
						return
					}
					alive := m.hooks.IsHostReachable(ctx, d.Host, d.SSHPort)
					if !alive && d.MoonrakerPort > 0 {
						p := m.hooks.ProbeMoonraker(ctx, d.Host, d.MoonrakerPort, d.MoonrakerHTTPSPort, d.MoonrakerRoutePrefix, time.Duration(cfg.HTTPProbeTimeoutSec)*time.Second)
						alive = p.Reachable
					}

					m.mu.Lock()
					wasOnline, seenBefore := m.managedOnline[d.ID]
					if alive {
						m.managedFails[d.ID] = 0
						m.managedOnline[d.ID] = true
					} else {
						m.managedFails[d.ID]++
						if m.managedFails[d.ID] >= cfg.FailureThreshold {
							m.managedOnline[d.ID] = false
						}
					}
					nowOnline := m.managedOnline[d.ID]
					m.mu.Unlock()

					if alive && (!seenBefore || !wasOnline) {
						if m.hooks.OnDeviceOnline != nil {
							m.hooks.OnDeviceOnline(d.ID)
						}
						m.emitEvent("device.online", d.ID, map[string]any{"device_id": d.ID, "host": d.Host})
					} else if !alive && (!seenBefore || wasOnline) && !nowOnline {
						if m.hooks.OnDeviceOffline != nil {
							m.hooks.OnDeviceOffline(d.ID)
						}
						m.emitEvent("device.offline", d.ID, map[string]any{"device_id": d.ID, "host": d.Host})
					}
				}(dev)
			}
		}
	}

	wg.Wait()
}

// ReconcileDeviceRemoved clears managed_device_id links when a managed device is deleted.
func (m *MoonrakerManager) ReconcileDeviceRemoved(ctx context.Context, deviceID string) {
	m.mu.Lock()
	var updated []*storage.DiscoveredDeviceRecord
	for _, r := range m.records {
		if r.ManagedDeviceID == deviceID {
			r.ManagedDeviceID = ""
			r.IdentityConflict = false
			r.ConflictReason = ""
			cp := *r
			updated = append(updated, &cp)
		}
	}
	delete(m.managedFails, deviceID)
	delete(m.managedOnline, deviceID)
	m.mu.Unlock()

	if m.store != nil {
		for _, cp := range updated {
			_ = m.store.UpsertDiscoveredDevice(ctx, cp)
		}
	}
}

func (m *MoonrakerManager) emitEvent(evType, deviceID string, payload any) {
	if m.hooks.OnEvent != nil {
		m.hooks.OnEvent(evType, deviceID, payload)
	}
}

func defaultTCPReachable(ctx context.Context, host string, port int) bool {
	if host == "" || port <= 0 || port > 65535 {
		return false
	}
	if err := security.ValidateHost(host); err != nil {
		return false
	}
	d := &net.Dialer{Timeout: 2 * time.Second}
	c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func selectPreferredIP(v4s, v6s []string) string {
	for _, ip := range v4s {
		if parsed := net.ParseIP(ip); parsed != nil && !parsed.IsLinkLocalUnicast() {
			return ip
		}
	}
	if len(v4s) > 0 {
		return v4s[0]
	}
	for _, ip := range v6s {
		if parsed := net.ParseIP(ip); parsed != nil && !parsed.IsLinkLocalUnicast() {
			return ip
		}
	}
	if len(v6s) > 0 {
		return v6s[0]
	}
	return ""
}

func containsIP(list []string, target string) bool {
	for _, ip := range list {
		if ip == target {
			return true
		}
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func recordMeaningfullyChanged(a, b storage.DiscoveredDeviceRecord) bool {
	return a.PrimaryIP != b.PrimaryIP ||
		a.Port != b.Port ||
		a.UUID != b.UUID ||
		a.Hostname != b.Hostname ||
		a.Version != b.Version ||
		a.FirmwareVersion != b.FirmwareVersion ||
		a.NetworkState != b.NetworkState ||
		a.DiscoveryState != b.DiscoveryState ||
		a.ManagedDeviceID != b.ManagedDeviceID ||
		a.IdentityConflict != b.IdentityConflict ||
		a.ConflictReason != b.ConflictReason
}
