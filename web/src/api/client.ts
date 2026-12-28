import type {
  AuditRecord,
  ControlLeaseSummary,
  DeviceCamera,
  DeviceCamerasState,
  DeviceInput,
  DevicePowerActionResult,
  DevicePowerOverview,
  DeviceStatus,
  DeviceLogFile,
  DeviceView,
  DefaultCredentialsConfig,
  DefaultCredentialsImpact,
  DefaultCredentialsInput,
  DiscoveredDeviceRecord,
  DiscoveryConfig,
  DiscoveryServiceStatus,
  GcodeConsoleState,
  GcodeExecResult,
  GcodePreset,
  GcodePresetInput,
  GcodeStoreEntry,
  KnownHostRecord,
  LocalSubnet,
  LogPreviewResult,
  MCPInfo,
  NetworkInterfaceInfo,
  PowerActionType,
  ScanTask,
} from '../types'

export class ApiError extends Error {
  code: string
  status: number
  details?: unknown

  constructor(status: number, code: string, message: string, details?: unknown) {
    super(message)
    this.status = status
    this.code = code
    this.details = details
  }
}

export async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    headers: {
      'Content-Type': 'application/json',
      ...(init?.headers ?? {}),
    },
    ...init,
  })

  const text = await res.text()
  const data = text ? JSON.parse(text) : {}
  if (!res.ok) {
    const errBody = data?.error ?? {}
    throw new ApiError(
      res.status,
      errBody.code || 'http_error',
      errBody.message || `HTTP ${res.status}`,
      errBody.details,
    )
  }
  return data as T
}

export function getTabSessionId(): string {
  const key = 'printer-console-tab-session'
  let val = sessionStorage.getItem(key)
  if (!val) {
    val = `web-${crypto.randomUUID().slice(0, 12)}`
    sessionStorage.setItem(key, val)
  }
  return val
}

export function wsBaseUrl(): string {
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
  return `${proto}//${window.location.host}`
}

export function vncWsUrl(deviceId: string, sessionId: string): string {
  return `${wsBaseUrl()}/ws/v1/vnc/${encodeURIComponent(deviceId)}?session_id=${encodeURIComponent(sessionId)}`
}

export function eventsWsUrl(): string {
  return `${wsBaseUrl()}/ws/v1/events`
}

export function terminalWsUrl(deviceId: string, sessionId: string, cols?: number, rows?: number): string {
  const params = new URLSearchParams({ session_id: sessionId })
  if (cols && cols > 0) params.set('cols', String(Math.floor(cols)))
  if (rows && rows > 0) params.set('rows', String(Math.floor(rows)))
  return `${wsBaseUrl()}/ws/v1/devices/${encodeURIComponent(deviceId)}/terminal?${params.toString()}`
}

export function cameraStreamUrl(deviceId: string, camId?: string): string {
  const params = new URLSearchParams()
  if (camId) params.set('cam', camId)
  const qs = params.toString()
  return `/api/v1/devices/${encodeURIComponent(deviceId)}/camera/stream${qs ? `?${qs}` : ''}`
}

export function cameraSnapshotUrl(deviceId: string, camId?: string, download = false): string {
  const params = new URLSearchParams()
  if (camId) params.set('cam', camId)
  if (download) params.set('download', '1')
  const qs = params.toString()
  return `/api/v1/devices/${encodeURIComponent(deviceId)}/camera/snapshot${qs ? `?${qs}` : ''}`
}

export interface UpdateInfo {
  current: string
  latest: string
  available: boolean
  notes: string
  size: number
  checked_at?: string
  auto_check?: boolean
}

export interface UpdateProgress {
  current: string
  executable: string
  stage: 'idle' | 'checking' | 'downloading' | 'verifying' | 'installing' | 'restarting' | 'failed'
  downloaded: number
  total: number
}

export const api = {
  checkUpdate: () => request<UpdateInfo>('/api/v1/update'),
  getCachedUpdate: () => request<UpdateInfo>('/api/v1/update?cached=1'),
  setUpdateAutoCheck: (autoCheck: boolean) =>
    request<{ auto_check: boolean }>('/api/v1/update', {
      method: 'PATCH',
      body: JSON.stringify({ auto_check: autoCheck }),
    }),
  updateProgress: (signal?: AbortSignal) => request<UpdateProgress>('/api/v1/update?progress=1', { signal }),
  installUpdate: (version: string) =>
    request('/api/v1/update', { method: 'POST', headers: { 'X-PrinterConsole-Update': version } }),
  listDevices: () => request<{ devices: DeviceView[] }>('/api/v1/devices'),
  createDevice: (input: DeviceInput) =>
    request<DeviceView>('/api/v1/devices', { method: 'POST', body: JSON.stringify(input) }),
  updateDevice: (id: string, input: DeviceInput) =>
    request<DeviceView>(`/api/v1/devices/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify(input) }),
  deleteDevice: (id: string) =>
    request<{ deleted: boolean }>(`/api/v1/devices/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  testDevice: (id: string) =>
    request<{ status: DeviceStatus; ok: boolean; error?: string }>(`/api/v1/devices/${encodeURIComponent(id)}/test`, {
      method: 'POST',
    }),
  connectDevice: (id: string) =>
    request<{ status: DeviceStatus }>(`/api/v1/devices/${encodeURIComponent(id)}/connect`, { method: 'POST' }),
  disconnectDevice: (id: string, sessionId = '') =>
    request<{ status: DeviceStatus }>(`/api/v1/devices/${encodeURIComponent(id)}/disconnect`, {
      method: 'POST',
      body: JSON.stringify({ session_id: sessionId }),
    }),

  getVncStatus: (id: string) => request(`/api/v1/devices/${encodeURIComponent(id)}/vnc/status`),
  installVnc: (id: string, authorized: boolean, sudoPassword: string, asyncInstall = true) =>
    request<{ status: DeviceStatus; async?: boolean }>(`/api/v1/devices/${encodeURIComponent(id)}/vnc/install`, {
      method: 'POST',
      body: JSON.stringify({ authorized, sudo_password: sudoPassword, async: asyncInstall }),
    }),
  startVnc: (id: string) =>
    request<{ status: DeviceStatus }>(`/api/v1/devices/${encodeURIComponent(id)}/vnc/start`, { method: 'POST' }),
  restartVnc: (id: string) =>
    request<{ status: DeviceStatus }>(`/api/v1/devices/${encodeURIComponent(id)}/vnc/restart`, { method: 'POST' }),

  acquireControl: (id: string, sessionId: string, takeover = false) =>
    request<{ lease: ControlLeaseSummary }>(`/api/v1/devices/${encodeURIComponent(id)}/control/acquire`, {
      method: 'POST',
      body: JSON.stringify({ session_id: sessionId, client_id: 'web-console', takeover }),
    }),
  releaseControl: (id: string, sessionId: string, leaseId = '') =>
    request<{ released: boolean }>(`/api/v1/devices/${encodeURIComponent(id)}/control/release`, {
      method: 'POST',
      body: JSON.stringify({ session_id: sessionId, lease_id: leaseId }),
    }),
  renewControl: (id: string, sessionId: string, leaseId = '') =>
    request<{ lease: ControlLeaseSummary }>(`/api/v1/devices/${encodeURIComponent(id)}/control/renew`, {
      method: 'POST',
      body: JSON.stringify({ session_id: sessionId, lease_id: leaseId }),
    }),
  revokeControl: (id: string) =>
    request<{ revoked: boolean; status?: DeviceStatus }>(`/api/v1/devices/${encodeURIComponent(id)}/control/revoke`, {
      method: 'POST',
    }),

  listKnownHosts: () => request<{ known_hosts: KnownHostRecord[] }>('/api/v1/ssh/known-hosts'),
  trustHostKey: (rec: Omit<KnownHostRecord, 'trusted_at'>) =>
    request<{ trusted: boolean }>('/api/v1/ssh/known-hosts/trust', { method: 'POST', body: JSON.stringify(rec) }),
  deleteKnownHost: (hostPort: string) =>
    request<{ deleted: boolean }>(`/api/v1/ssh/known-hosts?host_port=${encodeURIComponent(hostPort)}`, {
      method: 'DELETE',
    }),

  listSubnets: () => request<{ subnets: LocalSubnet[] }>('/api/v1/discovery/subnets'),
  startScan: (cidr: string, sshPort: number) =>
    request<ScanTask>('/api/v1/discovery/scan', { method: 'POST', body: JSON.stringify({ cidr, ssh_port: sshPort }) }),
  getScan: (taskId: string) => request<ScanTask>(`/api/v1/discovery/${encodeURIComponent(taskId)}`),
  cancelScan: (taskId: string) =>
    request<{ cancelled: boolean }>(`/api/v1/discovery/${encodeURIComponent(taskId)}`, { method: 'DELETE' }),

  getDiscoveryStatus: () => request<DiscoveryServiceStatus>('/api/v1/discovery/status'),
  listDiscoveredDevices: () =>
    request<{ devices: DiscoveredDeviceRecord[]; status: DiscoveryServiceStatus }>('/api/v1/discovery/devices'),
  listDiscoveryInterfaces: () =>
    request<{ interfaces: NetworkInterfaceInfo[] }>('/api/v1/discovery/interfaces'),
  refreshDiscovery: () =>
    request<{ refreshing: boolean; status: DiscoveryServiceStatus }>('/api/v1/discovery/refresh', { method: 'POST' }),
  getDiscoveryConfig: () => request<DiscoveryConfig>('/api/v1/discovery/config'),
  updateDiscoveryConfig: (cfg: DiscoveryConfig) =>
    request<DiscoveryConfig>('/api/v1/discovery/config', { method: 'PUT', body: JSON.stringify(cfg) }),
  authorizeDiscoveredDevice: (discoveryId: string, overrides?: Partial<DeviceInput>) =>
    request<DeviceView>(`/api/v1/discovery/devices/${encodeURIComponent(discoveryId)}/authorize`, {
      method: 'POST',
      body: JSON.stringify(overrides ?? {}),
    }),
  updateDiscoveredDeviceAddress: (discoveryId: string, targetDeviceId: string) =>
    request<DeviceView>(`/api/v1/discovery/devices/${encodeURIComponent(discoveryId)}/update-address`, {
      method: 'POST',
      body: JSON.stringify({ target_device_id: targetDeviceId }),
    }),
  refreshDeviceAddress: (deviceId: string) =>
    request<{ device: DeviceView; discovered: DiscoveredDeviceRecord }>(
      `/api/v1/devices/${encodeURIComponent(deviceId)}/refresh-address`,
      { method: 'POST' },
    ),

  listAudit: (
    deviceIdOrParams:
      | string
      | {
          device_id?: string
          actor_type?: string
          result?: string
          action?: string
          q?: string
          page?: number
          page_size?: number
        } = '',
    limit = 100,
  ) => {
    const params = new URLSearchParams()
    if (typeof deviceIdOrParams === 'string') {
      if (deviceIdOrParams) params.set('device_id', deviceIdOrParams)
      params.set('limit', String(limit))
    } else {
      if (deviceIdOrParams.device_id) params.set('device_id', deviceIdOrParams.device_id)
      if (deviceIdOrParams.actor_type) params.set('actor_type', deviceIdOrParams.actor_type)
      if (deviceIdOrParams.result) params.set('result', deviceIdOrParams.result)
      if (deviceIdOrParams.action) params.set('action', deviceIdOrParams.action)
      if (deviceIdOrParams.q) params.set('q', deviceIdOrParams.q)
      if (deviceIdOrParams.page) params.set('page', String(deviceIdOrParams.page))
      if (deviceIdOrParams.page_size) params.set('page_size', String(deviceIdOrParams.page_size))
    }
    return request<{ audit_logs: AuditRecord[]; total?: number; page?: number; page_size?: number }>(
      `/api/v1/audit?${params.toString()}`,
    )
  },
  exportAuditUrl: (
    filters: { device_id?: string; actor_type?: string; result?: string; q?: string },
    format: 'csv' | 'json' = 'csv',
  ) => {
    const params = new URLSearchParams({ format })
    if (filters.device_id) params.set('device_id', filters.device_id)
    if (filters.actor_type) params.set('actor_type', filters.actor_type)
    if (filters.result) params.set('result', filters.result)
    if (filters.q) params.set('q', filters.q)
    return `/api/v1/audit/export?${params.toString()}`
  },
  getMcpInfo: () => request<MCPInfo>('/api/v1/settings/mcp'),
  revealMcpToken: () => request<{ token: string }>('/api/v1/settings/mcp/reveal', { method: 'POST' }),
  rotateMcpToken: () => request<MCPInfo>('/api/v1/settings/mcp/rotate', { method: 'POST' }),
  revokeMcpToken: () => request<MCPInfo>('/api/v1/settings/mcp/revoke', { method: 'POST' }),
  getDefaultCredentials: () => request<DefaultCredentialsConfig>('/api/v1/settings/credentials'),
  getDefaultCredentialsImpact: () => request<DefaultCredentialsImpact>('/api/v1/settings/credentials/impact'),
  updateDefaultCredentials: (input: DefaultCredentialsInput) =>
    request<DefaultCredentialsConfig>('/api/v1/settings/credentials', {
      method: 'PUT',
      body: JSON.stringify(input),
    }),

  listDeviceLogs: (id: string, opts?: { signal?: AbortSignal }) =>
    request<{ files: DeviceLogFile[]; export_scopes: string[] }>(
      `/api/v1/devices/${encodeURIComponent(id)}/logs`,
      { signal: opts?.signal },
    ),
  exportDeviceLogsUrl: (id: string, scope: 'full' | 'recent' | 'logs_only' = 'full') =>
    `/api/v1/devices/${encodeURIComponent(id)}/logs/export?scope=${encodeURIComponent(scope)}`,
  downloadDeviceLogFileUrl: (id: string, relPath: string) =>
    `/api/v1/devices/${encodeURIComponent(id)}/logs/file?path=${encodeURIComponent(relPath)}`,
  previewDeviceLogFile: (
    id: string,
    relPath: string,
    opts?: { tailLines?: number; maxBytes?: number; signal?: AbortSignal },
  ) => {
    const params = new URLSearchParams({ path: relPath })
    if (opts?.tailLines) params.set('tail_lines', String(opts.tailLines))
    if (opts?.maxBytes) params.set('max_bytes', String(opts.maxBytes))
    return request<LogPreviewResult>(
      `/api/v1/devices/${encodeURIComponent(id)}/logs/preview?${params.toString()}`,
      { signal: opts?.signal },
    )
  },
  updateMcpEnabled: (enabled: boolean) =>
    request<MCPInfo>('/api/v1/settings/mcp', {
      method: 'PUT',
      body: JSON.stringify({ enabled }),
    }),

  getGcodeConsole: (id: string) =>
    request<GcodeConsoleState>(`/api/v1/devices/${encodeURIComponent(id)}/gcode/console`),
  getGcodeStore: (id: string, count = 120) =>
    request<{ store: GcodeStoreEntry[] }>(`/api/v1/devices/${encodeURIComponent(id)}/gcode/store?count=${count}`),
  executeGcode: (id: string, script: string) =>
    request<GcodeExecResult>(`/api/v1/devices/${encodeURIComponent(id)}/gcode/execute`, {
      method: 'POST',
      body: JSON.stringify({ script, client_id: 'web-console' }),
    }),
  emergencyStopGcode: (id: string) =>
    request<{ ok: boolean }>(`/api/v1/devices/${encodeURIComponent(id)}/gcode/emergency-stop`, {
      method: 'POST',
      body: JSON.stringify({ confirmed: true, client_id: 'web-console' }),
    }),
  getDevicePowerOverview: (id: string) =>
    request<DevicePowerOverview>(`/api/v1/devices/${encodeURIComponent(id)}/power/overview`),
  executeDevicePowerAction: (id: string, action: PowerActionType, service = '') =>
    request<DevicePowerActionResult>(`/api/v1/devices/${encodeURIComponent(id)}/power/action`, {
      method: 'POST',
      body: JSON.stringify({
        action,
        service: service || undefined,
        confirmed: true,
        client_id: 'web-console',
      }),
    }),

  listGcodePresets: (deviceId = '') => {
    const query = deviceId ? `?device_id=${encodeURIComponent(deviceId)}` : ''
    return request<{ presets: GcodePreset[] }>(`/api/v1/gcode/presets${query}`)
  },
  createGcodePreset: (input: GcodePresetInput) =>
    request<GcodePreset>('/api/v1/gcode/presets', {
      method: 'POST',
      body: JSON.stringify(input),
    }),
  updateGcodePreset: (id: string, input: GcodePresetInput) =>
    request<GcodePreset>(`/api/v1/gcode/presets/${encodeURIComponent(id)}`, {
      method: 'PUT',
      body: JSON.stringify(input),
    }),
  deleteGcodePreset: (id: string) =>
    request<{ deleted: boolean }>(`/api/v1/gcode/presets/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),
  getDeviceCameras: (deviceId: string, opts?: { signal?: AbortSignal }) =>
    request<DeviceCamerasState>(`/api/v1/devices/${encodeURIComponent(deviceId)}/cameras`, {
      signal: opts?.signal,
    }),
}

export interface DownloadProgress {
  loadedBytes: number
  totalBytes: number
  percent: number
}

/**
 * Downloads a remote file via fetch + ReadableStream + Blob directly inside the active
 * page so the browser never flashes or hangs an empty _blank tab while archiving logs.
 */
export async function downloadFileWithProgress(
  url: string,
  fallbackFilename: string,
  onProgress?: (prog: DownloadProgress) => void,
): Promise<string> {
  const res = await fetch(url)
  if (!res.ok) {
    let msg = `HTTP ${res.status}`
    try {
      const data = await res.json()
      if (data?.error?.message) msg = data.error.message
    } catch {
      // ignore non-JSON body
    }
    throw new Error(msg)
  }

  let filename = fallbackFilename
  const disp = res.headers.get('Content-Disposition') || ''
  const match = disp.match(/filename\*?=(?:UTF-8''|")?([^";\r\n]+)"?/i)
  if (match?.[1]) {
    filename = decodeURIComponent(match[1].replace(/"/g, '').trim())
  }

  const totalBytes = Number(res.headers.get('Content-Length') || 0)
  let blob: Blob
  if (res.body && typeof res.body.getReader === 'function') {
    const reader = res.body.getReader()
    const chunks: Uint8Array[] = []
    let loadedBytes = 0
    while (true) {
      const { done, value } = await reader.read()
      if (done) break
      if (value) {
        chunks.push(value)
        loadedBytes += value.byteLength
        const percent = totalBytes > 0 ? Math.min(99, Math.round((loadedBytes / totalBytes) * 100)) : 50
        onProgress?.({ loadedBytes, totalBytes, percent })
      }
    }
    onProgress?.({ loadedBytes, totalBytes: totalBytes || loadedBytes, percent: 100 })
    blob = new Blob(chunks as BlobPart[], { type: res.headers.get('Content-Type') || 'application/octet-stream' })
  } else {
    blob = await res.blob()
    onProgress?.({ loadedBytes: blob.size, totalBytes: blob.size, percent: 100 })
  }

  const objectUrl = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = objectUrl
  a.download = filename
  a.style.display = 'none'
  document.body.appendChild(a)
  a.click()
  window.setTimeout(() => {
    document.body.removeChild(a)
    URL.revokeObjectURL(objectUrl)
  }, 1500)
  return filename
}
