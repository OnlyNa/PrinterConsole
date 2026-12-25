package device

import (
	"fmt"
	"strings"
	"time"

	"printer-console/internal/security"
)

// AuthType defines how SSH authentication is performed for a device.
type AuthType string

const (
	AuthKey      AuthType = "key"
	AuthAgent    AuthType = "agent"
	AuthPassword AuthType = "password"
)

// AIMode defines the human-authorized AI access level for a device.
type AIMode string

const (
	AIDisabled    AIMode = "DISABLED"
	AIReadOnly    AIMode = "READ_ONLY"
	AIInteractive AIMode = "INTERACTIVE"
)

// Device represents a persisted printer console target.
// Sensitive credentials are referenced via CredentialRef in SecretStore and never
// stored in plain text inside SQLite or serialized to JSON responses.
type Device struct {
	ID                   string     `json:"id"`
	Name                 string     `json:"name"`
	Host                 string     `json:"host"`
	SSHPort              int        `json:"ssh_port"`
	SSHUser              string     `json:"ssh_user"`
	AuthType             AuthType   `json:"auth_type"`
	SSHKeyPath           string     `json:"ssh_key_path"`
	CredentialRef        string     `json:"-"`
	HasCredential        bool       `json:"has_credential"`
	VNCPort              int        `json:"vnc_port"`
	X11Display           string     `json:"x11_display"`
	XauthorityPath       string     `json:"xauthority_path"`
	UseNoXDamage         bool       `json:"use_noxdamage"`
	GroupName            string     `json:"group_name"`
	Notes                string     `json:"notes"`
	SortOrder            int        `json:"sort_order"`
	AIMode               AIMode     `json:"ai_mode"`
	MoonrakerUUID        string     `json:"moonraker_uuid,omitempty"`
	MoonrakerPort        int        `json:"moonraker_port,omitempty"`
	MoonrakerHTTPSPort   int        `json:"moonraker_https_port,omitempty"`
	MoonrakerRoutePrefix string     `json:"moonraker_route_prefix,omitempty"`
	MoonrakerVersion     string     `json:"moonraker_version,omitempty"`
	FirmwareVersion      string     `json:"firmware_version,omitempty"`
	MDNSServiceName      string     `json:"mdns_service_name,omitempty"`
	MDNSHostname         string     `json:"mdns_hostname,omitempty"`
	MACAddress           string     `json:"mac_address,omitempty"`
	KnownIPs             []string   `json:"known_ips,omitempty"`
	KnownMACs            []string   `json:"known_macs,omitempty"`
	HardwareSN           string     `json:"hardware_sn,omitempty"`
	AutoConnect          bool       `json:"auto_connect"`
	DiscoverySource      string     `json:"discovery_source,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
	LastOnlineAt         *time.Time `json:"last_online_at,omitempty"`
}

// DeviceInput is the create/update request payload.
type DeviceInput struct {
	Name                 string   `json:"name"`
	Host                 string   `json:"host"`
	SSHPort              int      `json:"ssh_port"`
	SSHUser              string   `json:"ssh_user"`
	AuthType             AuthType `json:"auth_type"`
	SSHKeyPath           string   `json:"ssh_key_path"`
	Password             string   `json:"password,omitempty"`
	ClearCredential      bool     `json:"clear_credential,omitempty"`
	VNCPort              int      `json:"vnc_port"`
	X11Display           string   `json:"x11_display"`
	XauthorityPath       string   `json:"xauthority_path"`
	UseNoXDamage         *bool    `json:"use_noxdamage,omitempty"`
	GroupName            string   `json:"group_name"`
	Notes                string   `json:"notes"`
	SortOrder            int      `json:"sort_order"`
	AIMode               AIMode   `json:"ai_mode"`
	MoonrakerUUID        string   `json:"moonraker_uuid,omitempty"`
	MoonrakerPort        int      `json:"moonraker_port,omitempty"`
	MoonrakerHTTPSPort   int      `json:"moonraker_https_port,omitempty"`
	MoonrakerRoutePrefix string   `json:"moonraker_route_prefix,omitempty"`
	MoonrakerVersion     string   `json:"moonraker_version,omitempty"`
	FirmwareVersion      string   `json:"firmware_version,omitempty"`
	MDNSServiceName      string   `json:"mdns_service_name,omitempty"`
	MDNSHostname         string   `json:"mdns_hostname,omitempty"`
	MACAddress           string   `json:"mac_address,omitempty"`
	HardwareSN           string   `json:"hardware_sn,omitempty"`
	AutoConnect          *bool    `json:"auto_connect,omitempty"`
	DiscoverySource      string   `json:"discovery_source,omitempty"`
	AllowDuplicate       bool     `json:"allow_duplicate,omitempty"`
}

// NormalizeAndValidate fills safe defaults and strictly validates all fields
// to prevent command injection or invalid network targets.
func (in *DeviceInput) NormalizeAndValidate() error {
	in.Name = strings.TrimSpace(in.Name)
	in.Host = strings.TrimSpace(in.Host)
	in.SSHUser = strings.TrimSpace(in.SSHUser)
	in.SSHKeyPath = strings.TrimSpace(in.SSHKeyPath)
	in.X11Display = strings.TrimSpace(in.X11Display)
	in.XauthorityPath = strings.TrimSpace(in.XauthorityPath)
	in.GroupName = strings.TrimSpace(in.GroupName)
	in.Notes = strings.TrimSpace(in.Notes)

	if err := security.ValidateHost(in.Host); err != nil {
		return err
	}
	if in.Name == "" {
		in.Name = in.Host
	}
	if in.SSHPort == 0 {
		in.SSHPort = 22
	}
	if err := security.ValidatePort(in.SSHPort, "ssh"); err != nil {
		return err
	}
	if in.SSHUser == "" {
		in.SSHUser = "anisoprint"
	}
	if err := security.ValidateSSHUser(in.SSHUser); err != nil {
		return err
	}
	if in.AuthType == "" {
		in.AuthType = AuthKey
	}
	switch in.AuthType {
	case AuthKey, AuthAgent, AuthPassword:
	default:
		return fmt.Errorf("unsupported auth_type %q", in.AuthType)
	}
	if in.VNCPort == 0 {
		in.VNCPort = 5900
	}
	if err := security.ValidatePort(in.VNCPort, "vnc"); err != nil {
		return err
	}
	if in.X11Display == "" {
		in.X11Display = ":0"
	}
	if err := security.ValidateX11Display(in.X11Display); err != nil {
		return err
	}
	if in.XauthorityPath == "" {
		in.XauthorityPath = fmt.Sprintf("/home/%s/.Xauthority", in.SSHUser)
	}
	if err := security.ValidateXauthorityPath(in.XauthorityPath); err != nil {
		return err
	}
	if in.AIMode == "" {
		in.AIMode = AIReadOnly
	}
	switch in.AIMode {
	case AIDisabled, AIReadOnly, AIInteractive:
	default:
		return fmt.Errorf("invalid ai_mode %q", in.AIMode)
	}
	if in.GroupName == "" {
		in.GroupName = "默认分组"
	}
	return nil
}

// Multi-layer connection and runtime states.
type ReachabilityState string

const (
	ReachabilityUnknown ReachabilityState = "UNKNOWN"
	ReachabilityOnline  ReachabilityState = "ONLINE"
	ReachabilityOffline ReachabilityState = "OFFLINE"
)

type SSHState string

const (
	SSHDisconnected    SSHState = "DISCONNECTED"
	SSHConnecting      SSHState = "CONNECTING"
	SSHHostUntrusted   SSHState = "HOST_KEY_UNTRUSTED"
	SSHHostKeyMismatch SSHState = "HOST_KEY_MISMATCH"
	SSHAuthFailed      SSHState = "AUTH_FAILED"
	SSHConnected       SSHState = "CONNECTED"
	SSHError           SSHState = "ERROR"
)

type VNCState string

const (
	VNCUnknown      VNCState = "UNKNOWN"
	VNCNotInstalled VNCState = "VNC_NOT_INSTALLED"
	VNCInstalling   VNCState = "VNC_INSTALLING"
	VNCStopped      VNCState = "STOPPED"
	VNCStarting     VNCState = "VNC_STARTING"
	VNCReady        VNCState = "VNC_READY"
	VNCPortConflict VNCState = "PORT_CONFLICT"
	VNCError        VNCState = "ERROR"
)

const (
	DefaultCredentialsSettingKey = "default_credentials"
	DefaultCredentialSecretRef   = "cred:global-default"
)

const (
	SyncModeNewOnly         = "new_only"
	SyncModeRetryAuthFailed = "retry_auth_failed"
	SyncModeAllInherited    = "sync_all_inherited"
)

// DefaultCredentialsImpact summarizes which existing devices would be affected by a default credential update.
type DefaultCredentialsImpact struct {
	TotalDevices         int      `json:"total_devices"`
	InheritedDevices     int      `json:"inherited_devices"`
	ActiveSSHCount       int      `json:"active_ssh_count"`
	ActiveStreamingCount int      `json:"active_streaming_count"`
	AuthFailedCount      int      `json:"auth_failed_count"`
	ActiveStreamingNames []string `json:"active_streaming_names,omitempty"`
}

// DefaultCredentialsConfig defines shared SSH/VNC defaults applied to newly discovered
// or manually added printers and optionally used as a fallback credential.
type DefaultCredentialsConfig struct {
	NeedsSetup     bool     `json:"needs_setup,omitempty"`
	SSHPort        int      `json:"ssh_port"`
	SSHUser        string   `json:"ssh_user"`
	AuthType       AuthType `json:"auth_type"`
	SSHKeyPath     string   `json:"ssh_key_path"`
	HasPassword    bool     `json:"has_password"`
	VNCPort        int      `json:"vnc_port"`
	X11Display     string   `json:"x11_display"`
	XauthorityPath string   `json:"xauthority_path"`
	UseAsSudo      bool     `json:"use_as_sudo"`
}

// DefaultCredentialsInput represents a settings update for global default credentials.
type DefaultCredentialsInput struct {
	SSHPort         int      `json:"ssh_port"`
	SSHUser         string   `json:"ssh_user"`
	AuthType        AuthType `json:"auth_type"`
	SSHKeyPath      string   `json:"ssh_key_path"`
	Password        string   `json:"password,omitempty"`
	ClearPassword   bool     `json:"clear_password,omitempty"`
	VNCPort         int      `json:"vnc_port"`
	X11Display      string   `json:"x11_display"`
	XauthorityPath  string   `json:"xauthority_path"`
	UseAsSudo       *bool    `json:"use_as_sudo,omitempty"`
	ApplyToExisting bool     `json:"apply_to_existing,omitempty"`
	SyncMode        string   `json:"sync_mode,omitempty"`
}

func DefaultCredentialsDefaults() DefaultCredentialsConfig {
	return DefaultCredentialsConfig{
		SSHPort:        22,
		SSHUser:        "anisoprint",
		AuthType:       AuthKey,
		VNCPort:        5900,
		X11Display:     ":0",
		XauthorityPath: "/home/anisoprint/.Xauthority",
		UseAsSudo:      true,
	}
}

type StreamState string

const (
	StreamIdle         StreamState = "IDLE"
	StreamConnecting   StreamState = "CONNECTING"
	StreamStreaming    StreamState = "STREAMING"
	StreamReconnecting StreamState = "RECONNECTING"
	StreamError        StreamState = "ERROR"
)

type ControlMode string

const (
	ControlReadOnly   ControlMode = "READ_ONLY"
	ControlWebControl ControlMode = "WEB_CONTROL"
	ControlAIControl  ControlMode = "AI_CONTROL"
)

// HostKeyChallenge carries untrusted or mismatched host key details for user confirmation.
type HostKeyChallenge struct {
	HostPort            string `json:"host_port"`
	KeyType             string `json:"key_type"`
	FingerprintSHA256   string `json:"fingerprint_sha256"`
	ExpectedFingerprint string `json:"expected_fingerprint,omitempty"`
	PublicKeyBase64     string `json:"public_key_base64"`
	Mismatch            bool   `json:"mismatch"`
}

// VNCProbeInfo summarizes remote X11 / x11vnc diagnostics.
type VNCProbeInfo struct {
	X11Ready      bool   `json:"x11_ready"`
	X11Error      string `json:"x11_error,omitempty"`
	Installed     bool   `json:"installed"`
	X11VNCPath    string `json:"x11vnc_path,omitempty"`
	Listening     bool   `json:"listening"`
	ListenScope   string `json:"listen_scope,omitempty"` // loopback | external | none
	ManagedByApp  bool   `json:"managed_by_app"`
	RemotePID     int    `json:"remote_pid,omitempty"`
	RFBHandshake  bool   `json:"rfb_handshake"`
	RFBVersion    string `json:"rfb_version,omitempty"`
	DesktopWidth  int    `json:"desktop_width,omitempty"`
	DesktopHeight int    `json:"desktop_height,omitempty"`
}

// ControlLeaseSummary mirrors the active write lease for status visibility.
type ControlLeaseSummary struct {
	LeaseID        string    `json:"lease_id"`
	OwnerType      string    `json:"owner_type"` // web | mcp
	OwnerSessionID string    `json:"owner_session_id,omitempty"`
	ClientID       string    `json:"client_id"`
	AcquiredAt     time.Time `json:"acquired_at"`
	ExpiresAt      time.Time `json:"expires_at"`
}

type DiscoveryState string

const (
	DiscoveryNotDiscovered DiscoveryState = "NOT_DISCOVERED"
	DiscoveryDiscovered    DiscoveryState = "DISCOVERED"
	DiscoveryStale         DiscoveryState = "STALE"
)

// DeviceStatus represents the layered runtime status of a device.
type DeviceStatus struct {
	DeviceID              string               `json:"device_id"`
	DiscoveryState        DiscoveryState       `json:"discovery_state"`
	Reachability          ReachabilityState    `json:"reachability"`
	NetworkState          ReachabilityState    `json:"network_state"`
	SSHState              SSHState             `json:"ssh_state"`
	VNCState              VNCState             `json:"vnc_state"`
	StreamState           StreamState          `json:"stream_state"`
	ControlMode           ControlMode          `json:"control_mode"`
	SummaryStatus         string               `json:"summary_status"`
	LastError             string               `json:"last_error,omitempty"`
	IdentityConflict      bool                 `json:"identity_conflict,omitempty"`
	ConflictReason        string               `json:"conflict_reason,omitempty"`
	MoonrakerVersion      string               `json:"moonraker_version,omitempty"`
	FirmwareVersion       string               `json:"firmware_version,omitempty"`
	MoonrakerAuthRequired bool                 `json:"moonraker_auth_required,omitempty"`
	ActiveWebStreams      int                  `json:"active_web_streams"`
	HasAISession          bool                 `json:"has_ai_session"`
	ControlLease          *ControlLeaseSummary `json:"control_lease,omitempty"`
	HostKeyChallenge      *HostKeyChallenge    `json:"host_key_challenge,omitempty"`
	VNCInfo               *VNCProbeInfo        `json:"vnc_info,omitempty"`
	PrintJob              *PrintJobStatus      `json:"print_job,omitempty"`
	InstallPhase          string               `json:"install_phase,omitempty"`
	InstallProgress       int                  `json:"install_progress,omitempty"`
	InstallMessage        string               `json:"install_message,omitempty"`
	UpdatedAt             time.Time            `json:"updated_at"`
}

// PrintJobStatus represents printer task/job telemetry from Moonraker,
// intentionally decoupled from SSH/VNC connection health.
type PrintJobStatus struct {
	Available        bool       `json:"available"`
	State            string     `json:"state,omitempty"`
	Filename         string     `json:"filename,omitempty"`
	Progress         float64    `json:"progress,omitempty"`
	PrintDurationSec float64    `json:"print_duration_sec,omitempty"`
	UpdatedAt        *time.Time `json:"updated_at,omitempty"`
	Error            string     `json:"error,omitempty"`
}

// ComputeSummary derives a single display badge from the layered state machine.
func (s *DeviceStatus) ComputeSummary() string {
	if s.NetworkState == "" {
		s.NetworkState = s.Reachability
	}
	if s.DiscoveryState == "" {
		s.DiscoveryState = DiscoveryNotDiscovered
	}
	switch {
	case s.IdentityConflict:
		return "IDENTITY_CONFLICT"
	case s.SSHState == SSHHostUntrusted:
		return "HOST_KEY_UNTRUSTED"
	case s.SSHState == SSHHostKeyMismatch:
		return "HOST_KEY_MISMATCH"
	case s.SSHState == SSHAuthFailed:
		return "AUTH_FAILED"
	case s.Reachability == ReachabilityOffline:
		return "OFFLINE"
	case s.StreamState == StreamReconnecting:
		return "RECONNECTING"
	case s.StreamState == StreamStreaming:
		return "STREAMING"
	case s.VNCState == VNCInstalling:
		return "VNC_INSTALLING"
	case s.VNCState == VNCNotInstalled:
		return "VNC_NOT_INSTALLED"
	case s.VNCState == VNCStarting:
		return "VNC_STARTING"
	case s.VNCState == VNCPortConflict:
		return "PORT_CONFLICT"
	case s.VNCState == VNCReady:
		return "VNC_READY"
	case s.SSHState == SSHConnecting || s.StreamState == StreamConnecting:
		return "CONNECTING"
	case s.SSHState == SSHConnected:
		return "SSH_CONNECTED"
	case s.SSHState == SSHError || s.VNCState == VNCError || s.StreamState == StreamError:
		return "ERROR"
	case s.Reachability == ReachabilityOnline:
		return "ONLINE"
	default:
		return "UNKNOWN"
	}
}
