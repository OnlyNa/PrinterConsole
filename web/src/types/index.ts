export type AuthType = 'key' | 'agent' | 'password'
export type AIMode = 'DISABLED' | 'READ_ONLY' | 'INTERACTIVE'

export interface Device {
  id: string
  name: string
  host: string
  ssh_port: number
  ssh_user: string
  auth_type: AuthType
  ssh_key_path: string
  has_credential: boolean
  vnc_port: number
  x11_display: string
  xauthority_path: string
  use_noxdamage: boolean
  group_name: string
  notes: string
  sort_order: number
  ai_mode: AIMode
  moonraker_uuid?: string
  moonraker_port?: number
  moonraker_https_port?: number
  moonraker_route_prefix?: string
  moonraker_version?: string
  firmware_version?: string
  mdns_service_name?: string
  mdns_hostname?: string
  mac_address?: string
  known_ips?: string[]
  known_macs?: string[]
  hardware_sn?: string
  auto_connect: boolean
  discovery_source?: string
  created_at: string
  updated_at: string
  last_online_at?: string
}

export interface DeviceInput {
  name: string
  host: string
  ssh_port: number
  ssh_user: string
  auth_type: AuthType
  ssh_key_path: string
  password?: string
  clear_credential?: boolean
  vnc_port: number
  x11_display: string
  xauthority_path: string
  use_noxdamage?: boolean
  group_name: string
  notes: string
  sort_order: number
  ai_mode: AIMode
  auto_connect?: boolean
  allow_duplicate?: boolean
}

export interface ConflictDeviceSummary {
  id: string
  name: string
  host: string
  ssh_port: number
  mac_address?: string
  moonraker_uuid?: string
  known_ips?: string[]
  match_fields: string[]
}

export interface DeviceConflictDetails {
  conflict_type: string
  conflict_reason: string
  existing_devices: ConflictDeviceSummary[]
}

export interface HostKeyChallenge {
  host_port: string
  key_type: string
  fingerprint_sha256: string
  expected_fingerprint?: string
  public_key_base64: string
  mismatch: boolean
}

export interface VNCProbeInfo {
  x11_ready: boolean
  x11_error?: string
  installed: boolean
  x11vnc_path?: string
  listening: boolean
  listen_scope?: string
  managed_by_app: boolean
  remote_pid?: number
  rfb_handshake: boolean
  rfb_version?: string
}

export interface ControlLeaseSummary {
  lease_id: string
  owner_type: 'web' | 'mcp'
  owner_session_id?: string
  client_id: string
  acquired_at: string
  expires_at: string
}

export interface PrintJobStatus {
  available: boolean
  state?: string
  filename?: string
  progress?: number
  print_duration_sec?: number
  updated_at?: string
  error?: string
}

export interface DeviceStatus {
  device_id: string
  discovery_state?: 'NOT_DISCOVERED' | 'DISCOVERED' | 'STALE'
  reachability: 'UNKNOWN' | 'ONLINE' | 'OFFLINE'
  network_state?: 'UNKNOWN' | 'ONLINE' | 'OFFLINE'
  ssh_state: string
  vnc_state: string
  stream_state: string
  control_mode: 'READ_ONLY' | 'WEB_CONTROL' | 'AI_CONTROL'
  summary_status: string
  last_error?: string
  identity_conflict?: boolean
  conflict_reason?: string
  moonraker_version?: string
  firmware_version?: string
  moonraker_auth_required?: boolean
  active_web_streams: number
  has_ai_session: boolean
  control_lease?: ControlLeaseSummary
  host_key_challenge?: HostKeyChallenge
  vnc_info?: VNCProbeInfo
  print_job?: PrintJobStatus
  install_phase?: string
  install_progress?: number
  install_message?: string
  updated_at: string
}

export interface DeviceView {
  device: Device
  status: DeviceStatus
}

export interface KnownHostRecord {
  host_port: string
  key_type: string
  fingerprint_sha256: string
  public_key_base64: string
  trusted_at: string
}

export interface LocalSubnet {
  interface: string
  ip: string
  cidr: string
}

export interface CandidateDevice {
  host: string
  ssh_port: number
  hostname?: string
  ssh_banner?: string
  reachable: boolean
}

export interface ScanTask {
  task_id: string
  cidr: string
  ssh_port: number
  status: 'running' | 'completed' | 'cancelled' | 'failed'
  total: number
  scanned: number
  candidates: CandidateDevice[]
  error?: string
  started_at: string
  finished_at?: string
}

export interface DiscoveredDeviceRecord {
  discovery_id: string
  service_name: string
  hostname: string
  uuid?: string
  primary_ip: string
  ipv4_addresses: string[]
  ipv6_addresses: string[]
  port: number
  https_port?: number
  route_prefix?: string
  version?: string
  mac_address?: string
  interface_name?: string
  discovery_source: string
  moonraker_reachable: boolean
  moonraker_auth_required: boolean
  moonraker_error?: string
  discovery_state: 'DISCOVERED' | 'STALE' | 'NOT_DISCOVERED'
  network_state: 'UNKNOWN' | 'ONLINE' | 'OFFLINE'
  managed_device_id?: string
  identity_conflict: boolean
  conflict_reason?: string
  ttl: number
  first_seen: string
  last_seen: string
}

export interface DiscoveryServiceStatus {
  running: boolean
  enabled: boolean
  auto_connect_authorized: boolean
  active_interfaces: string[]
  warning?: string
  last_refresh_at?: string
  last_completed_at?: string
  discovered_total: number
  unmanaged_count: number
  conflict_count: number
}

export interface DiscoveryConfig {
  enabled: boolean
  auto_connect_authorized: boolean
  selected_interfaces: string[]
  initial_window_sec: number
  query_interval_sec: number
  http_probe_timeout_sec: number
  health_check_interval_sec: number
  failure_threshold: number
  max_concurrent_health_checks: number
  max_concurrent_ssh: number
  max_concurrent_auto_vnc: number
}

export interface NetworkInterfaceInfo {
  name: string
  index: number
  mac?: string
  ipv4s: string[]
  ipv6s: string[]
  up: boolean
  multicast: boolean
  loopback: boolean
  kind: string
  virtual: boolean
  recommended: boolean
  selected: boolean
}

export interface AuditRecord {
  id: number
  timestamp: string
  actor_type: string
  client_id: string
  device_id: string
  lease_id?: string
  action: string
  params_summary?: string
  result: string
  error_msg?: string
}

export interface MCPInfo {
  enabled: boolean
  endpoint: string
  server_url?: string
  token?: string
  token_masked?: string
  has_token?: boolean
  header_name: string
  header_hint: string
  adapter_path?: string
}

export interface DeviceLogFile {
  path: string
  size: number
  modified?: number
}

export interface LogPreviewResult {
  device_id: string
  path: string
  content: string
  total_bytes: number
  truncated: boolean
  lines_returned: number
}

export type StatusFilter = 'all' | 'streaming' | 'attention' | 'offline'
export type AttentionCategory = 'all' | 'security' | 'untrusted' | 'vnc_missing' | 'auth_failed' | 'other'

export interface ReconnectMeta {
  disconnectedAt: number
  elapsedSec: number
  attempt: number
  nextRetryInSec: number
  reason: string
  paused: boolean
}

export interface DefaultCredentialsConfig {
  needs_setup?: boolean
  ssh_port: number
  ssh_user: string
  auth_type: AuthType
  ssh_key_path: string
  has_password: boolean
  vnc_port: number
  x11_display: string
  xauthority_path: string
  use_as_sudo: boolean
}

export type DefaultCredentialsSyncMode = 'new_only' | 'retry_auth_failed' | 'sync_all_inherited'

export interface DefaultCredentialsImpact {
  total_devices: number
  inherited_devices: number
  active_ssh_count: number
  active_streaming_count: number
  auth_failed_count: number
  active_streaming_names?: string[]
}

export interface DefaultCredentialsInput {
  ssh_port: number
  ssh_user: string
  auth_type: AuthType
  ssh_key_path: string
  password?: string
  clear_password?: boolean
  vnc_port: number
  x11_display: string
  xauthority_path: string
  use_as_sudo?: boolean
  apply_to_existing?: boolean
  sync_mode?: DefaultCredentialsSyncMode
}

export interface TerminalServerEvent {
  type: 'ready' | 'exit' | 'error'
  host?: string
  ssh_user?: string
  exit_code?: number
  code?: string
  message?: string
  details?: unknown
}

export interface TerminalPreset {
  label: string
  command: string
}

export interface GcodeCommandSpec {
  name: string
  help?: string
  is_macro?: boolean
}

export interface GcodeMacroParam {
  name: string
  default_value?: string
}

export interface GcodeMacroSpec {
  name: string
  description?: string
  internal?: boolean
  params?: GcodeMacroParam[]
}

export interface GcodeStoreEntry {
  message: string
  time: number
  type: 'command' | 'response' | string
}

export interface GcodeConsoleState {
  device_id: string
  endpoint: string
  reachable: boolean
  auth_required?: boolean
  error?: string
  klippy_state?: string
  state_message?: string
  commands: GcodeCommandSpec[]
  macros: string[]
  macro_details?: GcodeMacroSpec[]
  store: GcodeStoreEntry[]
}

export interface MoonrakerServiceStatus {
  name: string
  active_state?: string
  sub_state?: string
}

export interface DevicePowerOverview {
  device_id: string
  endpoint: string
  reachable: boolean
  auth_required?: boolean
  error?: string
  klippy_state?: string
  state_message?: string
  services: MoonrakerServiceStatus[]
}

export type PowerActionType =
  | 'klipper_restart'
  | 'firmware_restart'
  | 'service_restart'
  | 'service_start'
  | 'service_stop'
  | 'host_reboot'
  | 'host_shutdown'

export interface DevicePowerActionResult {
  ok: boolean
  action: PowerActionType
  service?: string
  duration_ms: number
}

export interface GcodeExecResult {
  ok: boolean
  script: string
  duration_ms: number
}

export interface GcodePreset {
  id: string
  device_id: string
  name: string
  script: string
  description?: string
  sort_order: number
  created_at: string
  updated_at: string
}

export interface GcodePresetInput {
  device_id: string
  name: string
  script: string
  description?: string
  sort_order?: number
}

export interface DeviceCamera {
  id: string
  name: string
  location?: string
  service?: string
  enabled: boolean
  target_fps?: number
  flip_horizontal: boolean
  flip_vertical: boolean
  rotation: number
  aspect_ratio?: string
  has_stream: boolean
  has_snapshot: boolean
  stream_url?: string
  snapshot_url?: string
  source_url?: string
}

export interface DeviceCamerasState {
  device_id: string
  endpoint?: string
  reachable: boolean
  auth_required?: boolean
  error?: string
  cameras: DeviceCamera[]
}
