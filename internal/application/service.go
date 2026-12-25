package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh/knownhosts"

	"printer-console/internal/audit"
	"printer-console/internal/config"
	"printer-console/internal/control"
	"printer-console/internal/device"
	"printer-console/internal/discovery"
	"printer-console/internal/firmware"
	"printer-console/internal/monitor"
	"printer-console/internal/proxy"
	"printer-console/internal/rfb"
	"printer-console/internal/security"
	sshpkg "printer-console/internal/ssh"
	"printer-console/internal/storage"
	vncpkg "printer-console/internal/vnc"
)

// DeviceView combines persisted device configuration with its live multi-layer status.
type DeviceView struct {
	Device device.Device       `json:"device"`
	Status device.DeviceStatus `json:"status"`
}

// ConflictDeviceSummary describes an existing managed device involved in a duplication or identity conflict.
type ConflictDeviceSummary struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Host          string   `json:"host"`
	SSHPort       int      `json:"ssh_port"`
	MACAddress    string   `json:"mac_address,omitempty"`
	MoonrakerUUID string   `json:"moonraker_uuid,omitempty"`
	KnownIPs      []string `json:"known_ips,omitempty"`
	MatchFields   []string `json:"match_fields"`
}

// DeviceConflictError is returned when creating or authorizing a device would duplicate or collide with existing records.
type DeviceConflictError struct {
	ConflictType    string                  `json:"conflict_type"`
	ConflictReason  string                  `json:"conflict_reason"`
	ExistingDevices []ConflictDeviceSummary `json:"existing_devices"`
}

func (e *DeviceConflictError) Error() string {
	if e.ConflictReason != "" {
		return e.ConflictReason
	}
	return "device conflict detected"
}

// Service is the unified application layer shared by the HTTP/WebSocket API and MCP Server.
// 应用服务层：统一承载设备管理、SSH/VNC 生命周期、控制权协调、服务端截图与输入，
// 保证 Web 与 MCP 行为和权限完全一致。
type Service struct {
	Firmware  *firmware.Manager
	cfg       config.Config
	store     *storage.Store
	secrets   *security.SecretStore
	ssh       *sshpkg.Manager
	vnc       *vncpkg.LifecycleManager
	rfb       *rfb.Manager
	control   *control.Manager
	monitor   *monitor.Hub
	discovery *discovery.Manager
	moonraker *discovery.MoonrakerManager
	audit     *audit.Logger
	log       *slog.Logger

	rootCtx    context.Context
	rootCancel context.CancelFunc

	wsMu       sync.Mutex
	wsSessions map[*proxy.ActiveSession]context.CancelFunc // active websocket connection -> cancel

	devMu          sync.Mutex
	devCancels     map[string]context.CancelFunc // deviceID -> background reconnect/connect cancel
	createMu       sync.Mutex
	installMu      sync.Mutex
	installActive  map[string]bool
	autoConnectMu  sync.Mutex
	autoConnecting map[string]bool
	autoConnectSem chan struct{}

	mcpMu      sync.RWMutex
	mcpToken   string
	mcpRevoked bool

	cameraCacheMu sync.RWMutex
	cameraCache   map[string]cachedDeviceWebcams
}

func NewService(
	cfg config.Config,
	store *storage.Store,
	secrets *security.SecretStore,
	log *slog.Logger,
) *Service {
	if log == nil {
		log = slog.Default()
	}
	auditLogger := audit.NewLogger(store, log, cfg.AuditMaxRows, cfg.AuditRetentionDays)
	hub := monitor.NewHub()
	sshMgr := sshpkg.NewManager(store, secrets)
	vncMgr := vncpkg.NewLifecycleManager(sshMgr)

	rootCtx, rootCancel := context.WithCancel(context.Background())
	mcpRevoked := false
	mcpToken := cfg.MCPToken
	if store != nil {
		if v, ok, _ := store.GetSetting(context.Background(), "mcp_token_revoked"); ok && v == "true" && mcpToken == "" {
			mcpRevoked = true
		}
	}
	s := &Service{
		cfg:            cfg,
		store:          store,
		secrets:        secrets,
		ssh:            sshMgr,
		vnc:            vncMgr,
		monitor:        hub,
		audit:          auditLogger,
		log:            log,
		mcpToken:       mcpToken,
		mcpRevoked:     mcpRevoked,
		rootCtx:        rootCtx,
		rootCancel:     rootCancel,
		wsSessions:     make(map[*proxy.ActiveSession]context.CancelFunc),
		devCancels:     make(map[string]context.CancelFunc),
		installActive:  make(map[string]bool),
		autoConnecting: make(map[string]bool),
		autoConnectSem: make(chan struct{}, 4),
		cameraCache:    make(map[string]cachedDeviceWebcams),
	}

	s.control = control.NewManager(cfg.LeaseTTL, auditLogger, func(deviceID string) {
		s.syncControlStatus(deviceID)
	})
	s.control.RegisterRevokeHook("ws-release-inputs", func(lease control.Lease, _ string) {
		if lease.OwnerType != control.OwnerWeb {
			return
		}
		s.wsMu.Lock()
		var matches []*proxy.ActiveSession
		for sess := range s.wsSessions {
			if sess.DeviceID == lease.DeviceID && sess.SessionID == lease.OwnerSessionID {
				matches = append(matches, sess)
			}
		}
		s.wsMu.Unlock()
		for _, sess := range matches {
			sess.ReleaseHeldInputs()
		}
	})

	s.rfb = rfb.NewManager(func(ctx context.Context, deviceID string) (net.Conn, string, error) {
		dev, err := s.store.GetDevice(ctx, deviceID)
		if err != nil {
			return nil, "", err
		}
		if _, err := s.ensureVNCReadyLocked(ctx, dev); err != nil {
			return nil, "", err
		}
		addr := fmt.Sprintf("127.0.0.1:%d", dev.VNCPort)
		c, err := s.ssh.DialTCP(ctx, dev, addr)
		if err != nil {
			return nil, "", err
		}
		return c, "", nil
	}, cfg.RFBIdleTimeout)

	s.discovery = discovery.NewManager(func(t discovery.ScanTask) {
		hub.Broadcast(monitor.Event{
			Type:    "discovery.progress",
			Payload: t,
		})
	})

	s.moonraker = discovery.NewMoonrakerManager(store, discovery.RegistryHooks{
		ListManagedDevices: store.ListDevices,
		OnEvent: func(evType, deviceID string, payload any) {
			hub.Broadcast(monitor.Event{
				Type:     evType,
				DeviceID: deviceID,
				Payload:  payload,
			})
		},
		OnIdentityConflict: func(rec storage.DiscoveredDeviceRecord, matchedID, reason string) {
			if matchedID != "" {
				hub.UpdateStatus(matchedID, func(st *device.DeviceStatus) {
					st.IdentityConflict = true
					st.ConflictReason = reason
				})
			}
			s.audit.Record(context.Background(), storage.AuditRecord{
				ActorType:     "system",
				ClientID:      "moonraker-discovery",
				DeviceID:      matchedID,
				Action:        "discovery.identity_conflict",
				ParamsSummary: fmt.Sprintf("ip=%s uuid=%s", rec.PrimaryIP, rec.UUID),
				Result:        "denied",
				ErrorMsg:      reason,
			})
		},
		OnAddressChanged: func(devID, oldHost, newHost string, rec storage.DiscoveredDeviceRecord) error {
			return s.handleDiscoveredAddressChange(rootCtx, devID, oldHost, newHost, rec)
		},
		OnManagedMetadataSync: func(devID string, rec storage.DiscoveredDeviceRecord) {
			s.syncDiscoveredMetadata(rootCtx, devID, rec)
		},
		OnDeviceOnline: func(devID string) {
			s.handleDeviceOnline(rootCtx, devID)
		},
		OnDeviceOffline: func(devID string) {
			s.handleDeviceOffline(devID)
		},
		OnDiscoveryStateChange: func(devID string, state device.DiscoveryState) {
			hub.UpdateStatus(devID, func(st *device.DeviceStatus) {
				st.DiscoveryState = state
			})
		},
	}, log)

	if maxVNC := s.moonraker.GetConfig().MaxConcurrentAutoVNC; maxVNC > 0 {
		s.autoConnectSem = make(chan struct{}, maxVNC)
	}

	// Seed initial status entries for all persisted devices.
	if devs, err := store.ListDevices(context.Background()); err == nil {
		for _, d := range devs {
			hub.UpdateStatus(d.ID, func(st *device.DeviceStatus) {
				st.ControlMode = device.ControlReadOnly
				st.MoonrakerVersion = d.MoonrakerVersion
				st.FirmwareVersion = d.FirmwareVersion
			})
		}
	}

	s.Firmware = firmware.New(rootCtx, cfg.DataDir, store, secrets, hub, auditLogger, sshMgr, func(id string) { s.RevokeControl(id, "firmware", "固件升级") })
	s.Firmware.Recover()
	s.moonraker.Start(rootCtx)
	go s.runPrintJobPoller(rootCtx)
	return s
}

func printJobEqual(a, b *device.PrintJobStatus) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Available == b.Available &&
		a.State == b.State &&
		a.Filename == b.Filename &&
		int(a.Progress*100) == int(b.Progress*100) &&
		a.Error == b.Error
}

func (s *Service) runPrintJobPoller(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	var tick int
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.pollPrintJobsOnce(ctx, tick)
			tick++
		}
	}
}

func (s *Service) pollPrintJobsOnce(ctx context.Context, tick int) {
	devs, err := s.store.ListDevices(ctx)
	if err != nil || len(devs) == 0 {
		return
	}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, dev := range devs {
		if ctx.Err() != nil {
			break
		}
		if dev.MoonrakerPort <= 0 && dev.MoonrakerHTTPSPort <= 0 {
			continue
		}
		cur := s.monitor.GetStatus(dev.ID)
		if cur.Reachability == device.ReachabilityOffline {
			continue
		}
		d := dev
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			baseURL := moonrakerBaseURL(d)
			job := discovery.FetchMoonrakerPrintJob(ctx, baseURL)
			if ctx.Err() != nil {
				return
			}
			prev := s.monitor.GetStatus(d.ID).PrintJob
			if !printJobEqual(prev, job) {
				s.monitor.UpdateStatus(d.ID, func(st *device.DeviceStatus) {
					st.PrintJob = job
				})
			}
			if d.FirmwareVersion == "" || tick%6 == 0 {
				if fwVer := discovery.FetchMoonrakerFirmwareVersion(ctx, baseURL); fwVer != "" && fwVer != d.FirmwareVersion && ctx.Err() == nil {
					if latest, err := s.store.GetDevice(ctx, d.ID); err == nil && latest.FirmwareVersion != fwVer {
						latest.FirmwareVersion = fwVer
						_ = s.store.UpdateDevice(ctx, latest)
					}
					s.monitor.UpdateStatus(d.ID, func(st *device.DeviceStatus) {
						st.FirmwareVersion = fwVer
					})
				}
			}
		}()
	}
	wg.Wait()
}

func (s *Service) Close() {
	s.rootCancel()
	if s.Firmware != nil {
		s.Firmware.Wait()
	}
	s.moonraker.Close()
	s.discovery.Close()
	s.control.Close()
	s.rfb.Close()

	s.wsMu.Lock()
	for _, cancel := range s.wsSessions {
		cancel()
	}
	s.wsMu.Unlock()

	s.devMu.Lock()
	for _, cancel := range s.devCancels {
		cancel()
	}
	s.devMu.Unlock()

	s.ssh.CloseAll()
}

func (s *Service) Context() context.Context {
	if s.rootCtx != nil {
		return s.rootCtx
	}
	return context.Background()
}

func (s *Service) MonitorHub() *monitor.Hub  { return s.monitor }
func (s *Service) Control() *control.Manager { return s.control }
func (s *Service) Store() *storage.Store     { return s.store }

func (s *Service) syncControlStatus(deviceID string) {
	lease := s.control.GetLease(deviceID)
	s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
		if lease == nil {
			st.ControlMode = device.ControlReadOnly
			st.ControlLease = nil
			return
		}
		st.ControlLease = lease.Summary()
		if lease.OwnerType == control.OwnerMCP {
			st.ControlMode = device.ControlAIControl
		} else {
			st.ControlMode = device.ControlWebControl
		}
	})
}

func (s *Service) ListDevices(ctx context.Context) ([]DeviceView, error) {
	devs, err := s.store.ListDevices(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]DeviceView, 0, len(devs))
	for _, d := range devs {
		st := s.monitor.GetStatus(d.ID)
		out = append(out, DeviceView{Device: *d, Status: st})
	}
	return out, nil
}

func (s *Service) GetDevice(ctx context.Context, id string) (*DeviceView, error) {
	d, err := s.store.GetDevice(ctx, id)
	if err != nil {
		return nil, err
	}
	st := s.monitor.GetStatus(d.ID)
	return &DeviceView{Device: *d, Status: st}, nil
}

func appendUniqueString(slice []string, val string) ([]string, bool) {
	val = strings.TrimSpace(val)
	if val == "" {
		return slice, false
	}
	for _, item := range slice {
		if strings.EqualFold(item, val) {
			return slice, false
		}
	}
	return append(slice, val), true
}

func hasMACInDevice(d *device.Device, mac string) bool {
	if mac == "" {
		return false
	}
	if d.MACAddress != "" && strings.EqualFold(d.MACAddress, mac) {
		return true
	}
	for _, m := range d.KnownMACs {
		if m != "" && strings.EqualFold(m, mac) {
			return true
		}
	}
	return false
}

func (s *Service) detectDeviceConflicts(ctx context.Context, in device.DeviceInput) (*DeviceConflictError, error) {
	existing, err := s.store.ListDevices(ctx)
	if err != nil {
		return nil, err
	}
	var matches []ConflictDeviceSummary
	for _, d := range existing {
		var fields []string
		if d.Host == in.Host && d.SSHPort == in.SSHPort {
			fields = append(fields, "host_port")
		}
		if in.MACAddress != "" && hasMACInDevice(d, in.MACAddress) {
			fields = append(fields, "mac_address")
		}
		if in.MoonrakerUUID != "" && d.MoonrakerUUID != "" && d.MoonrakerUUID == in.MoonrakerUUID {
			// Cloned-image fleet devices share UUID across physically distinct MACs.
			distinctPhysical := in.MACAddress != "" && d.MACAddress != "" && !hasMACInDevice(d, in.MACAddress)
			if !distinctPhysical {
				fields = append(fields, "moonraker_uuid")
			}
		}
		if len(fields) > 0 {
			matches = append(matches, ConflictDeviceSummary{
				ID:            d.ID,
				Name:          d.Name,
				Host:          d.Host,
				SSHPort:       d.SSHPort,
				MACAddress:    d.MACAddress,
				MoonrakerUUID: d.MoonrakerUUID,
				KnownIPs:      append([]string(nil), d.KnownIPs...),
				MatchFields:   fields,
			})
		}
	}
	if len(matches) == 0 {
		return nil, nil
	}
	first := matches[0]
	reason := fmt.Sprintf("检测到与已有设备“%s”(%s:%d) 存在标识/地址重合（%s）", first.Name, first.Host, first.SSHPort, strings.Join(first.MatchFields, ", "))
	return &DeviceConflictError{
		ConflictType:    "duplicate_device",
		ConflictReason:  reason,
		ExistingDevices: matches,
	}, nil
}

func (s *Service) CreateDevice(ctx context.Context, in device.DeviceInput) (*DeviceView, error) {
	s.createMu.Lock()
	defer s.createMu.Unlock()
	return s.createDeviceLocked(ctx, in)
}

func (s *Service) createDeviceLocked(ctx context.Context, in device.DeviceInput) (*DeviceView, error) {
	defaults := s.GetDefaultCredentials(ctx)
	inheritedUser := false
	if in.SSHPort <= 0 && defaults.SSHPort > 0 {
		in.SSHPort = defaults.SSHPort
	}
	if strings.TrimSpace(in.SSHUser) == "" && defaults.SSHUser != "" {
		in.SSHUser = defaults.SSHUser
		inheritedUser = true
	}
	if in.AuthType == "" && defaults.AuthType != "" {
		in.AuthType = defaults.AuthType
	}
	if strings.TrimSpace(in.SSHKeyPath) == "" && in.AuthType == device.AuthKey && defaults.AuthType == device.AuthKey && defaults.SSHKeyPath != "" {
		in.SSHKeyPath = defaults.SSHKeyPath
	}
	if in.VNCPort <= 0 && defaults.VNCPort > 0 {
		in.VNCPort = defaults.VNCPort
	}
	if strings.TrimSpace(in.X11Display) == "" && defaults.X11Display != "" {
		in.X11Display = defaults.X11Display
	}
	if strings.TrimSpace(in.XauthorityPath) == "" && defaults.XauthorityPath != "" && (inheritedUser || strings.TrimSpace(in.SSHUser) == defaults.SSHUser) {
		in.XauthorityPath = defaults.XauthorityPath
	}
	if err := in.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	if !in.AllowDuplicate {
		if conflictErr, err := s.detectDeviceConflicts(ctx, in); err != nil {
			return nil, err
		} else if conflictErr != nil {
			return nil, conflictErr
		}
	}
	id := "dev-" + uuid.NewString()[:8]
	useNoXDamage := false
	if in.UseNoXDamage != nil {
		useNoXDamage = *in.UseNoXDamage
	}
	autoConnect := true
	if in.AutoConnect != nil {
		autoConnect = *in.AutoConnect
	}
	discSource := in.DiscoverySource
	if discSource == "" {
		discSource = "manual"
	}
	var knownMACs []string
	if in.MACAddress != "" {
		knownMACs = []string{strings.ToLower(strings.TrimSpace(in.MACAddress))}
	}
	dev := &device.Device{
		ID:                   id,
		Name:                 in.Name,
		Host:                 in.Host,
		SSHPort:              in.SSHPort,
		SSHUser:              in.SSHUser,
		AuthType:             in.AuthType,
		SSHKeyPath:           in.SSHKeyPath,
		VNCPort:              in.VNCPort,
		X11Display:           in.X11Display,
		XauthorityPath:       in.XauthorityPath,
		UseNoXDamage:         useNoXDamage,
		GroupName:            in.GroupName,
		Notes:                in.Notes,
		SortOrder:            in.SortOrder,
		AIMode:               in.AIMode,
		MoonrakerUUID:        in.MoonrakerUUID,
		MoonrakerPort:        in.MoonrakerPort,
		MoonrakerHTTPSPort:   in.MoonrakerHTTPSPort,
		MoonrakerRoutePrefix: in.MoonrakerRoutePrefix,
		MoonrakerVersion:     in.MoonrakerVersion,
		FirmwareVersion:      in.FirmwareVersion,
		MDNSServiceName:      in.MDNSServiceName,
		MDNSHostname:         in.MDNSHostname,
		MACAddress:           strings.ToLower(strings.TrimSpace(in.MACAddress)),
		KnownIPs:             []string{in.Host},
		KnownMACs:            knownMACs,
		HardwareSN:           in.HardwareSN,
		AutoConnect:          autoConnect,
		DiscoverySource:      discSource,
	}
	if in.Password != "" && s.secrets != nil {
		ref := "cred:" + id
		if err := s.secrets.Set(ref, in.Password); err != nil {
			return nil, fmt.Errorf("store credential: %w", err)
		}
		dev.CredentialRef = ref
		dev.HasCredential = true
	}
	if err := s.store.CreateDevice(ctx, dev); err != nil {
		return nil, err
	}
	st := s.monitor.UpdateStatus(dev.ID, func(st *device.DeviceStatus) {
		st.ControlMode = device.ControlReadOnly
	})
	return &DeviceView{Device: *dev, Status: st}, nil
}

func (s *Service) UpdateDevice(ctx context.Context, id string, in device.DeviceInput) (*DeviceView, error) {
	if s.Firmware.Busy(id) {
		return nil, errors.New("固件任务尚未完成")
	}
	existing, err := s.store.GetDevice(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := in.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	useNoXDamage := existing.UseNoXDamage
	if in.UseNoXDamage != nil {
		useNoXDamage = *in.UseNoXDamage
	}

	prevAIMode := existing.AIMode
	connChanged := existing.Host != in.Host ||
		existing.SSHPort != in.SSHPort ||
		existing.SSHUser != in.SSHUser ||
		existing.AuthType != in.AuthType ||
		existing.SSHKeyPath != in.SSHKeyPath ||
		existing.VNCPort != in.VNCPort

	existing.Name = in.Name
	existing.Host = in.Host
	existing.SSHPort = in.SSHPort
	existing.SSHUser = in.SSHUser
	existing.AuthType = in.AuthType
	existing.SSHKeyPath = in.SSHKeyPath
	existing.VNCPort = in.VNCPort
	existing.X11Display = in.X11Display
	existing.XauthorityPath = in.XauthorityPath
	existing.UseNoXDamage = useNoXDamage
	existing.GroupName = in.GroupName
	existing.Notes = in.Notes
	existing.SortOrder = in.SortOrder
	existing.AIMode = in.AIMode
	if in.AutoConnect != nil {
		existing.AutoConnect = *in.AutoConnect
	}
	if in.HardwareSN != "" {
		existing.HardwareSN = in.HardwareSN
	}
	if in.MoonrakerPort > 0 {
		existing.MoonrakerPort = in.MoonrakerPort
	}

	if in.ClearCredential && existing.CredentialRef != "" && s.secrets != nil {
		_ = s.secrets.Delete(existing.CredentialRef)
		existing.CredentialRef = ""
		existing.HasCredential = false
	} else if in.Password != "" && s.secrets != nil {
		ref := existing.CredentialRef
		if ref == "" {
			ref = "cred:" + id
		}
		if err := s.secrets.Set(ref, in.Password); err != nil {
			return nil, fmt.Errorf("update credential: %w", err)
		}
		existing.CredentialRef = ref
		existing.HasCredential = true
	}

	if err := s.store.UpdateDevice(ctx, existing); err != nil {
		return nil, err
	}

	// If AI permission was downgraded from INTERACTIVE, immediately revoke any AI lease.
	if prevAIMode == device.AIInteractive && existing.AIMode != device.AIInteractive {
		lease := s.control.GetLease(id)
		if lease != nil && lease.OwnerType == control.OwnerMCP {
			s.control.Revoke(id, "web-admin", "ai_mode downgraded")
		}
	}
	if connChanged || in.Password != "" || in.ClearCredential {
		s.invalidateCameraCache(id)
		s.teardownDeviceConnections(id, "device configuration updated")
	}

	st := s.monitor.GetStatus(id)
	return &DeviceView{Device: *existing, Status: st}, nil
}

func (s *Service) DeleteDevice(ctx context.Context, id string) error {
	if s.Firmware.Busy(id) {
		return errors.New("固件任务尚未完成")
	}
	existing, err := s.store.GetDevice(ctx, id)
	if err != nil {
		return err
	}
	s.invalidateCameraCache(id)
	s.teardownDeviceConnections(id, "device deleted")
	if existing.CredentialRef != "" && s.secrets != nil {
		_ = s.secrets.Delete(existing.CredentialRef)
	}
	if err := s.store.DeleteDevice(ctx, id); err != nil {
		return err
	}
	s.moonraker.ReconcileDeviceRemoved(ctx, id)
	s.monitor.DeleteDevice(id)
	return nil
}

func (s *Service) teardownDeviceConnections(deviceID, reason string) {
	s.devMu.Lock()
	if cancel, ok := s.devCancels[deviceID]; ok {
		cancel()
		delete(s.devCancels, deviceID)
	}
	s.devMu.Unlock()

	s.control.Revoke(deviceID, "system", reason)

	s.wsMu.Lock()
	var toCancel []context.CancelFunc
	for sess, cancel := range s.wsSessions {
		if sess.DeviceID == deviceID && cancel != nil {
			toCancel = append(toCancel, cancel)
		}
	}
	s.wsMu.Unlock()
	for _, c := range toCancel {
		c()
	}

	s.rfb.Disconnect(deviceID)
	s.ssh.CloseDevice(deviceID)

	s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
		st.SSHState = device.SSHDisconnected
		st.VNCState = device.VNCUnknown
		st.StreamState = device.StreamIdle
		st.ActiveWebStreams = 0
		st.HasAISession = false
		st.LastError = ""
		st.HostKeyChallenge = nil
	})
}

func (s *Service) TrustHostKey(ctx context.Context, rec security.KnownHostRecord) error {
	if err := s.store.TrustHost(ctx, rec); err != nil {
		return err
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType:     "web",
		ClientID:      "web-operator",
		DeviceID:      rec.HostPort,
		Action:        "ssh.trust_host_key",
		ParamsSummary: fmt.Sprintf("key_type=%s fp=%s", rec.KeyType, rec.FingerprintSHA256),
		Result:        "ok",
	})
	return nil
}

func (s *Service) ListKnownHosts(ctx context.Context) ([]security.KnownHostRecord, error) {
	return s.store.ListKnownHosts(ctx)
}

func (s *Service) DeleteKnownHost(ctx context.Context, hostPort string) error {
	return s.store.DeleteKnownHost(ctx, hostPort)
}

// TestConnection checks TCP reachability, SSH host key & auth, and remote VNC/X11 state.
func (s *Service) TestConnection(ctx context.Context, deviceID string) (device.DeviceStatus, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return device.DeviceStatus{}, err
	}

	s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
		st.SSHState = device.SSHConnecting
		st.LastError = ""
		st.HostKeyChallenge = nil
	})

	// Quick TCP check to distinguish OFFLINE from SSH auth/key issues.
	addr := net.JoinHostPort(dev.Host, strconv.Itoa(dev.SSHPort))
	tcpConn, tcpErr := (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, "tcp", addr)
	if tcpErr != nil {
		st := s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
			st.Reachability = device.ReachabilityOffline
			st.SSHState = device.SSHDisconnected
			st.VNCState = device.VNCUnknown
			st.LastError = fmt.Sprintf("TCP unreachable (%s): %v", addr, tcpErr)
		})
		return st, tcpErr
	}
	_ = tcpConn.Close()

	if _, err := s.ssh.EnsureConnected(ctx, dev); err != nil {
		st := s.classifySSHError(deviceID, err)
		return st, err
	}
	now := time.Now().UTC()
	_ = s.store.UpdateLastOnline(ctx, deviceID, now)

	info, probeErr := s.vnc.ProbeStatus(ctx, dev)
	st := s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
		st.Reachability = device.ReachabilityOnline
		st.SSHState = device.SSHConnected
		st.HostKeyChallenge = nil
		st.VNCInfo = &info
		if probeErr != nil {
			st.VNCState = device.VNCError
			st.LastError = probeErr.Error()
			return
		}
		if !info.Installed {
			st.VNCState = device.VNCNotInstalled
			st.LastError = "x11vnc 未安装（需要用户明确授权后安装）"
		} else if info.Listening && info.ListenScope == "loopback" && info.RFBHandshake {
			st.VNCState = device.VNCReady
			st.LastError = ""
		} else if info.Listening {
			st.VNCState = device.VNCPortConflict
			st.LastError = fmt.Sprintf("端口 %d 存在占用或非回环监听 (%s)", dev.VNCPort, info.ListenScope)
		} else if !info.X11Ready {
			st.VNCState = device.VNCError
			st.LastError = info.X11Error
		} else {
			st.VNCState = device.VNCStopped
			st.LastError = ""
		}
	})
	return st, probeErr
}

// ConnectDevice establishes SSH and starts (or reuses) managed x11vnc on the device.
func (s *Service) ConnectDevice(ctx context.Context, deviceID string, actorType, clientID string) (device.DeviceStatus, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return device.DeviceStatus{}, err
	}
	info, err := s.ensureVNCReadyLocked(ctx, dev)
	if err != nil {
		s.audit.Record(ctx, storage.AuditRecord{
			ActorType: actorType,
			ClientID:  clientID,
			DeviceID:  deviceID,
			Action:    "device.connect",
			Result:    "error",
			ErrorMsg:  err.Error(),
		})
		return s.monitor.GetStatus(deviceID), err
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType:     actorType,
		ClientID:      clientID,
		DeviceID:      deviceID,
		Action:        "device.connect",
		ParamsSummary: fmt.Sprintf("rfb=%s", info.RFBVersion),
		Result:        "ok",
	})
	return s.monitor.GetStatus(deviceID), nil
}

func (s *Service) ensureVNCReadyLocked(ctx context.Context, dev *device.Device) (device.VNCProbeInfo, error) {
	s.monitor.UpdateStatus(dev.ID, func(st *device.DeviceStatus) {
		st.SSHState = device.SSHConnecting
		st.LastError = ""
		st.HostKeyChallenge = nil
	})

	if _, err := s.ssh.EnsureConnected(ctx, dev); err != nil {
		s.classifySSHError(dev.ID, err)
		return device.VNCProbeInfo{}, err
	}
	_ = s.store.UpdateLastOnline(ctx, dev.ID, time.Now().UTC())

	s.monitor.UpdateStatus(dev.ID, func(st *device.DeviceStatus) {
		st.Reachability = device.ReachabilityOnline
		st.SSHState = device.SSHConnected
		st.VNCState = device.VNCStarting
	})

	info, err := s.vnc.EnsureRunning(ctx, dev)
	s.monitor.UpdateStatus(dev.ID, func(st *device.DeviceStatus) {
		st.VNCInfo = &info
		if err != nil {
			switch {
			case errors.Is(err, vncpkg.ErrVNCNotInstalled):
				st.VNCState = device.VNCNotInstalled
			case errors.Is(err, vncpkg.ErrPortConflict):
				st.VNCState = device.VNCPortConflict
			default:
				st.VNCState = device.VNCError
			}
			st.LastError = err.Error()
			return
		}
		st.VNCState = device.VNCReady
		st.LastError = ""
	})
	return info, err
}

func (s *Service) DisconnectDevice(ctx context.Context, deviceID, sessionID, actorType, clientID string) (device.DeviceStatus, error) {
	if _, err := s.store.GetDevice(ctx, deviceID); err != nil {
		return device.DeviceStatus{}, err
	}
	if sessionID != "" {
		// Release only this caller's control lease / RFB / WS without disrupting other sessions.
		_ = s.control.Release(deviceID, "", control.OwnerType(actorType), sessionID)
		if actorType == "mcp" {
			s.rfb.Disconnect(deviceID)
			s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
				st.HasAISession = false
			})
		}
		s.wsMu.Lock()
		var toCancel []context.CancelFunc
		for sess, cancel := range s.wsSessions {
			if sess.DeviceID == deviceID && sess.SessionID == sessionID && cancel != nil {
				toCancel = append(toCancel, cancel)
			}
		}
		s.wsMu.Unlock()
		for _, c := range toCancel {
			c()
		}
	} else {
		s.teardownDeviceConnections(deviceID, "disconnected by user")
	}

	s.audit.Record(ctx, storage.AuditRecord{
		ActorType: actorType,
		ClientID:  clientID,
		DeviceID:  deviceID,
		Action:    "device.disconnect",
		Result:    "ok",
	})
	return s.monitor.GetStatus(deviceID), nil
}

func (s *Service) GetVNCStatus(ctx context.Context, deviceID string) (device.VNCProbeInfo, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return device.VNCProbeInfo{}, err
	}
	info, err := s.vnc.ProbeStatus(ctx, dev)
	s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
		st.VNCInfo = &info
		if err != nil {
			st.VNCState = device.VNCError
			st.LastError = err.Error()
			return
		}
		if !info.Installed {
			st.VNCState = device.VNCNotInstalled
		} else if info.Listening && info.ListenScope == "loopback" && info.RFBHandshake {
			st.VNCState = device.VNCReady
		} else if info.Listening {
			st.VNCState = device.VNCPortConflict
		} else {
			st.VNCState = device.VNCStopped
		}
	})
	return info, err
}

func (s *Service) GetDefaultCredentials(ctx context.Context) device.DefaultCredentialsConfig {
	cfg := device.DefaultCredentialsDefaults()
	if s.store != nil {
		if raw, ok, err := s.store.GetSetting(ctx, device.DefaultCredentialsSettingKey); err == nil {
			if ok {
				_ = json.Unmarshal([]byte(raw), &cfg)
			}
			cfg.NeedsSetup = !ok
		}
	}
	if cfg.SSHPort <= 0 {
		cfg.SSHPort = 22
	}
	if cfg.SSHUser == "" {
		cfg.SSHUser = "anisoprint"
	}
	if cfg.AuthType == "" {
		cfg.AuthType = device.AuthKey
	}
	if cfg.VNCPort <= 0 {
		cfg.VNCPort = 5900
	}
	if cfg.X11Display == "" {
		cfg.X11Display = ":0"
	}
	if cfg.XauthorityPath == "" {
		cfg.XauthorityPath = "/home/anisoprint/.Xauthority"
	}
	cfg.HasPassword = false
	if s.secrets != nil {
		if sec, err := s.secrets.Get(device.DefaultCredentialSecretRef); err == nil && sec != "" {
			cfg.HasPassword = true
		}
	}
	return cfg
}

func (s *Service) GetDefaultCredentialsImpact(ctx context.Context) (device.DefaultCredentialsImpact, error) {
	var out device.DefaultCredentialsImpact
	if s.store == nil {
		return out, nil
	}
	devs, err := s.store.ListDevices(ctx)
	if err != nil {
		return out, err
	}
	out.TotalDevices = len(devs)
	for _, d := range devs {
		if d.CredentialRef != "" {
			continue
		}
		out.InheritedDevices++
		if s.ssh != nil && s.ssh.IsConnected(d.ID) {
			out.ActiveSSHCount++
		}
		st := s.monitor.GetStatus(d.ID)
		if st.ActiveWebStreams > 0 || st.StreamState == device.StreamStreaming || st.HasAISession {
			out.ActiveStreamingCount++
			out.ActiveStreamingNames = append(out.ActiveStreamingNames, d.Name)
		}
		if st.SSHState == device.SSHAuthFailed {
			out.AuthFailedCount++
		}
	}
	return out, nil
}

func (s *Service) UpdateDefaultCredentials(ctx context.Context, in device.DefaultCredentialsInput) (device.DefaultCredentialsConfig, error) {
	syncMode := strings.TrimSpace(in.SyncMode)
	if syncMode == "" {
		if in.ApplyToExisting {
			syncMode = device.SyncModeAllInherited
		} else {
			syncMode = device.SyncModeNewOnly
		}
	}
	switch syncMode {
	case device.SyncModeNewOnly, device.SyncModeRetryAuthFailed, device.SyncModeAllInherited:
	default:
		return device.DefaultCredentialsConfig{}, fmt.Errorf("unsupported sync_mode: %s", syncMode)
	}

	cur := s.GetDefaultCredentials(ctx)

	if in.SSHPort > 0 {
		cur.SSHPort = in.SSHPort
	}
	if u := strings.TrimSpace(in.SSHUser); u != "" {
		cur.SSHUser = u
	}
	if in.AuthType != "" {
		if in.AuthType != device.AuthKey && in.AuthType != device.AuthAgent && in.AuthType != device.AuthPassword {
			return device.DefaultCredentialsConfig{}, fmt.Errorf("unsupported auth_type: %s", in.AuthType)
		}
		cur.AuthType = in.AuthType
	}
	if cur.AuthType == device.AuthKey || strings.TrimSpace(in.SSHKeyPath) != "" {
		cur.SSHKeyPath = strings.TrimSpace(in.SSHKeyPath)
	}
	if in.VNCPort > 0 {
		cur.VNCPort = in.VNCPort
	}
	if d := strings.TrimSpace(in.X11Display); d != "" {
		cur.X11Display = d
	}
	if xa := strings.TrimSpace(in.XauthorityPath); xa != "" {
		cur.XauthorityPath = xa
	}
	if in.UseAsSudo != nil {
		cur.UseAsSudo = *in.UseAsSudo
	}

	if err := security.ValidatePort(cur.SSHPort, "ssh"); err != nil {
		return device.DefaultCredentialsConfig{}, err
	}
	if err := security.ValidatePort(cur.VNCPort, "vnc"); err != nil {
		return device.DefaultCredentialsConfig{}, err
	}
	if err := security.ValidateX11Display(cur.X11Display); err != nil {
		return device.DefaultCredentialsConfig{}, err
	}
	if err := security.ValidateXauthorityPath(cur.XauthorityPath); err != nil {
		return device.DefaultCredentialsConfig{}, err
	}

	if s.secrets != nil {
		if in.ClearPassword {
			_ = s.secrets.Delete(device.DefaultCredentialSecretRef)
			cur.HasPassword = false
		} else if in.Password != "" {
			if err := s.secrets.Set(device.DefaultCredentialSecretRef, in.Password); err != nil {
				return device.DefaultCredentialsConfig{}, fmt.Errorf("store default password: %w", err)
			}
			cur.HasPassword = true
		}
	}

	cur.NeedsSetup = false
	raw, err := json.Marshal(cur)
	if err != nil {
		return device.DefaultCredentialsConfig{}, err
	}
	if err := s.store.SetSetting(ctx, device.DefaultCredentialsSettingKey, string(raw)); err != nil {
		return device.DefaultCredentialsConfig{}, err
	}

	switch syncMode {
	case device.SyncModeAllInherited:
		if devs, err := s.store.ListDevices(ctx); err == nil {
			for _, d := range devs {
				if d.CredentialRef != "" {
					continue
				}
				st := s.monitor.GetStatus(d.ID)
				wasActive := (s.ssh != nil && s.ssh.IsConnected(d.ID)) ||
					st.ActiveWebStreams > 0 ||
					st.StreamState == device.StreamStreaming ||
					st.HasAISession
				d.SSHPort = cur.SSHPort
				d.SSHUser = cur.SSHUser
				d.AuthType = cur.AuthType
				d.SSHKeyPath = cur.SSHKeyPath
				d.VNCPort = cur.VNCPort
				d.X11Display = cur.X11Display
				d.XauthorityPath = cur.XauthorityPath
				_ = s.store.UpdateDevice(ctx, d)
				if s.ssh != nil {
					s.ssh.CloseDevice(d.ID)
				}
				if d.AutoConnect && (wasActive || st.SSHState == device.SSHAuthFailed || st.SSHState == device.SSHDisconnected || st.SSHState == device.SSHError) {
					s.scheduleAutoConnect(d.ID)
				}
			}
		}
	case device.SyncModeRetryAuthFailed:
		if devs, err := s.store.ListDevices(ctx); err == nil {
			for _, d := range devs {
				if d.CredentialRef != "" {
					continue
				}
				st := s.monitor.GetStatus(d.ID)
				if st.SSHState != device.SSHAuthFailed {
					continue
				}
				if s.ssh != nil {
					s.ssh.CloseDevice(d.ID)
				}
				if d.AutoConnect {
					s.scheduleAutoConnect(d.ID)
				}
			}
		}
	case device.SyncModeNewOnly:
		// Intentionally do not modify or disconnect any existing devices.
	}

	s.audit.Record(ctx, storage.AuditRecord{
		ActorType:     "web",
		ClientID:      "web-operator",
		Action:        "settings.default_credentials.update",
		ParamsSummary: fmt.Sprintf("user=%s auth=%s has_pw=%v sync_mode=%s", cur.SSHUser, cur.AuthType, cur.HasPassword, syncMode),
		Result:        "ok",
	})
	return s.GetDefaultCredentials(ctx), nil
}

func (s *Service) GetMCPEnabled(ctx context.Context) bool {
	if s.store == nil {
		return true
	}
	val, ok, err := s.store.GetSetting(ctx, "mcp_enabled")
	if err != nil || !ok || val == "" {
		return true
	}
	return val != "false" && val != "0"
}

func (s *Service) SetMCPEnabled(ctx context.Context, enabled bool) error {
	if s.store == nil {
		return nil
	}
	val := "false"
	if enabled {
		val = "true"
	}
	if err := s.store.SetSetting(ctx, "mcp_enabled", val); err != nil {
		return err
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType:     "web",
		ClientID:      "web-operator",
		Action:        "settings.mcp.toggle",
		ParamsSummary: "enabled=" + val,
		Result:        "ok",
	})
	return nil
}

func (s *Service) GetMCPToken() string {
	s.mcpMu.RLock()
	defer s.mcpMu.RUnlock()
	if s.mcpRevoked {
		return ""
	}
	return s.mcpToken
}

func (s *Service) GetMCPTokenMasked() string {
	tok := s.GetMCPToken()
	if tok == "" {
		return ""
	}
	if len(tok) <= 10 {
		return "••••••••"
	}
	return tok[:6] + "••••••••••••" + tok[len(tok)-4:]
}

func (s *Service) RevealMCPToken(ctx context.Context) (string, error) {
	tok := s.GetMCPToken()
	if tok == "" {
		return "", fmt.Errorf("MCP token has been revoked or is not configured")
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType: "web",
		ClientID:  "web-operator",
		Action:    "settings.mcp.token_reveal",
		Result:    "ok",
	})
	return tok, nil
}

func (s *Service) revokeAllMCPLeases(reason string) {
	if s.store == nil {
		return
	}
	devs, err := s.store.ListDevices(context.Background())
	if err != nil {
		return
	}
	for _, d := range devs {
		if lease := s.control.GetLease(d.ID); lease != nil && lease.OwnerType == control.OwnerMCP {
			s.control.Revoke(d.ID, "web-operator", reason)
		}
		if s.rfb != nil {
			s.rfb.Disconnect(d.ID)
		}
		s.monitor.UpdateStatus(d.ID, func(st *device.DeviceStatus) {
			st.HasAISession = false
		})
	}
}

func (s *Service) RotateMCPToken(ctx context.Context) (string, error) {
	tok, err := security.GenerateRandomToken(24)
	if err != nil {
		return "", fmt.Errorf("generate MCP token: %w", err)
	}
	if s.secrets != nil {
		if err := s.secrets.Set("mcp:token", tok); err != nil {
			return "", fmt.Errorf("persist rotated MCP token: %w", err)
		}
	}
	if s.store != nil {
		if err := s.store.SetSetting(ctx, "mcp_token_revoked", "false"); err != nil {
			return "", err
		}
	}
	s.mcpMu.Lock()
	s.mcpToken = tok
	s.mcpRevoked = false
	s.mcpMu.Unlock()

	s.revokeAllMCPLeases("mcp token rotated")
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType: "web",
		ClientID:  "web-operator",
		Action:    "settings.mcp.token_rotate",
		Result:    "ok",
	})
	return tok, nil
}

func (s *Service) RevokeMCPToken(ctx context.Context) error {
	if s.secrets != nil {
		_ = s.secrets.Delete("mcp:token")
	}
	if s.store != nil {
		if err := s.store.SetSetting(ctx, "mcp_token_revoked", "true"); err != nil {
			return err
		}
	}
	s.mcpMu.Lock()
	s.mcpToken = ""
	s.mcpRevoked = true
	s.mcpMu.Unlock()

	s.revokeAllMCPLeases("mcp token revoked")
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType: "web",
		ClientID:  "web-operator",
		Action:    "settings.mcp.token_revoke",
		Result:    "ok",
	})
	return nil
}

func (s *Service) resolveSudoPassword(ctx context.Context, dev *device.Device, explicit string) string {
	if explicit != "" {
		return explicit
	}
	if s.secrets != nil && dev != nil && dev.CredentialRef != "" && dev.AuthType == device.AuthPassword {
		if sec, err := s.secrets.Get(dev.CredentialRef); err == nil && sec != "" {
			return sec
		}
	}
	if s.secrets != nil && s.GetDefaultCredentials(ctx).UseAsSudo {
		if sec, err := s.secrets.Get(device.DefaultCredentialSecretRef); err == nil && sec != "" {
			return sec
		}
	}
	return ""
}

// StartInstallVNCAsync starts x11vnc installation in background and pushes live progress
// via monitor.Hub (WebSocket device.status) so the UI remains completely non-blocking.
func (s *Service) StartInstallVNCAsync(ctx context.Context, deviceID, sudoPassword string) (device.DeviceStatus, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return device.DeviceStatus{}, err
	}

	s.installMu.Lock()
	if s.installActive[deviceID] {
		s.installMu.Unlock()
		return s.monitor.GetStatus(deviceID), nil
	}
	s.installActive[deviceID] = true
	s.installMu.Unlock()

	resolvedSudo := s.resolveSudoPassword(ctx, dev, sudoPassword)
	st := s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
		st.VNCState = device.VNCInstalling
		st.InstallPhase = "preparing"
		st.InstallProgress = 5
		st.InstallMessage = "正在准备授权安装 x11vnc..."
		st.LastError = ""
	})

	go func() {
		defer func() {
			s.installMu.Lock()
			delete(s.installActive, deviceID)
			s.installMu.Unlock()
		}()
		runCtx, cancel := context.WithTimeout(s.rootCtx, 120*time.Second)
		defer cancel()
		_, _ = s.runInstallVNC(runCtx, dev, resolvedSudo)
	}()

	return st, nil
}

func (s *Service) InstallVNC(ctx context.Context, deviceID, sudoPassword string) (device.DeviceStatus, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return device.DeviceStatus{}, err
	}

	s.installMu.Lock()
	if s.installActive[deviceID] {
		s.installMu.Unlock()
		return s.monitor.GetStatus(deviceID), fmt.Errorf("x11vnc installation is already in progress for this device")
	}
	s.installActive[deviceID] = true
	s.installMu.Unlock()
	defer func() {
		s.installMu.Lock()
		delete(s.installActive, deviceID)
		s.installMu.Unlock()
	}()

	resolvedSudo := s.resolveSudoPassword(ctx, dev, sudoPassword)
	return s.runInstallVNC(ctx, dev, resolvedSudo)
}

func (s *Service) runInstallVNC(ctx context.Context, dev *device.Device, sudoPassword string) (device.DeviceStatus, error) {
	deviceID := dev.ID
	err := s.vnc.InstallX11VNCWithProgress(ctx, dev, sudoPassword, func(phase string, progress int, msg string) {
		s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
			st.VNCState = device.VNCInstalling
			st.InstallPhase = phase
			st.InstallProgress = progress
			st.InstallMessage = msg
			st.LastError = ""
		})
	})
	if err != nil {
		st := s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
			st.VNCState = device.VNCNotInstalled
			st.InstallPhase = ""
			st.InstallProgress = 0
			st.InstallMessage = ""
			st.LastError = err.Error()
		})
		s.audit.Record(ctx, storage.AuditRecord{
			ActorType: "web",
			ClientID:  "web-operator",
			DeviceID:  deviceID,
			Action:    "vnc.install",
			Result:    "error",
			ErrorMsg:  err.Error(),
		})
		return st, err
	}
	s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
		st.VNCState = device.VNCStarting
		st.InstallPhase = "connecting"
		st.InstallProgress = 94
		st.InstallMessage = "x11vnc 安装完成，正在启动 VNC 并连接画面..."
	})
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType: "web",
		ClientID:  "web-operator",
		DeviceID:  deviceID,
		Action:    "vnc.install",
		Result:    "ok",
	})
	st, connErr := s.ConnectDevice(ctx, deviceID, "web", "web-operator")
	st = s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
		st.InstallPhase = ""
		st.InstallProgress = 0
		st.InstallMessage = ""
	})
	return st, connErr
}

func (s *Service) StartVNC(ctx context.Context, deviceID string) (device.DeviceStatus, error) {
	return s.ConnectDevice(ctx, deviceID, "web", "web-operator")
}

func (s *Service) RestartVNC(ctx context.Context, deviceID string) (device.DeviceStatus, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return device.DeviceStatus{}, err
	}
	if _, err := s.ssh.EnsureConnected(ctx, dev); err != nil {
		st := s.classifySSHError(deviceID, err)
		s.audit.Record(ctx, storage.AuditRecord{
			ActorType: "web",
			ClientID:  "web-operator",
			DeviceID:  deviceID,
			Action:    "vnc.restart",
			Result:    "error",
			ErrorMsg:  err.Error(),
		})
		return st, err
	}
	s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
		st.Reachability = device.ReachabilityOnline
		st.SSHState = device.SSHConnected
		st.VNCState = device.VNCStarting
		st.LastError = ""
	})
	info, restartErr := s.vnc.RestartManaged(ctx, dev)
	st := s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
		st.VNCInfo = &info
		if restartErr != nil {
			switch {
			case errors.Is(restartErr, vncpkg.ErrVNCNotInstalled):
				st.VNCState = device.VNCNotInstalled
			case errors.Is(restartErr, vncpkg.ErrPortConflict):
				st.VNCState = device.VNCPortConflict
			default:
				st.VNCState = device.VNCError
			}
			st.LastError = restartErr.Error()
			return
		}
		st.VNCState = device.VNCReady
		st.LastError = ""
	})
	result := "ok"
	errMsg := ""
	if restartErr != nil {
		result = "error"
		errMsg = restartErr.Error()
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType: "web",
		ClientID:  "web-operator",
		DeviceID:  deviceID,
		Action:    "vnc.restart",
		Result:    result,
		ErrorMsg:  errMsg,
	})
	return st, restartErr
}

func (s *Service) StopManagedVNC(ctx context.Context, deviceID string) error {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return err
	}
	if err := s.vnc.StopManaged(ctx, dev); err != nil {
		return err
	}
	s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
		st.VNCState = device.VNCStopped
	})
	return nil
}

func (s *Service) OpenWebVNCTunnel(ctx context.Context, deviceID string) (net.Conn, *device.Device, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return nil, nil, err
	}
	addr := fmt.Sprintf("127.0.0.1:%d", dev.VNCPort)
	cur := s.monitor.GetStatus(deviceID)
	if s.ssh.IsConnected(deviceID) || cur.VNCState == device.VNCReady || cur.StreamState == device.StreamStreaming {
		fastCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		conn, fastErr := s.ssh.DialTCP(fastCtx, dev, addr)
		cancel()
		if fastErr == nil {
			return conn, dev, nil
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
	}
	if _, err := s.ensureVNCReadyLocked(ctx, dev); err != nil {
		return nil, nil, err
	}
	conn, err := s.ssh.DialTCP(ctx, dev, addr)
	if err != nil {
		return nil, nil, err
	}
	return conn, dev, nil
}

func (s *Service) RegisterWebSession(sess *proxy.ActiveSession, cancel context.CancelFunc) {
	s.wsMu.Lock()
	s.wsSessions[sess] = cancel
	count := s.countWebStreamsLocked(sess.DeviceID)
	s.wsMu.Unlock()

	s.monitor.UpdateStatus(sess.DeviceID, func(st *device.DeviceStatus) {
		st.ActiveWebStreams = count
		st.StreamState = device.StreamStreaming
	})
}

func (s *Service) UnregisterWebSession(sess *proxy.ActiveSession) {
	s.wsMu.Lock()
	delete(s.wsSessions, sess)
	count := s.countWebStreamsLocked(sess.DeviceID)
	stillOpenSameSession := false
	for active := range s.wsSessions {
		if active.DeviceID == sess.DeviceID && active.SessionID == sess.SessionID {
			stillOpenSameSession = true
			break
		}
	}
	s.wsMu.Unlock()

	if !stillOpenSameSession {
		_ = s.control.Release(sess.DeviceID, "", control.OwnerWeb, sess.SessionID)
	}
	s.monitor.UpdateStatus(sess.DeviceID, func(st *device.DeviceStatus) {
		st.ActiveWebStreams = count
		if count == 0 {
			st.StreamState = device.StreamIdle
		}
	})
}

func (s *Service) countWebStreamsLocked(deviceID string) int {
	n := 0
	for sess := range s.wsSessions {
		if sess.DeviceID == deviceID {
			n++
		}
	}
	return n
}

func (s *Service) AcquireControl(ctx context.Context, deviceID string, ownerType control.OwnerType, sessionID, clientID string, takeover bool) (*control.Lease, error) {
	if s.Firmware.Busy(deviceID) {
		return nil, errors.New("固件任务尚未完成")
	}
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return nil, err
	}
	return s.control.Acquire(ctx, dev, ownerType, sessionID, clientID, takeover)
}

func (s *Service) ReleaseControl(deviceID, leaseID string, ownerType control.OwnerType, sessionID string) error {
	return s.control.Release(deviceID, leaseID, ownerType, sessionID)
}

func (s *Service) RenewControl(deviceID, leaseID string, ownerType control.OwnerType, sessionID string) (*control.Lease, error) {
	return s.control.Renew(deviceID, leaseID, ownerType, sessionID)
}

func (s *Service) RevokeControl(deviceID, actorClientID, reason string) bool {
	existing := s.control.GetLease(deviceID)
	revoked := s.control.Revoke(deviceID, actorClientID, reason)
	if revoked && existing != nil && existing.OwnerType == control.OwnerMCP {
		if s.rfb != nil {
			s.rfb.Disconnect(deviceID)
		}
		s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
			st.HasAISession = false
		})
	}
	return revoked
}

func (s *Service) GetDeviceStatus(deviceID string) device.DeviceStatus {
	return s.monitor.GetStatus(deviceID)
}

// --- Server-side RFB screen & input operations (shared by REST & MCP) ---

func (s *Service) GetScreenInfo(ctx context.Context, deviceID string) (rfb.ScreenInfo, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return rfb.ScreenInfo{}, err
	}
	if dev.AIMode == device.AIDisabled {
		// Still allow REST operator checks if needed; MCP layer enforces AIDisabled check too.
	}
	info, err := s.rfb.GetScreenInfo(ctx, deviceID)
	if err != nil {
		return rfb.ScreenInfo{}, err
	}
	return info, nil
}

func (s *Service) GetScreenshot(ctx context.Context, deviceID, format, actorType, clientID string) (*rfb.Screenshot, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return nil, err
	}
	if actorType == "mcp" && dev.AIMode == device.AIDisabled {
		s.audit.Record(ctx, storage.AuditRecord{
			ActorType: actorType, ClientID: clientID, DeviceID: deviceID,
			Action: "screen.screenshot", Result: "denied", ErrorMsg: "ai_mode is DISABLED",
		})
		return nil, fmt.Errorf("%w: device ai_mode is DISABLED", control.ErrControlDenied)
	}
	shot, err := s.rfb.CaptureScreenshot(ctx, deviceID, format)
	if err != nil {
		s.audit.Record(ctx, storage.AuditRecord{
			ActorType: actorType, ClientID: clientID, DeviceID: deviceID,
			Action: "screen.screenshot", Result: "error", ErrorMsg: err.Error(),
		})
		return nil, err
	}
	if actorType == "mcp" {
		s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
			st.HasAISession = true
		})
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType:     actorType,
		ClientID:      clientID,
		DeviceID:      deviceID,
		Action:        "screen.screenshot",
		ParamsSummary: fmt.Sprintf("frame=%s %dx%d %s", shot.FrameID, shot.Width, shot.Height, shot.Format),
		Result:        "ok",
	})
	return shot, nil
}

func (s *Service) WaitForScreenChange(ctx context.Context, deviceID, sinceFrameID string, timeout time.Duration, actorType, clientID string) (*rfb.Screenshot, bool, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return nil, false, err
	}
	if actorType == "mcp" && dev.AIMode == device.AIDisabled {
		return nil, false, fmt.Errorf("%w: device ai_mode is DISABLED", control.ErrControlDenied)
	}
	shot, changed, err := s.rfb.WaitForScreenChange(ctx, deviceID, sinceFrameID, timeout)
	if err != nil {
		return nil, false, err
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType:     actorType,
		ClientID:      clientID,
		DeviceID:      deviceID,
		Action:        "screen.wait_change",
		ParamsSummary: fmt.Sprintf("since=%s changed=%t", sinceFrameID, changed),
		Result:        "ok",
	})
	return shot, changed, nil
}

func (s *Service) authorizeInput(ctx context.Context, deviceID, leaseID string, ownerType control.OwnerType, sessionID string) (*device.Device, *control.Lease, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return nil, nil, err
	}
	lease, err := s.control.AuthorizeSession(dev, leaseID, ownerType, sessionID)
	if err != nil {
		return nil, nil, err
	}
	return dev, lease, nil
}

func (s *Service) Click(ctx context.Context, deviceID, leaseID string, ownerType control.OwnerType, sessionID, clientID, frameID string, x, y int, button string) error {
	_, lease, err := s.authorizeInput(ctx, deviceID, leaseID, ownerType, sessionID)
	if err != nil {
		s.audit.Record(ctx, storage.AuditRecord{
			ActorType: string(ownerType), ClientID: clientID, DeviceID: deviceID, LeaseID: leaseID,
			Action: "input.click", ParamsSummary: fmt.Sprintf("x=%d y=%d frame=%s", x, y, frameID),
			Result: "denied", ErrorMsg: err.Error(),
		})
		return err
	}
	if err := s.rfb.Click(ctx, deviceID, frameID, x, y, button); err != nil {
		s.audit.Record(ctx, storage.AuditRecord{
			ActorType: string(ownerType), ClientID: clientID, DeviceID: deviceID, LeaseID: lease.LeaseID,
			Action: "input.click", ParamsSummary: fmt.Sprintf("x=%d y=%d frame=%s", x, y, frameID),
			Result: "error", ErrorMsg: err.Error(),
		})
		return err
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType: string(ownerType), ClientID: clientID, DeviceID: deviceID, LeaseID: lease.LeaseID,
		Action: "input.click", ParamsSummary: fmt.Sprintf("x=%d y=%d btn=%s frame=%s", x, y, button, frameID),
		Result: "ok",
	})
	return nil
}

func (s *Service) SwipeOrDrag(ctx context.Context, actionName, deviceID, leaseID string, ownerType control.OwnerType, sessionID, clientID, frameID string, x1, y1, x2, y2, durationMs int) error {
	_, lease, err := s.authorizeInput(ctx, deviceID, leaseID, ownerType, sessionID)
	if err != nil {
		s.audit.Record(ctx, storage.AuditRecord{
			ActorType: string(ownerType), ClientID: clientID, DeviceID: deviceID, LeaseID: leaseID,
			Action: "input." + actionName, ParamsSummary: fmt.Sprintf("(%d,%d)->(%d,%d) frame=%s", x1, y1, x2, y2, frameID),
			Result: "denied", ErrorMsg: err.Error(),
		})
		return err
	}
	if err := s.rfb.DragOrSwipe(ctx, deviceID, frameID, x1, y1, x2, y2, durationMs); err != nil {
		s.audit.Record(ctx, storage.AuditRecord{
			ActorType: string(ownerType), ClientID: clientID, DeviceID: deviceID, LeaseID: lease.LeaseID,
			Action: "input." + actionName, ParamsSummary: fmt.Sprintf("(%d,%d)->(%d,%d) frame=%s", x1, y1, x2, y2, frameID),
			Result: "error", ErrorMsg: err.Error(),
		})
		return err
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType: string(ownerType), ClientID: clientID, DeviceID: deviceID, LeaseID: lease.LeaseID,
		Action: "input." + actionName, ParamsSummary: fmt.Sprintf("(%d,%d)->(%d,%d) ms=%d frame=%s", x1, y1, x2, y2, durationMs, frameID),
		Result: "ok",
	})
	return nil
}

func (s *Service) PressKey(ctx context.Context, deviceID, leaseID string, ownerType control.OwnerType, sessionID, clientID, key string) error {
	_, lease, err := s.authorizeInput(ctx, deviceID, leaseID, ownerType, sessionID)
	if err != nil {
		s.audit.Record(ctx, storage.AuditRecord{
			ActorType: string(ownerType), ClientID: clientID, DeviceID: deviceID, LeaseID: leaseID,
			Action: "input.press_key", ParamsSummary: fmt.Sprintf("key=%s", security.RedactText(key)),
			Result: "denied", ErrorMsg: err.Error(),
		})
		return err
	}
	if err := s.rfb.PressKey(ctx, deviceID, key); err != nil {
		s.audit.Record(ctx, storage.AuditRecord{
			ActorType: string(ownerType), ClientID: clientID, DeviceID: deviceID, LeaseID: lease.LeaseID,
			Action: "input.press_key", ParamsSummary: fmt.Sprintf("key=%s", security.RedactText(key)),
			Result: "error", ErrorMsg: err.Error(),
		})
		return err
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType: string(ownerType), ClientID: clientID, DeviceID: deviceID, LeaseID: lease.LeaseID,
		Action: "input.press_key", ParamsSummary: fmt.Sprintf("key=%s", security.RedactText(key)),
		Result: "ok",
	})
	return nil
}

func (s *Service) TypeText(ctx context.Context, deviceID, leaseID string, ownerType control.OwnerType, sessionID, clientID, text string) error {
	_, lease, err := s.authorizeInput(ctx, deviceID, leaseID, ownerType, sessionID)
	if err != nil {
		s.audit.Record(ctx, storage.AuditRecord{
			ActorType: string(ownerType), ClientID: clientID, DeviceID: deviceID, LeaseID: leaseID,
			Action: "input.type_text", ParamsSummary: security.RedactText(text),
			Result: "denied", ErrorMsg: err.Error(),
		})
		return err
	}
	if err := s.rfb.TypeText(ctx, deviceID, text); err != nil {
		s.audit.Record(ctx, storage.AuditRecord{
			ActorType: string(ownerType), ClientID: clientID, DeviceID: deviceID, LeaseID: lease.LeaseID,
			Action: "input.type_text", ParamsSummary: security.RedactText(text),
			Result: "error", ErrorMsg: err.Error(),
		})
		return err
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType: string(ownerType), ClientID: clientID, DeviceID: deviceID, LeaseID: lease.LeaseID,
		Action: "input.type_text", ParamsSummary: security.RedactText(text),
		Result: "ok",
	})
	return nil
}

func (s *Service) Moonraker() *discovery.MoonrakerManager {
	return s.moonraker
}

func (s *Service) GetMoonrakerStatus() discovery.ServiceStatus {
	return s.moonraker.GetStatus()
}

func (s *Service) ListDiscoveredDevices() []storage.DiscoveredDeviceRecord {
	return s.moonraker.ListDiscovered()
}

func (s *Service) ListDiscoveryInterfaces() ([]discovery.NetworkInterfaceInfo, error) {
	return s.moonraker.ListInterfaces()
}

func (s *Service) RefreshMoonrakerDiscovery(ctx context.Context) error {
	return s.moonraker.Refresh(ctx)
}

func (s *Service) GetDiscoveryConfig() discovery.DiscoveryConfig {
	return s.moonraker.GetConfig()
}

func (s *Service) UpdateDiscoveryConfig(ctx context.Context, cfg discovery.DiscoveryConfig) (discovery.DiscoveryConfig, error) {
	updated, err := s.moonraker.UpdateConfig(ctx, cfg)
	if err == nil && updated.MaxConcurrentAutoVNC > 0 {
		s.autoConnectMu.Lock()
		s.autoConnectSem = make(chan struct{}, updated.MaxConcurrentAutoVNC)
		s.autoConnectMu.Unlock()
	}
	return updated, err
}

func (s *Service) RefreshDeviceAddress(ctx context.Context, deviceID string) (*DeviceView, *storage.DiscoveredDeviceRecord, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return nil, nil, err
	}
	rec, err := s.moonraker.RefreshDeviceAddress(ctx, dev)
	if err != nil {
		return nil, nil, err
	}
	view, err := s.GetDevice(ctx, deviceID)
	return view, rec, err
}

// AuthorizeDiscoveredDevice imports a Moonraker mDNS discovered printer into the
// managed Device Registry with READ_ONLY AI permissions. Does not install x11vnc
// or try default passwords automatically.
func (s *Service) AuthorizeDiscoveredDevice(ctx context.Context, discoveryID string, overrides *device.DeviceInput) (*DeviceView, error) {
	s.createMu.Lock()
	defer s.createMu.Unlock()

	rec, ok := s.moonraker.GetDiscovered(discoveryID)
	if !ok {
		return nil, fmt.Errorf("%w: discovered device %s", storage.ErrNotFound, discoveryID)
	}
	if rec.ManagedDeviceID != "" {
		return s.GetDevice(ctx, rec.ManagedDeviceID)
	}
	if rec.PrimaryIP == "" {
		return nil, fmt.Errorf("discovered device has no usable IP address")
	}

	defaults := s.GetDefaultCredentials(ctx)
	name := rec.PrimaryIP
	in := device.DeviceInput{
		Name:                 name,
		Host:                 rec.PrimaryIP,
		SSHPort:              defaults.SSHPort,
		SSHUser:              defaults.SSHUser,
		AuthType:             defaults.AuthType,
		SSHKeyPath:           defaults.SSHKeyPath,
		VNCPort:              defaults.VNCPort,
		X11Display:           defaults.X11Display,
		XauthorityPath:       defaults.XauthorityPath,
		GroupName:            "自动发现",
		AIMode:               device.AIReadOnly,
		MoonrakerUUID:        rec.UUID,
		MoonrakerPort:        rec.Port,
		MoonrakerHTTPSPort:   rec.HTTPSPort,
		MoonrakerRoutePrefix: rec.RoutePrefix,
		MoonrakerVersion:     rec.Version,
		FirmwareVersion:      rec.FirmwareVersion,
		MDNSServiceName:      rec.ServiceName,
		MDNSHostname:         rec.Hostname,
		MACAddress:           rec.MACAddress,
		DiscoverySource:      "moonraker_mdns",
	}
	if overrides != nil {
		if n := strings.TrimSpace(overrides.Name); n != "" {
			in.Name = n
		}
		if overrides.SSHPort > 0 {
			in.SSHPort = overrides.SSHPort
		}
		if overrides.SSHUser != "" {
			in.SSHUser = overrides.SSHUser
		}
		if overrides.AuthType != "" {
			in.AuthType = overrides.AuthType
		}
		if overrides.SSHKeyPath != "" {
			in.SSHKeyPath = overrides.SSHKeyPath
		}
		if overrides.Password != "" {
			in.Password = overrides.Password
		}
		if overrides.VNCPort > 0 {
			in.VNCPort = overrides.VNCPort
		}
		if overrides.X11Display != "" {
			in.X11Display = overrides.X11Display
		}
		if overrides.XauthorityPath != "" {
			in.XauthorityPath = overrides.XauthorityPath
		}
		if overrides.GroupName != "" {
			in.GroupName = overrides.GroupName
		}
		if overrides.Notes != "" {
			in.Notes = overrides.Notes
		}
		if overrides.AutoConnect != nil {
			in.AutoConnect = overrides.AutoConnect
		}
		if overrides.AllowDuplicate {
			in.AllowDuplicate = true
		}
	}

	if rec.IdentityConflict && !in.AllowDuplicate {
		conflictErr, _ := s.detectDeviceConflicts(ctx, in)
		var existing []ConflictDeviceSummary
		if conflictErr != nil {
			existing = conflictErr.ExistingDevices
		}
		return nil, &DeviceConflictError{
			ConflictType:    "identity_conflict",
			ConflictReason:  rec.ConflictReason,
			ExistingDevices: existing,
		}
	}

	view, err := s.createDeviceLocked(ctx, in)
	if err != nil {
		return nil, err
	}
	s.moonraker.BindManagedDevice(ctx, discoveryID, view.Device.ID, false)
	_ = s.moonraker.Refresh(ctx)
	return view, nil
}

// UpdateDeviceAddressFromDiscovery updates an existing managed device's host to a discovered record's IP
// after verifying SSH identity where applicable, preserving historical IPs in KnownIPs.
func (s *Service) UpdateDeviceAddressFromDiscovery(ctx context.Context, discoveryID, targetDeviceID string) (*DeviceView, error) {
	s.createMu.Lock()
	defer s.createMu.Unlock()

	rec, ok := s.moonraker.GetDiscovered(discoveryID)
	if !ok {
		return nil, fmt.Errorf("%w: discovered device %s", storage.ErrNotFound, discoveryID)
	}
	if rec.PrimaryIP == "" {
		return nil, fmt.Errorf("discovered device has no usable IP address")
	}
	target, err := s.store.GetDevice(ctx, targetDeviceID)
	if err != nil {
		return nil, err
	}
	if err := s.handleDiscoveredAddressChange(ctx, target.ID, target.Host, rec.PrimaryIP, *rec); err != nil {
		return nil, err
	}
	s.moonraker.BindManagedDevice(ctx, discoveryID, target.ID, true)
	return s.GetDevice(ctx, target.ID)
}

// handleDiscoveredAddressChange verifies the new IP's SSH identity before updating
// the managed device address and restoring authorized connections.
// 自动更新 IP 安全流程：若原地址已有受信任的 SSH Host Key，必须先校验新地址呈现
// 完全一致的公钥后才允许迁移信任并恢复 SSH/VNC，禁止跨主机继承信任或控制权限。
func (s *Service) handleDiscoveredAddressChange(ctx context.Context, devID, oldHost, newHost string, rec storage.DiscoveredDeviceRecord) error {
	dev, err := s.store.GetDevice(ctx, devID)
	if err != nil {
		return err
	}
	if err := security.ValidateHost(newHost); err != nil {
		return err
	}

	oldHostPort := knownhosts.Normalize(net.JoinHostPort(oldHost, strconv.Itoa(dev.SSHPort)))
	oldTrusted, err := s.store.GetKnownHost(oldHostPort)
	if err != nil {
		return err
	}

	if oldTrusted != nil {
		probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		verifiedRec, verifyErr := s.ssh.ProbeHostKeyMatches(probeCtx, newHost, dev.SSHPort, *oldTrusted)
		if verifyErr != nil {
			s.classifySSHError(devID, verifyErr)
			s.monitor.UpdateStatus(devID, func(st *device.DeviceStatus) {
				st.IdentityConflict = true
				st.ConflictReason = fmt.Sprintf("新地址 %s SSH Host Key 与原设备 %s 不匹配", newHost, oldHost)
			})
			return verifyErr
		}
		if err := s.store.TrustHost(ctx, verifiedRec); err != nil {
			return err
		}
	}

	// Close stale connections on old IP before switching.
	s.invalidateCameraCache(devID)
	s.teardownDeviceConnections(devID, fmt.Sprintf("IP changed %s -> %s", oldHost, newHost))

	dev.KnownIPs, _ = appendUniqueString(dev.KnownIPs, oldHost)
	dev.KnownIPs, _ = appendUniqueString(dev.KnownIPs, newHost)
	dev.Host = newHost
	if strings.TrimSpace(dev.Name) == oldHost {
		dev.Name = newHost
	}
	if rec.UUID != "" {
		dev.MoonrakerUUID = rec.UUID
	}
	if rec.Port > 0 {
		dev.MoonrakerPort = rec.Port
	}
	if rec.HTTPSPort > 0 {
		dev.MoonrakerHTTPSPort = rec.HTTPSPort
	}
	if rec.RoutePrefix != "" {
		dev.MoonrakerRoutePrefix = rec.RoutePrefix
	}
	if rec.Version != "" {
		dev.MoonrakerVersion = rec.Version
	}
	if rec.FirmwareVersion != "" {
		dev.FirmwareVersion = rec.FirmwareVersion
	}
	if rec.ServiceName != "" {
		dev.MDNSServiceName = rec.ServiceName
	}
	if rec.Hostname != "" {
		dev.MDNSHostname = rec.Hostname
	}
	if rec.MACAddress != "" {
		normMAC := strings.ToLower(strings.TrimSpace(rec.MACAddress))
		dev.KnownMACs, _ = appendUniqueString(dev.KnownMACs, normMAC)
		if dev.MACAddress == "" {
			dev.MACAddress = normMAC
		}
	}

	if err := s.store.UpdateDevice(ctx, dev); err != nil {
		return err
	}

	s.monitor.UpdateStatus(devID, func(st *device.DeviceStatus) {
		st.DiscoveryState = device.DiscoveryDiscovered
		st.Reachability = device.ReachabilityOnline
		st.IdentityConflict = false
		st.ConflictReason = ""
		st.MoonrakerVersion = dev.MoonrakerVersion
		st.FirmwareVersion = dev.FirmwareVersion
		st.MoonrakerAuthRequired = rec.MoonrakerAuthRequired
		st.LastError = ""
	})

	s.audit.Record(ctx, storage.AuditRecord{
		ActorType:     "system",
		ClientID:      "moonraker-discovery",
		DeviceID:      devID,
		Action:        "device.address_changed",
		ParamsSummary: fmt.Sprintf("old_host=%s new_host=%s uuid=%s", oldHost, newHost, rec.UUID),
		Result:        "ok",
	})

	if oldTrusted != nil {
		s.scheduleAutoConnect(devID)
	}
	return nil
}

func (s *Service) syncDiscoveredMetadata(ctx context.Context, devID string, rec storage.DiscoveredDeviceRecord) {
	dev, err := s.store.GetDevice(ctx, devID)
	if err != nil {
		return
	}
	changed := false
	if dev.MoonrakerUUID == "" && rec.UUID != "" {
		dev.MoonrakerUUID = rec.UUID
		changed = true
	}
	if rec.Port > 0 && dev.MoonrakerPort != rec.Port {
		dev.MoonrakerPort = rec.Port
		changed = true
	}
	if rec.Version != "" && dev.MoonrakerVersion != rec.Version {
		dev.MoonrakerVersion = rec.Version
		changed = true
	}
	if rec.FirmwareVersion != "" && dev.FirmwareVersion != rec.FirmwareVersion {
		dev.FirmwareVersion = rec.FirmwareVersion
		changed = true
	}
	if rec.ServiceName != "" && dev.MDNSServiceName != rec.ServiceName {
		dev.MDNSServiceName = rec.ServiceName
		changed = true
	}
	if rec.Hostname != "" && dev.MDNSHostname != rec.Hostname {
		dev.MDNSHostname = rec.Hostname
		changed = true
	}
	if rec.MACAddress != "" {
		normMAC := strings.ToLower(strings.TrimSpace(rec.MACAddress))
		if updatedMACs, added := appendUniqueString(dev.KnownMACs, normMAC); added {
			dev.KnownMACs = updatedMACs
			changed = true
		}
		if dev.MACAddress == "" {
			dev.MACAddress = normMAC
			changed = true
		}
	}
	if updatedIPs, added := appendUniqueString(dev.KnownIPs, dev.Host); added {
		dev.KnownIPs = updatedIPs
		changed = true
	}
	if changed {
		_ = s.store.UpdateDevice(ctx, dev)
	}
	s.monitor.UpdateStatus(devID, func(st *device.DeviceStatus) {
		st.DiscoveryState = device.DiscoveryDiscovered
		st.IdentityConflict = false
		st.ConflictReason = ""
		st.MoonrakerVersion = dev.MoonrakerVersion
		st.FirmwareVersion = dev.FirmwareVersion
		st.MoonrakerAuthRequired = rec.MoonrakerAuthRequired
	})
}

func (s *Service) handleDeviceOnline(ctx context.Context, devID string) {
	_ = s.store.UpdateLastOnline(ctx, devID, time.Now().UTC())
	s.monitor.UpdateStatus(devID, func(st *device.DeviceStatus) {
		st.Reachability = device.ReachabilityOnline
	})
	s.scheduleAutoConnect(devID)
}

func (s *Service) handleDeviceOffline(devID string) {
	s.teardownDeviceConnections(devID, "device offline")
	s.monitor.UpdateStatus(devID, func(st *device.DeviceStatus) {
		st.Reachability = device.ReachabilityOffline
		st.LastError = "设备离线（连续健康检测未响应）"
	})
}

// scheduleAutoConnect recovers SSH + VNC in a bounded background pool ONLY for
// already-authorized (known_hosts trusted) devices with AutoConnect enabled.
func (s *Service) scheduleAutoConnect(deviceID string) {
	dcfg := s.moonraker.GetConfig()
	if !dcfg.AutoConnectAuthorized {
		return
	}
	dev, err := s.store.GetDevice(context.Background(), deviceID)
	if err != nil || !dev.AutoConnect {
		return
	}
	hostPort := knownhosts.Normalize(net.JoinHostPort(dev.Host, strconv.Itoa(dev.SSHPort)))
	kh, err := s.store.GetKnownHost(hostPort)
	if err != nil || kh == nil {
		// Never auto-connect to devices without prior explicit SSH host trust.
		return
	}

	s.autoConnectMu.Lock()
	if s.autoConnecting[deviceID] {
		s.autoConnectMu.Unlock()
		return
	}
	s.autoConnecting[deviceID] = true
	sem := s.autoConnectSem
	s.autoConnectMu.Unlock()

	go func() {
		defer func() {
			s.autoConnectMu.Lock()
			delete(s.autoConnecting, deviceID)
			s.autoConnectMu.Unlock()
		}()

		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-s.rootCtx.Done():
			return
		}

		ctx, cancel := context.WithTimeout(s.rootCtx, 15*time.Second)
		defer cancel()

		// Probe first so we never auto-install x11vnc without consent.
		if _, err := s.ssh.EnsureConnected(ctx, dev); err != nil {
			s.classifySSHError(deviceID, err)
			return
		}
		info, err := s.vnc.EnsureRunning(ctx, dev)
		s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
			st.Reachability = device.ReachabilityOnline
			st.SSHState = device.SSHConnected
			st.VNCInfo = &info
			if err != nil {
				if errors.Is(err, vncpkg.ErrVNCNotInstalled) {
					st.VNCState = device.VNCNotInstalled
				} else if errors.Is(err, vncpkg.ErrPortConflict) {
					st.VNCState = device.VNCPortConflict
				} else {
					st.VNCState = device.VNCError
				}
				st.LastError = err.Error()
				return
			}
			st.VNCState = device.VNCReady
			st.LastError = ""
		})
	}()
}

// Discovery helpers (manual CIDR fallback)
func (s *Service) ListLocalSubnets() ([]discovery.LocalSubnet, error) {
	return discovery.ListLocalSubnets()
}

func (s *Service) StartDiscoveryScan(cidr string, sshPort int) (*discovery.ScanTask, error) {
	return s.discovery.StartScan(cidr, sshPort)
}

func (s *Service) GetDiscoveryTask(taskID string) (*discovery.ScanTask, bool) {
	return s.discovery.GetTask(taskID)
}

func (s *Service) CancelDiscoveryTask(taskID string) bool {
	return s.discovery.CancelTask(taskID)
}

func (s *Service) ListAuditLogs(ctx context.Context, deviceID string, limit int) ([]storage.AuditRecord, error) {
	return s.store.ListAudit(ctx, deviceID, limit)
}

func (s *Service) QueryAuditLogs(ctx context.Context, q storage.AuditQuery) ([]storage.AuditRecord, int, error) {
	return s.store.QueryAudit(ctx, q)
}

func (s *Service) classifySSHError(deviceID string, err error) device.DeviceStatus {
	var untrusted *security.HostKeyUntrustedError
	var mismatch *security.HostKeyMismatchError
	return s.monitor.UpdateStatus(deviceID, func(st *device.DeviceStatus) {
		switch {
		case errors.As(err, &untrusted):
			st.Reachability = device.ReachabilityOnline
			st.SSHState = device.SSHHostUntrusted
			st.HostKeyChallenge = &device.HostKeyChallenge{
				HostPort:          untrusted.HostPort,
				KeyType:           untrusted.KeyType,
				FingerprintSHA256: untrusted.FingerprintSHA256,
				PublicKeyBase64:   untrusted.PublicKeyBase64,
				Mismatch:          false,
			}
			st.LastError = untrusted.Error()
		case errors.As(err, &mismatch):
			st.Reachability = device.ReachabilityOnline
			st.SSHState = device.SSHHostKeyMismatch
			st.HostKeyChallenge = &device.HostKeyChallenge{
				HostPort:            mismatch.HostPort,
				KeyType:             mismatch.KeyType,
				FingerprintSHA256:   mismatch.ActualFingerprint,
				ExpectedFingerprint: mismatch.ExpectedFingerprint,
				PublicKeyBase64:     mismatch.ActualPublicKeyB64,
				Mismatch:            true,
			}
			st.LastError = mismatch.Error()
		case errors.Is(err, sshpkg.ErrAuthFailed):
			st.Reachability = device.ReachabilityOnline
			st.SSHState = device.SSHAuthFailed
			st.LastError = "SSH 认证失败，请检查密钥、SSH Agent 或凭据"
		default:
			st.SSHState = device.SSHError
			st.LastError = err.Error()
		}
	})
}
