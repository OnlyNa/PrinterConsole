import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { createApp, nextTick, reactive, ref } from 'vue'
import { ApiError, api, terminalWsUrl } from '../api/client'
import App from '../App.vue'
import AuthMethodSelector from '../components/AuthMethodSelector.vue'
import AuditView from '../views/AuditView.vue'
import DeviceTerminalPanel from '../components/DeviceTerminalPanel.vue'
import ControlView from '../views/ControlView.vue'
import DiscoveryDrawer from '../components/DiscoveryDrawer.vue'
import DiscoveryModal from '../components/DiscoveryModal.vue'
import DeviceFormModal from '../components/DeviceFormModal.vue'
import LogExportDrawer from '../components/LogExportDrawer.vue'
import PrinterCard from '../components/PrinterCard.vue'
import SettingsView from '../views/SettingsView.vue'
import DevicesView from '../views/DevicesView.vue'
import OverviewView from '../views/OverviewView.vue'
import { useConsoleStore } from '../stores/console'
import { getAiModeMeta, getDeviceStatusMeta } from '../utils/statusMeta'
import type { DeviceView, DiscoveredDeviceRecord, DiscoveryServiceStatus } from '../types'

vi.mock('@novnc/novnc', () => ({
  default: class extends EventTarget {
    blur() {}
    focus() {}
    disconnect() {}
  },
}))

const termInstances: Array<{
  cols: number
  rows: number
  options: Record<string, any>
  writes: Array<string | Uint8Array>
  cleared: number
  resetCount: number
  disposed: number
  focused: number
  emitData: (data: string) => void
}> = []

vi.mock('@xterm/xterm', () => ({
  Terminal: class {
    cols = 80
    rows = 24
    options: Record<string, any>
    writes: Array<string | Uint8Array> = []
    cleared = 0
    resetCount = 0
    disposed = 0
    focused = 0
    private dataHandlers: Array<(data: string) => void> = []

    constructor(opts: Record<string, any> = {}) {
      this.options = { ...opts }
      termInstances.push(this)
    }
    loadAddon() {}
    open() {}
    attachCustomKeyEventHandler() {}
    onData(cb: (data: string) => void) {
      this.dataHandlers.push(cb)
      return { dispose() {} }
    }
    emitData(data: string) {
      for (const cb of this.dataHandlers) cb(data)
    }
    write(data: string | Uint8Array) {
      this.writes.push(data)
    }
    clear() {
      this.cleared++
    }
    reset() {
      this.resetCount++
    }
    focus() {
      this.focused++
    }
    hasSelection() {
      return false
    }
    getSelection() {
      return ''
    }
    clearSelection() {}
    dispose() {
      this.disposed++
    }
  },
}))

vi.mock('@xterm/addon-fit', () => ({
  FitAddon: class {
    fit() {}
  },
}))

function makeView(id: string, name: string, group = 'SK3', aiMode: 'DISABLED' | 'READ_ONLY' | 'INTERACTIVE' = 'READ_ONLY'): DeviceView {
  return {
    device: {
      id,
      name,
      host: `192.168.110.${id.slice(-1)}`,
      ssh_port: 22,
      ssh_user: 'anisoprint',
      auth_type: 'key',
      ssh_key_path: '',
      has_credential: false,
      vnc_port: 5900,
      x11_display: ':0',
      xauthority_path: '/home/anisoprint/.Xauthority',
      use_noxdamage: true,
      group_name: group,
      notes: '',
      sort_order: 0,
      ai_mode: aiMode,
      auto_connect: true,
      created_at: new Date().toISOString(),
      updated_at: new Date().toISOString(),
    },
    status: {
      device_id: id,
      reachability: 'ONLINE',
      ssh_state: 'CONNECTED',
      vnc_state: 'VNC_READY',
      stream_state: 'IDLE',
      control_mode: 'READ_ONLY',
      summary_status: 'VNC_READY',
      active_web_streams: 0,
      has_ai_session: false,
      updated_at: new Date().toISOString(),
    },
  }
}

describe('console store', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    localStorage.clear()
    sessionStorage.clear()
    vi.restoreAllMocks()
  })

  it('filters devices by group and search query', () => {
    const store = useConsoleStore()
    store.devices = [
      makeView('dev-1', 'SK3-Alpha', 'Lab-A'),
      makeView('dev-2', 'SK3-Beta', 'Lab-B'),
      makeView('dev-3', 'Proto-Gamma', 'Lab-A'),
    ]

    expect(store.filteredDevices).toHaveLength(3)
    store.selectedGroup = 'Lab-A'
    expect(store.filteredDevices.map((d) => d.device.id)).toEqual(['dev-1', 'dev-3'])

    store.searchQuery = 'gamma'
    expect(store.filteredDevices.map((d) => d.device.id)).toEqual(['dev-3'])
  })

  it('persists theme and grid columns', () => {
    const store = useConsoleStore()
    store.setTheme('light')
    store.setGridCols(3)
    expect(store.theme).toBe('light')
    expect(store.gridCols).toBe(3)
    expect(localStorage.getItem('pc-theme')).toBe('light')
    expect(localStorage.getItem('pc-grid-cols')).toBe('3')
  })

  it('keeps preview screens mounted across navigation but removes disconnected streams', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    vi.spyOn(store, 'refreshDevices').mockResolvedValue()
    vi.spyOn(store, 'startEvents').mockImplementation(() => {})
    store.devices = [makeView('dev-1', 'SK3-01'), makeView('dev-2', 'SK3-02')]
    store.desiredStreams = { 'dev-1': true, 'dev-2': true }
    const host = document.createElement('div')
    const app = createApp(App).use(pinia)
    app.mount(host)
    try {
      const screens = host.querySelectorAll('.vnc-stage')
      expect(screens).toHaveLength(2)
      store.nav = 'devices'
      await nextTick()
      expect(host.contains(screens[0])).toBe(true)
      store.desiredStreams['dev-2'] = false
      store.nav = 'overview'
      await nextTick()
      expect(host.querySelector('.vnc-stage')).toBe(screens[0])
      expect(host.querySelectorAll('.vnc-stage')).toHaveLength(1)
    } finally {
      app.unmount()
    }
  })

  it('pauses hidden overview preview streams after staying away on another nav tab and resumes on return', async () => {
    vi.useFakeTimers()
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    vi.spyOn(store, 'refreshDevices').mockResolvedValue()
    vi.spyOn(store, 'startEvents').mockImplementation(() => {})
    store.devices = [makeView('dev-1', 'SK3-01')]
    store.desiredStreams = { 'dev-1': true }
    const host = document.createElement('div')
    const app = createApp(App).use(pinia)
    app.mount(host)
    try {
      await nextTick()
      expect(host.querySelectorAll('.overview-wrap .vnc-stage')).toHaveLength(1)

      // Immediately after switching to devices, preview stays warm briefly.
      store.nav = 'devices'
      await nextTick()
      expect(host.querySelectorAll('.overview-wrap .vnc-stage')).toHaveLength(1)

      // After staying away past the grace period, background VNC streams pause.
      vi.advanceTimersByTime(21_000)
      await nextTick()
      expect(host.querySelectorAll('.overview-wrap .vnc-stage')).toHaveLength(0)

      // Returning to overview resumes immediately.
      store.nav = 'overview'
      await nextTick()
      expect(host.querySelectorAll('.overview-wrap .vnc-stage')).toHaveLength(1)
    } finally {
      app.unmount()
      vi.useRealTimers()
    }
  })

  it('tracks unmanaged discovered devices and offline counts', () => {
    const store = useConsoleStore()
    const v1 = makeView('dev-1', 'SK3-1')
    v1.status.reachability = 'OFFLINE'
    store.devices = [v1]
    store.discoveredDevices = [
      {
        discovery_id: 'mdns:sk3-new',
        service_name: 'sk3-new',
        hostname: 'sk3-new',
        primary_ip: '192.168.110.201',
        ipv4_addresses: ['192.168.110.201'],
        ipv6_addresses: [],
        port: 7125,
        discovery_source: 'moonraker_mdns',
        moonraker_reachable: true,
        moonraker_auth_required: false,
        discovery_state: 'DISCOVERED',
        network_state: 'ONLINE',
        identity_conflict: false,
        ttl: 120,
        first_seen: new Date().toISOString(),
        last_seen: new Date().toISOString(),
      },
      {
        discovery_id: 'mdns:sk3-1',
        service_name: 'sk3-1',
        hostname: 'sk3-1',
        primary_ip: '192.168.110.1',
        ipv4_addresses: ['192.168.110.1'],
        ipv6_addresses: [],
        port: 7125,
        discovery_source: 'moonraker_mdns',
        moonraker_reachable: true,
        moonraker_auth_required: false,
        discovery_state: 'DISCOVERED',
        network_state: 'ONLINE',
        managed_device_id: 'dev-1',
        identity_conflict: false,
        ttl: 120,
        first_seen: new Date().toISOString(),
        last_seen: new Date().toISOString(),
      },
    ]

    expect(store.offlineCount).toBe(1)
    expect(store.unmanagedDiscovered.map((d) => d.discovery_id)).toEqual(['mdns:sk3-new'])
  })

  it('auto-restores remembered streams unless manually disconnected', () => {
    const store1 = useConsoleStore()
    const v1 = makeView('dev-1', 'SK3-01')
    v1.device.auto_connect = false
    store1.devices = [v1]
    store1.openDeviceControl('dev-1')
    expect(localStorage.getItem('pc-remembered-streams')).toContain('dev-1')

    // Simulate reload into a fresh Pinia store: VNC_READY auto-enables desiredStreams
    setActivePinia(createPinia())
    const store2 = useConsoleStore()
    store2.devices = [makeView('dev-1', 'SK3-01')]
    store2.applyStatus({ ...v1.status, vnc_state: 'VNC_READY', summary_status: 'VNC_READY' })
    expect(store2.desiredStreams['dev-1']).toBe(true)

    // Manual disconnect suppresses auto-stream until reconnected
    store2.disconnectStream('dev-1')
    expect(store2.desiredStreams['dev-1']).toBe(false)
    expect(store2.isManualDisconnected('dev-1')).toBe(true)
    expect(store2.isAutoStreamTarget(store2.devices[0])).toBe(false)
    store2.applyStatus({ ...v1.status, vnc_state: 'VNC_READY', summary_status: 'VNC_READY' })
    expect(store2.desiredStreams['dev-1']).toBe(false)
  })

  it('syncs control lease status immediately on acquire and release', async () => {
    const store = useConsoleStore()
    store.devices = [makeView('dev-1', 'SK3-01')]
    vi.spyOn(api, 'acquireControl').mockResolvedValue({
      lease: {
        lease_id: 'lease-123',
        owner_type: 'web',
        client_id: 'web-operator',
        acquired_at: new Date().toISOString(),
        expires_at: new Date(Date.now() + 60000).toISOString(),
      },
    })
    vi.spyOn(api, 'releaseControl').mockResolvedValue({ released: true })

    await store.acquireControl('dev-1')
    expect(store.heldLeases['dev-1']).toBe('lease-123')
    expect(store.devices[0].status.control_mode).toBe('WEB_CONTROL')
    expect(store.devices[0].status.control_lease?.lease_id).toBe('lease-123')

    await store.releaseControl('dev-1')
    expect(store.heldLeases['dev-1']).toBeUndefined()
    expect(store.devices[0].status.control_mode).toBe('READ_ONLY')
  })

  it('builds terminal WebSocket URL and streams PTY input/output with presets', async () => {
    expect(terminalWsUrl('dev-1', 'web-abc')).toMatch(/\/ws\/v1\/devices\/dev-1\/terminal\?session_id=web-abc$/)
    expect(terminalWsUrl('dev-1', 'web-abc', 100, 30)).toContain('cols=100')
    expect(terminalWsUrl('dev-1', 'web-abc', 100, 30)).toContain('rows=30')

    termInstances.length = 0
    const sent: string[] = []
    let latestSocket: any = null
    class MockWebSocket {
      static OPEN = 1
      static CONNECTING = 0
      readyState = 1
      binaryType = 'blob'
      onmessage: ((ev: MessageEvent) => void) | null = null
      onerror: (() => void) | null = null
      onclose: (() => void) | null = null
      constructor(public url: string) {
        latestSocket = this
      }
      send(data: string) {
        sent.push(data)
      }
      close() {
        this.readyState = 3
      }
    }
    vi.stubGlobal('WebSocket', MockWebSocket)

    const host = document.createElement('div')
    document.body.appendChild(host)
    const pinia = createPinia()
    setActivePinia(pinia)
    const view = makeView('dev-term', 'SK3-Term')
    const app = createApp(DeviceTerminalPanel, { devView: view, sessionId: 'tab-1' })
    app.use(pinia)
    app.mount(host)

    const term = termInstances[termInstances.length - 1]
    expect(term).toBeTruthy()
    expect(latestSocket.binaryType).toBe('arraybuffer')

    latestSocket.onmessage({
      data: JSON.stringify({ type: 'ready', ssh_user: 'anisoprint', host: '192.168.110.1' }),
    })
    await nextTick()

    expect(host.textContent).toContain('已连接')
    // Initial size sync after ready
    expect(sent.some((raw) => JSON.parse(raw).type === 'resize')).toBe(true)

    // Binary PTY output goes directly to xterm.write(Uint8Array)
    const sample = new TextEncoder().encode('anisoprint@host:~$ ')
    latestSocket.onmessage({ data: sample.buffer })
    expect(term.writes.some((w) => w instanceof Uint8Array && new TextDecoder().decode(w) === 'anisoprint@host:~$ ')).toBe(true)

    // Interactive keyboard input forwards over WS
    sent.length = 0
    term.emitData('ls -la\r')
    expect(sent).toHaveLength(1)
    expect(JSON.parse(sent[0])).toEqual({ type: 'input', data: 'ls -la\r' })

    // Normal preset click appends CR; Shift+click inserts command without CR
    const dfBtn = Array.from(host.querySelectorAll('.preset-chip')).find((b) =>
      b.textContent?.includes('磁盘空间'),
    ) as HTMLButtonElement
    dfBtn.click()
    expect(JSON.parse(sent[1])).toEqual({ type: 'input', data: 'df -h\r' })

    const logBtn = Array.from(host.querySelectorAll('.preset-chip')).find((b) =>
      b.textContent?.includes('系统日志'),
    ) as HTMLButtonElement
    logBtn.dispatchEvent(new MouseEvent('click', { bubbles: true, shiftKey: true }))
    expect(JSON.parse(sent[2])).toEqual({ type: 'input', data: 'journalctl -n 50 --no-pager' })

    // Remote shell exit marks status closed
    latestSocket.onmessage({ data: JSON.stringify({ type: 'exit', exit_code: 0 }) })
    await nextTick()
    expect(host.textContent).toContain('已断开')

    app.unmount()
    expect(term.disposed).toBe(1)
    host.remove()
    vi.unstubAllGlobals()
  })

  it('scopes batch disconnect without poisoning manualDisconnected unless requested, and skips offline/streaming on reconnect', async () => {
    const store = useConsoleStore()
    const d1 = makeView('dev-1', 'SK3-01')
    d1.status.reachability = 'ONLINE'
    d1.status.stream_state = 'IDLE'
    const d2 = makeView('dev-2', 'SK3-02')
    d2.status.reachability = 'ONLINE'
    d2.status.stream_state = 'STREAMING'
    const d3 = makeView('dev-3', 'SK3-03')
    d3.status.reachability = 'OFFLINE'
    d3.status.stream_state = 'IDLE'
    store.devices = [d1, d2, d3]
    store.desiredStreams = { 'dev-1': true, 'dev-2': true, 'dev-3': true }

    const disconnectSpy = vi.spyOn(api, 'disconnectDevice').mockResolvedValue({ status: d1.status })
    const connectSpy = vi.spyOn(api, 'connectDevice').mockResolvedValue({ status: { ...d1.status, stream_state: 'CONNECTING' } })

    // Page-only temporary disconnect: only disconnects dev-1, keeps dev-2 active and does not write pc-manual-disconnected
    await store.disconnectDevices(['dev-1'], { persistManualDisconnect: false })
    expect(disconnectSpy).toHaveBeenCalledWith('dev-1', expect.any(String))
    expect(store.desiredStreams['dev-1']).toBe(false)
    expect(store.desiredStreams['dev-2']).toBe(true)
    expect(store.isManualDisconnected('dev-1')).toBe(false)

    // Persistent manual disconnect writes manualDisconnected
    await store.disconnectDevices(['dev-1'], { persistManualDisconnect: true })
    expect(store.isManualDisconnected('dev-1')).toBe(true)

    // Reconnect plan skips dev-2 (already STREAMING) and dev-3 (OFFLINE), only connects dev-1
    const res = await store.reconnectDevices(['dev-1', 'dev-2', 'dev-3'])
    expect(res.attempted).toBe(1)
    expect(res.skippedStreaming).toBe(1)
    expect(res.skippedOffline).toBe(1)
    expect(connectSpy).toHaveBeenCalledTimes(1)
    expect(connectSpy).toHaveBeenCalledWith('dev-1')
  })

  it('defaults default-credentials sync_mode to new_only and masks MCP token in all previews', async () => {
    vi.spyOn(api, 'getMcpInfo').mockResolvedValue({
      enabled: true,
      endpoint: '/mcp',
      token_masked: 'sec-12••••••••••••7890',
      has_token: true,
      header_name: 'Authorization',
      header_hint: 'Bearer <token>',
    })
    vi.spyOn(api, 'revealMcpToken').mockResolvedValue({ token: 'sec-1234567890-real-7890' })
    vi.spyOn(api, 'listKnownHosts').mockResolvedValue({ known_hosts: [] })
    vi.spyOn(api, 'getDiscoveryConfig').mockResolvedValue({
      enabled: true,
      auto_connect_authorized: true,
      selected_interfaces: [],
      initial_window_sec: 5,
      query_interval_sec: 15,
      http_probe_timeout_sec: 3,
      health_check_interval_sec: 10,
      failure_threshold: 3,
      max_concurrent_health_checks: 4,
      max_concurrent_ssh: 4,
      max_concurrent_auto_vnc: 4,
    })
    vi.spyOn(api, 'listDiscoveryInterfaces').mockResolvedValue({ interfaces: [] })
    vi.spyOn(api, 'getDiscoveryStatus').mockResolvedValue({
      running: true,
      enabled: true,
      auto_connect_authorized: true,
      active_interfaces: [],
      discovered_total: 0,
      unmanaged_count: 0,
      conflict_count: 0,
    })
    const credCfg = {
      ssh_port: 22,
      ssh_user: 'anisoprint',
      auth_type: 'key' as const,
      ssh_key_path: '',
      has_password: false,
      vnc_port: 5900,
      x11_display: ':0',
      xauthority_path: '/home/anisoprint/.Xauthority',
      use_as_sudo: true,
    }
    vi.spyOn(api, 'getDefaultCredentials').mockResolvedValue(credCfg)
    vi.spyOn(api, 'getDefaultCredentialsImpact').mockResolvedValue({
      total_devices: 2,
      inherited_devices: 2,
      active_ssh_count: 1,
      active_streaming_count: 1,
      auth_failed_count: 0,
      active_streaming_names: ['SK3-01'],
    })
    const updateSpy = vi.spyOn(api, 'updateDefaultCredentials').mockResolvedValue(credCfg)
    vi.spyOn(api, 'listDevices').mockResolvedValue({ devices: [] })
    vi.spyOn(api, 'listDiscoveredDevices').mockResolvedValue({
      devices: [],
      status: {
        running: true,
        enabled: true,
        auto_connect_authorized: true,
        active_interfaces: [],
        discovered_total: 0,
        unmanaged_count: 0,
        conflict_count: 0,
      },
    })

    const host = document.createElement('div')
    document.body.appendChild(host)
    const pinia = createPinia()
    setActivePinia(pinia)
    const { NMessageProvider } = await import('naive-ui')
    const Wrapper = {
      components: { NMessageProvider, SettingsView },
      template: '<NMessageProvider><SettingsView /></NMessageProvider>',
    }
    const app = createApp(Wrapper)
    app.use(pinia)
    app.mount(host)

    await new Promise((r) => setTimeout(r, 30))
    await nextTick()

    expect(host.textContent).toContain('仅用于新增设备')
    expect(host.textContent).toContain('正在传输画面 1 路')
    expect(host.textContent).toContain('<MCP_TOKEN>')
    expect(host.textContent).not.toContain('sec-1234567890-real-7890')

    const saveBtn = Array.from(host.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('保存全局默认凭据'),
    ) as HTMLButtonElement
    expect(saveBtn).toBeTruthy()
    saveBtn.click()
    await new Promise((r) => setTimeout(r, 20))

    expect(updateSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        sync_mode: 'new_only',
        apply_to_existing: false,
      }),
    )

    app.unmount()
    host.remove()
  })

  it('unifies stopAIControl (read-only) vs takeoverControl (server-confirmed web control)', async () => {
    const store = useConsoleStore()
    const v = makeView('dev-ctrl', 'SK3-Ctrl', 'SK3', 'INTERACTIVE')
    v.status.control_mode = 'AI_CONTROL'
    v.status.has_ai_session = true
    v.status.control_lease = {
      lease_id: 'ai-lease-1',
      owner_type: 'mcp',
      owner_session_id: 'mcp:agent-1',
      client_id: 'claude',
      acquired_at: new Date().toISOString(),
      expires_at: new Date(Date.now() + 60000).toISOString(),
    }
    store.devices = [v]

    vi.spyOn(api, 'revokeControl').mockResolvedValue({
      revoked: true,
      status: {
        ...v.status,
        control_mode: 'READ_ONLY',
        control_lease: undefined,
        has_ai_session: false,
      },
    })

    // stopAIControl drops to READ_ONLY and never grants web control
    await store.stopAIControl('dev-ctrl')
    expect(store.devices[0].status.control_mode).toBe('READ_ONLY')
    expect(store.isMyControl(store.devices[0].status)).toBe(false)

    // Failed takeover must keep READ_ONLY and not set isMyControl
    vi.spyOn(api, 'acquireControl').mockRejectedValueOnce(new Error('permission denied'))
    await expect(store.takeoverControl('dev-ctrl')).rejects.toThrow('permission denied')
    expect(store.devices[0].status.control_mode).toBe('READ_ONLY')
    expect(store.isMyControl(store.devices[0].status)).toBe(false)

    // Confirmed takeover matching tabSessionId grants web control
    vi.spyOn(api, 'acquireControl').mockResolvedValueOnce({
      lease: {
        lease_id: 'web-lease-2',
        owner_type: 'web',
        owner_session_id: store.tabSessionId,
        client_id: 'web-console',
        acquired_at: new Date().toISOString(),
        expires_at: new Date(Date.now() + 60000).toISOString(),
      },
    })
    await store.takeoverControl('dev-ctrl')
    expect(store.devices[0].status.control_mode).toBe('WEB_CONTROL')
    expect(store.isMyControl(store.devices[0].status)).toBe(true)
  })

  it('resets terminal buffer, closes previous socket, and syncs header on device switch', async () => {
    termInstances.length = 0
    const sockets: any[] = []
    class MockWebSocket {
      static OPEN = 1
      static CONNECTING = 0
      readyState = 1
      binaryType = 'blob'
      onmessage: ((ev: MessageEvent) => void) | null = null
      onerror: (() => void) | null = null
      onclose: (() => void) | null = null
      constructor(public url: string) {
        sockets.push(this)
      }
      send() {}
      close() {
        this.readyState = 3
      }
    }
    vi.stubGlobal('WebSocket', MockWebSocket)

    const host = document.createElement('div')
    document.body.appendChild(host)
    const pinia = createPinia()
    setActivePinia(pinia)

    const v1 = makeView('dev-a', 'East-01')
    v1.device.host = '192.168.10.10'
    const v2 = makeView('dev-b', 'West-02')
    v2.device.host = '192.168.10.20'
    v2.device.ssh_user = 'klipper'

    const currentView = ref(v1)
    const app = createApp({
      components: { DeviceTerminalPanel },
      setup: () => ({ currentView }),
      template: '<DeviceTerminalPanel :dev-view="currentView" session-id="tab-1" />',
    })
    app.use(pinia)
    app.mount(host)

    const term = termInstances[termInstances.length - 1]
    sockets[0].onmessage({
      data: JSON.stringify({ type: 'ready', ssh_user: 'anisoprint', host: '192.168.10.10' }),
    })
    await nextTick()
    expect(host.textContent).toContain('SSH 终端')
    expect(host.textContent).toContain('anisoprint@192.168.10.10')

    // Switch device -> old socket closed, terminal reset, header updates to West-02 endpoint
    currentView.value = v2
    await nextTick()
    expect(sockets[0].readyState).toBe(3)
    expect(sockets).toHaveLength(2)
    expect(term.resetCount).toBe(1)
    expect(host.textContent).toContain('SSH 终端')
    expect(host.textContent).toContain('klipper@192.168.10.20')

    // Clear button clears xterm viewport
    const clearBtn = Array.from(host.querySelectorAll('button')).find((b) =>
      b.textContent?.trim() === '清屏',
    ) as HTMLButtonElement
    expect(clearBtn).toBeTruthy()
    clearBtn.click()
    expect(term.cleared).toBe(1)

    app.unmount()
    host.remove()
    vi.unstubAllGlobals()
  })

  it('detects duplicate device names and preserves config fields on renameDevice', async () => {
    const store = useConsoleStore()
    const d1 = makeView('dev-1', 'anisoprint')
    const d2 = makeView('dev-2', 'anisoprint')
    const d3 = makeView('dev-3', 'East-03')
    store.devices = [d1, d2, d3]

    expect(store.duplicateNameSet.has('anisoprint')).toBe(true)
    expect(store.duplicateNameSet.has('east-03')).toBe(false)

    const updateSpy = vi.spyOn(api, 'updateDevice').mockResolvedValue({
      ...d1,
      device: { ...d1.device, name: '东区-01号机' },
    })

    await store.renameDevice('dev-1', '东区-01号机')
    expect(updateSpy).toHaveBeenCalledWith(
      'dev-1',
      expect.objectContaining({
        name: '东区-01号机',
        host: d1.device.host,
        ssh_port: d1.device.ssh_port,
        vnc_port: d1.device.vnc_port,
      }),
    )
    expect(store.duplicateNameSet.has('anisoprint')).toBe(false)
  })

  it('counts VNC_READY separately from current-window live frames and clears on disconnect', () => {
    const store = useConsoleStore()
    const v1 = makeView('dev-1', 'SK3-01')
    v1.status.reachability = 'ONLINE'
    v1.status.vnc_state = 'VNC_READY'
    v1.status.summary_status = 'VNC_READY'
    v1.status.stream_state = 'STREAMING'

    const v2 = makeView('dev-2', 'SK3-02')
    v2.status.reachability = 'ONLINE'
    v2.status.vnc_state = 'VNC_READY'
    v2.status.summary_status = 'VNC_READY'

    store.devices = [v1, v2]
    // Before local canvas first frame arrives, liveFrameCount must be 0 even if VNC_READY/STREAMING
    expect(store.onlineCount).toBe(2)
    expect(store.vncReadyCount).toBe(2)
    expect(store.liveFrameCount).toBe(0)

    store.setLocalStreamState('dev-1', 'live_frame')
    expect(store.liveFrameCount).toBe(1)
    store.statusFilter = 'streaming'
    expect(store.filteredDevices.map((v) => v.device.id)).toEqual(['dev-1'])

    store.setLocalStreamState('dev-1', 'disconnected')
    expect(store.liveFrameCount).toBe(0)
  })

  it('categorizes and prioritizes attention exceptions with security first and excludes installing', () => {
    const store = useConsoleStore()
    const vAuth = makeView('d-auth', 'AuthFail')
    vAuth.status.summary_status = 'AUTH_FAILED'
    const vUntrusted = makeView('d-untrusted', 'Untrusted')
    vUntrusted.status.summary_status = 'HOST_KEY_UNTRUSTED'
    const vSec = makeView('d-sec', 'Mismatch')
    vSec.status.summary_status = 'HOST_KEY_MISMATCH'
    const vInstalling = makeView('d-inst', 'Installing')
    vInstalling.status.summary_status = 'VNC_INSTALLING'
    const vOffline = makeView('d-off', 'Offline')
    vOffline.status.reachability = 'ONLINE'
    vOffline.status.summary_status = 'OFFLINE'

    store.devices = [vAuth, vUntrusted, vSec, vInstalling, vOffline]
    expect(store.attentionCount).toBe(3)
    expect(store.attentionBreakdown).toEqual({
      total: 3,
      security: 1,
      untrusted: 1,
      vnc_missing: 0,
      auth_failed: 1,
      other: 0,
      installing: 1,
    })
    expect(store.offlineCount).toBe(1)

    store.statusFilter = 'attention'
    expect(store.filteredDevices.map((v) => v.device.id)).toEqual(['d-sec', 'd-untrusted', 'd-auth'])

    store.attentionCategory = 'security'
    expect(store.filteredDevices.map((v) => v.device.id)).toEqual(['d-sec'])
  })

  it('queues multiple host key prompts without overwriting and separates mismatches', () => {
    const store = useConsoleStore()
    store.enqueueHostKeyPrompt(
      {
        deviceId: 'dev-1',
        deviceName: 'SK3-01',
        challenge: {
          host_port: '192.168.1.10:22',
          key_type: 'ssh-ed25519',
          fingerprint_sha256: 'SHA256:aaa',
          public_key_base64: 'AAA',
          mismatch: false,
        },
      },
      true,
    )
    store.enqueueHostKeyPrompt(
      {
        deviceId: 'dev-2',
        deviceName: 'SK3-02',
        challenge: {
          host_port: '192.168.1.11:22',
          key_type: 'ssh-ed25519',
          fingerprint_sha256: 'SHA256:bbb',
          public_key_base64: 'BBB',
          mismatch: false,
        },
      },
      true,
    )
    // Deduplicated queue preserves both devices
    expect(store.hostKeyQueue).toHaveLength(2)
    expect(store.hostKeyPrompt?.deviceId).toBe('dev-1')

    // Skip rotates to dev-2 without dropping dev-1
    store.skipCurrentHostKeyPrompt()
    expect(store.hostKeyPrompt?.deviceId).toBe('dev-2')
    expect(store.hostKeyQueue).toHaveLength(2)

    // Mismatch is tracked separately and prioritized for explicit verification
    store.enqueueHostKeyPrompt(
      {
        deviceId: 'dev-3',
        deviceName: 'SK3-03',
        challenge: {
          host_port: '192.168.1.12:22',
          key_type: 'ssh-ed25519',
          fingerprint_sha256: 'SHA256:new',
          expected_fingerprint: 'SHA256:old',
          public_key_base64: 'CCC',
          mismatch: true,
        },
      },
      true,
    )
    expect(store.hostKeyMismatches).toHaveLength(1)
    expect(store.hostKeyPrompt?.deviceId).toBe('dev-3')

    store.resolveHostKeyPrompt('dev-3')
    expect(store.hostKeyMismatches).toHaveLength(0)
    expect(store.hostKeyPrompt?.deviceId).toBe('dev-2')
  })

  it('debounces search, preserves warm preview VncScreen on filter change, and pauses preview when ControlView opens', async () => {
    vi.useFakeTimers()
    try {
      const pinia = createPinia()
      const store = useConsoleStore(pinia)
      vi.spyOn(store, 'refreshDevices').mockResolvedValue()
      vi.spyOn(store, 'startEvents').mockImplementation(() => {})
      store.devices = [makeView('dev-1', 'Alpha-01'), makeView('dev-2', 'Beta-02')]
      store.desiredStreams = { 'dev-1': true, 'dev-2': true }

      const host = document.createElement('div')
      document.body.appendChild(host)
      const app = createApp(App).use(pinia)
      app.mount(host)
      await nextTick()

      const initialStages = Array.from(host.querySelectorAll('.vnc-stage'))
      expect(initialStages).toHaveLength(2)

      // Typing in search box debounces 250ms and keeps dev-1 warm-mounted (same DOM node!)
      const searchInput = host.querySelector('input[placeholder*="搜索名称"]') as HTMLInputElement
      expect(searchInput).toBeTruthy()
      searchInput.value = 'Beta'
      searchInput.dispatchEvent(new Event('input'))
      await nextTick()
      expect(store.searchQuery).toBe('')

      vi.advanceTimersByTime(260)
      await nextTick()
      expect(store.searchQuery).toBe('Beta')
      expect(host.querySelectorAll('.vnc-stage')).toHaveLength(2)
      expect(host.contains(initialStages[0])).toBe(true)

      // Opening ControlView for dev-2 pauses ALL Overview preview streams immediately (saves bandwidth & main thread)
      store.openDeviceControl('dev-2')
      await nextTick()
      expect(host.querySelectorAll('.overview-wrap .vnc-stage')).toHaveLength(0)
      const activeStages = host.querySelectorAll('.control-stage .vnc-stage')
      expect(activeStages).toHaveLength(1)

      // After 46s idle TTL, warm-hidden dev-1 is also evicted
      vi.advanceTimersByTime(46_000)
      await nextTick()
      expect(host.querySelectorAll('.overview-wrap .vnc-stage')).toHaveLength(0)

      app.unmount()
      host.remove()
    } finally {
      vi.useRealTimers()
    }
  })

  it('shows active filter range and clear-filters button on DevicesView', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    store.devices = [makeView('dev-1', 'East-01', 'Lab-A'), makeView('dev-2', 'West-02', 'Lab-B')]
    store.selectedGroup = 'Lab-A'
    store.searchQuery = 'East'

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, DevicesView },
      template: '<NMessageProvider><DevicesView /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()

    expect(host.textContent).toContain('显示 1 / 1 台')
    expect(host.textContent).toContain('分组: Lab-A')

    const resetBtn = Array.from(host.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('重置筛选'),
    ) as HTMLButtonElement
    expect(resetBtn).toBeTruthy()
    resetBtn.click()
    await nextTick()

    expect(store.selectedGroup).toBe('Lab-A')
    expect(store.searchQuery).toBe('')
    expect(host.textContent).toContain('共 1 台（全局 2 台）')

    store.selectedGroup = 'ALL'
    await nextTick()
    expect(host.textContent).toContain('共 2 台')

    app.unmount()
    host.remove()
  })

  it('aborts stale log preview responses and shows source context on LogExportDrawer', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    const dev = makeView('dev-log-1', 'SK3-Log', 'SK3')
    dev.device.ssh_user = 'pi'
    store.devices = [dev]

    let resolveFirst!: (val: any) => void
    let firstSignal: AbortSignal | undefined
    const listSpy = vi.spyOn(api, 'listDeviceLogs').mockResolvedValue({
      files: [
        { path: 'klippy.log', size: 102400 },
        { path: 'moonraker.log', size: 2048 },
      ],
      export_scopes: ['full', 'recent'],
    })
    const previewSpy = vi.spyOn(api, 'previewDeviceLogFile').mockImplementation((_id, relPath, opts) => {
      if (relPath === 'klippy.log') {
        firstSignal = opts?.signal
        return new Promise((resolve) => {
          resolveFirst = resolve
        })
      }
      return Promise.resolve({
        device_id: 'dev-log-1',
        path: 'moonraker.log',
        content: 'moonraker-tail-line',
        total_bytes: 2048,
        truncated: true,
        lines_returned: 1,
      })
    })

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, LogExportDrawer },
      template: '<NMessageProvider><LogExportDrawer /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)

    store.logDrawerDeviceId = 'dev-log-1'
    await nextTick()
    await nextTick()
    await new Promise((r) => setTimeout(r, 10))
    await nextTick()

    expect(document.body.textContent).toContain('/home/pi/printer_data')

    const previewBtns = Array.from(document.body.querySelectorAll('button')).filter(
      (b) => b.textContent?.trim() === '预览',
    ) as HTMLButtonElement[]
    expect(previewBtns).toHaveLength(2)

    // Trigger klippy.log preview first, then immediately switch to moonraker.log
    previewBtns[0].click()
    await nextTick()
    previewBtns[1].click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 10))
    await nextTick()

    expect(firstSignal?.aborted).toBe(true)

    // Even if the stale first response resolves later, moonraker.log remains shown
    resolveFirst({
      device_id: 'dev-log-1',
      path: 'klippy.log',
      content: 'stale-klippy-line',
      total_bytes: 102400,
      truncated: false,
      lines_returned: 1,
    })
    await nextTick()
    await new Promise((r) => setTimeout(r, 10))
    await nextTick()

    expect(document.body.textContent).toContain('来源：SK3-Log / moonraker.log')
    expect(document.body.textContent).toContain('moonraker-tail-line')
    expect(document.body.textContent).not.toContain('stale-klippy-line')

    listSpy.mockRestore()
    previewSpy.mockRestore()
    store.logDrawerDeviceId = null
    app.unmount()
    host.remove()
  })

function makeDiscovered(id: string, overrides: Partial<DiscoveredDeviceRecord> = {}): DiscoveredDeviceRecord {
  return {
    discovery_id: id,
    service_name: `sk3-${id}`,
    hostname: `${id}.local`,
    primary_ip: '192.168.1.10',
    ipv4_addresses: ['192.168.1.10'],
    ipv6_addresses: [],
    port: 7125,
    discovery_source: 'mdns',
    moonraker_reachable: true,
    moonraker_auth_required: false,
    discovery_state: 'DISCOVERED',
    network_state: 'ONLINE',
    identity_conflict: false,
    ttl: 120,
    first_seen: new Date().toISOString(),
    last_seen: new Date().toISOString(),
    ...overrides,
  }
}

const dummyDiscoveryStatus: DiscoveryServiceStatus = {
  running: true,
  enabled: true,
  auto_connect_authorized: false,
  active_interfaces: [],
  discovered_total: 0,
  unmanaged_count: 0,
  conflict_count: 0,
}

  it('keeps discovery counts decoupled from searchQuery and clarifies record units', () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    store.discoveredDevices = [
      makeDiscovered('d1', { service_name: 'sk3-alpha', hostname: 'alpha.local', mac_address: 'aa:bb:cc:dd:ee:01' }),
      makeDiscovered('d2', {
        service_name: 'sk3-beta',
        hostname: 'beta.local',
        primary_ip: '192.168.1.11',
        ipv4_addresses: ['192.168.1.11'],
        mac_address: 'aa:bb:cc:dd:ee:02',
        identity_conflict: true,
      }),
      makeDiscovered('d3', {
        service_name: 'sk3-managed',
        hostname: 'gamma.local',
        primary_ip: '192.168.1.12',
        ipv4_addresses: ['192.168.1.12'],
        managed_device_id: 'dev-1',
      }),
    ]

    store.searchQuery = 'alpha'
    expect(store.unmanagedDiscovered).toHaveLength(2)
    expect(store.unmanagedConflictCount).toBe(1)
  })

  it('inherits store defaultCredentials in DiscoveryModal SSH scan import', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    store.defaultCredentials = {
      ssh_port: 2222,
      ssh_user: 'klipper',
      auth_type: 'password',
      ssh_key_path: '',
      has_password: true,
      vnc_port: 5902,
      x11_display: ':1',
      xauthority_path: '/home/klipper/.Xauthority',
      use_as_sudo: true,
    }
    const listSubnetsSpy = vi.spyOn(api, 'listSubnets').mockResolvedValue({
      subnets: [{ interface: 'eth0', ip: '192.168.1.2', cidr: '192.168.1.0/24' }],
    })
    const startScanSpy = vi.spyOn(api, 'startScan').mockResolvedValue({
      task_id: 'scan-1',
      cidr: '192.168.1.0/24',
      ssh_port: 2222,
      status: 'completed',
      scanned: 1,
      total: 1,
      started_at: new Date().toISOString(),
      candidates: [
        {
          host: '192.168.1.88',
          ssh_port: 2222,
          hostname: 'printer-88',
          ssh_banner: 'SSH-2.0-OpenSSH',
          reachable: true,
        },
      ],
    })
    const createSpy = vi.spyOn(api, 'createDevice').mockResolvedValue(makeView('dev-88', 'printer-88'))
    const listDevSpy = vi.spyOn(api, 'listDevices').mockResolvedValue({ devices: [makeView('dev-88', 'printer-88')] })
    const listDiscSpy = vi
      .spyOn(api, 'listDiscoveredDevices')
      .mockResolvedValue({ devices: [], status: dummyDiscoveryStatus })
    const credSpy = vi.spyOn(api, 'getDefaultCredentials').mockResolvedValue(store.defaultCredentials!)

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, DiscoveryModal },
      template: '<NMessageProvider><DiscoveryModal :show="true" /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()
    await nextTick()

    expect(document.body.textContent).toContain('用户 klipper')
    const scanBtn = Array.from(document.body.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('开始扫描'),
    ) as HTMLButtonElement
    scanBtn.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 10))
    await nextTick()

    const checkbox = document.body.querySelector('.n-checkbox') as HTMLElement
    checkbox.click()
    await nextTick()

    const importBtn = Array.from(document.body.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('导入已选'),
    ) as HTMLButtonElement
    importBtn.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 10))

    expect(createSpy).toHaveBeenCalledTimes(1)
    expect(createSpy.mock.calls[0][0]).toMatchObject({
      name: '192.168.1.88',
      host: '192.168.1.88',
      ssh_user: 'klipper',
      auth_type: 'password',
      vnc_port: 5902,
      x11_display: ':1',
      xauthority_path: '/home/klipper/.Xauthority',
    })

    listSubnetsSpy.mockRestore()
    startScanSpy.mockRestore()
    createSpy.mockRestore()
    listDevSpy.mockRestore()
    listDiscSpy.mockRestore()
    credSpy.mockRestore()
    app.unmount()
    host.remove()
  })

  it('handles partial failure in DiscoveryDrawer batch import and retries only failed items', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    store.discoveredDevices = [
      makeDiscovered('d-ok', {
        service_name: 'sk3-ok',
        hostname: 'ok.local',
        primary_ip: '192.168.1.31',
        ipv4_addresses: ['192.168.1.31'],
        mac_address: 'aa:bb:cc:dd:ee:31',
      }),
      makeDiscovered('d-fail', {
        service_name: 'sk3-fail',
        hostname: 'fail.local',
        primary_ip: '192.168.1.32',
        ipv4_addresses: ['192.168.1.32'],
        mac_address: 'aa:bb:cc:dd:ee:32',
      }),
    ]

    let failAttempt = 0
    const authSpy = vi.spyOn(api, 'authorizeDiscoveredDevice').mockImplementation(async (id) => {
      if (id === 'd-fail' && failAttempt === 0) {
        failAttempt++
        throw new Error('设备名称冲突')
      }
      return makeView(`dev-${id}`, id === 'd-ok' ? 'ok' : 'fail')
    })
    const listDevSpy = vi.spyOn(api, 'listDevices').mockResolvedValue({ devices: [] })
    const listDiscSpy = vi
      .spyOn(api, 'listDiscoveredDevices')
      .mockResolvedValue({ devices: store.discoveredDevices, status: dummyDiscoveryStatus })
    const credSpy = vi.spyOn(api, 'getDefaultCredentials').mockResolvedValue({
      ssh_port: 22,
      ssh_user: 'anisoprint',
      auth_type: 'key',
      ssh_key_path: '',
      has_password: false,
      vnc_port: 5900,
      x11_display: ':0',
      xauthority_path: '/home/anisoprint/.Xauthority',
      use_as_sudo: true,
    })

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, DiscoveryDrawer },
      template: '<NMessageProvider><DiscoveryDrawer /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)

    store.discoveryDrawerOpen = true
    await nextTick()
    await nextTick()

    const toggleAllBtn = Array.from(document.body.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('全选 / 反选'),
    ) as HTMLButtonElement
    toggleAllBtn.click()
    await nextTick()

    const batchBtn = Array.from(document.body.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('批量添加'),
    ) as HTMLButtonElement
    batchBtn.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))
    await nextTick()

    expect(authSpy).toHaveBeenCalledTimes(2)
    // Only 1 end-of-batch refreshDevices call!
    expect(listDevSpy).toHaveBeenCalledTimes(1)
    expect(document.body.textContent).toContain('成功 1 台，失败 1 台')
    expect(document.body.textContent).toContain('设备名称冲突')

    const retryBtn = Array.from(document.body.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('仅重试失败项'),
    ) as HTMLButtonElement
    expect(retryBtn).toBeTruthy()
    retryBtn.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))
    await nextTick()

    // Retried only the failed id ('d-fail'), NOT 'd-ok'
    expect(authSpy).toHaveBeenCalledTimes(3)
    expect(authSpy.mock.calls[2][0]).toBe('d-fail')
    expect(document.body.textContent).toContain('已成功导入 1 台打印机')

    authSpy.mockRestore()
    listDevSpy.mockRestore()
    listDiscSpy.mockRestore()
    credSpy.mockRestore()
    store.discoveryDrawerOpen = false
    app.unmount()
    host.remove()
  })

  it('progressively discloses PrinterCard header actions by grid column density', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    const dev = makeView('dev-card-1', 'SK3-Density')

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const colsRef = { value: 2 as 1 | 2 | 3 | 4 }
    const app = createApp({
      components: { NMessageProvider, PrinterCard },
      setup() {
        return { dev, colsRef }
      },
      template:
        '<NMessageProvider><PrinterCard :view="dev" session-id="tab-1" :stream-active="false" :cols="colsRef.value" /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()

    expect(host.textContent).toContain('控制')
    expect(host.textContent).toContain('192.168.110.1')
    expect(host.querySelector('button[aria-label="更多操作"]')).toBeTruthy()

    // At 4-col density, header keeps the exact same fixed 控制 & 更多操作 controls
    const comp = createApp({
      components: { NMessageProvider, PrinterCard },
      setup() {
        return { dev }
      },
      template:
        '<NMessageProvider><PrinterCard :view="dev" session-id="tab-1" :stream-active="false" :cols="4" /></NMessageProvider>',
    })
    const host4 = document.createElement('div')
    document.body.appendChild(host4)
    comp.use(pinia)
    comp.mount(host4)
    await nextTick()

    const hdr4Text = host4.querySelector('.card-header')?.textContent || ''
    expect(hdr4Text).toContain('控制')
    expect(host4.querySelector('button[aria-label="更多操作"]')).toBeTruthy()
    expect(hdr4Text).not.toContain('192.168.110.1')

    app.unmount()
    comp.unmount()
    host.remove()
    host4.remove()
  })

  it('keeps ControlView read-only on preview open and requires explicit control request or release', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    const dev = makeView('dev-ctrl-1', 'SK3-Ctrl')
    store.devices = [dev]

    const acquireSpy = vi.spyOn(api, 'acquireControl').mockImplementation(async () => ({
      lease: {
        lease_id: 'lease-ctrl-1',
        owner_type: 'web',
        owner_session_id: store.tabSessionId,
        client_id: store.tabSessionId,
        acquired_at: new Date().toISOString(),
        expires_at: new Date(Date.now() + 60_000).toISOString(),
      },
    }))
    const releaseSpy = vi.spyOn(api, 'releaseControl').mockResolvedValue({
      released: true,
    })

    // 1. Entering via read-only preview double-click must NOT silently call acquireControl
    store.openDeviceControl('dev-ctrl-1', { requestControl: false })

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, ControlView },
      template: '<NMessageProvider><ControlView /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()
    await new Promise((r) => setTimeout(r, 10))
    await nextTick()

    expect(acquireSpy).not.toHaveBeenCalled()
    expect(host.textContent).toContain('只读观察')
    expect(host.textContent).toContain('申请控制')

    // 2. Clicking 申请控制 acquires control and surfaces 切回只读
    const reqBtn = Array.from(host.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('申请控制'),
    ) as HTMLButtonElement
    reqBtn.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 10))
    await nextTick()

    expect(acquireSpy).toHaveBeenCalledTimes(1)
    expect(host.textContent).toContain('你正在控制')
    const releaseBtn = Array.from(host.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('切回只读'),
    ) as HTMLButtonElement
    expect(releaseBtn).toBeTruthy()

    releaseBtn.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 10))
    await nextTick()
    expect(releaseSpy).toHaveBeenCalledTimes(1)
    expect(host.textContent).toContain('只读观察')

    acquireSpy.mockRestore()
    releaseSpy.mockRestore()
    app.unmount()
    host.remove()
  })

  it('limits the control selector to the group and reopens the last device read-only', async () => {
    const store = useConsoleStore()
    const [a, b, c] = ['a', 'b', 'c'].map((id) => makeView(id, id))
    a.device.group_name = b.device.group_name = '常用机器'
    c.device.group_name = ''
    store.devices = [a, b, c]
    store.selectedGroup = '常用机器'
    store.searchQuery = 'no match'
    expect(store.filteredDevices).toHaveLength(0)
    expect(store.groupDevices.map((v) => v.device.id)).toEqual(['a', 'b'])

    store.openDeviceControl('b', { requestControl: true })
    await store.closeDeviceControl()
    store.openControlTab()
    expect(store.activeControlDeviceId).toBe('b')
    expect(store.controlAutoAcquire).toBe(false)
    const release = vi.spyOn(api, 'releaseControl').mockResolvedValue({ released: true })
    store.heldLeases.b = 'old-lease'
    store.selectedGroup = '默认分组'
    store.openControlTab()
    expect(store.activeControlDeviceId).toBe('c')
    expect(store.controlAutoAcquire).toBe(false)
    expect(release).toHaveBeenCalledWith('b', store.tabSessionId, 'old-lease')
    store.selectedGroup = 'ALL'
    store.openControlTab()
    expect(store.groupDevices).toHaveLength(3)
    expect(store.activeControlDeviceId).toBe('c')
    await store.closeDeviceControl()
    store.devices = []
    store.openControlTab()
    expect(store.activeControlDeviceId).toBeNull()
    release.mockRestore()
  })

  it('releases a late control grant after switching to another group', async () => {
    const store = useConsoleStore()
    store.devices = [makeView('a', 'device A', 'A'), makeView('b', 'device B', 'B')]
    store.openDeviceControl('a')
    vi.spyOn(api, 'acquireControl').mockResolvedValue({
      lease: {
        lease_id: 'late', owner_type: 'web', client_id: 'operator',
        acquired_at: new Date().toISOString(), expires_at: new Date(Date.now() + 60000).toISOString(),
      },
    })
    const release = vi.spyOn(api, 'releaseControl').mockResolvedValue({ released: true })
    const pending = store.acquireControl('a')
    store.selectedGroup = 'B'
    store.openControlTab()
    await pending
    expect(release).toHaveBeenCalledWith('a', store.tabSessionId, 'late')
    expect(store.heldLeases).toEqual({})
    expect(store.activeControlDeviceId).toBe('b')
    store.devices = []
    await nextTick()
    expect(store.activeControlDeviceId).toBeNull()
    expect(store.selectedGroup).toBe('ALL')
  })

  it('preserves return context label, scroll position, and DevicesView pagination across ControlView open/close', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    store.devices = [makeView('dev-ctx-1', 'SK3-1'), makeView('dev-ctx-2', 'SK3-2')]
    store.nav = 'devices'
    store.devicesPage = 2

    const mainPane = document.createElement('div')
    mainPane.className = 'main-pane'
    Object.defineProperty(mainPane, 'scrollTop', { value: 240, writable: true })
    document.body.appendChild(mainPane)

    store.openDeviceControl('dev-ctx-1', { requestControl: false })
    expect(store.controlReturnContext).toEqual({ fromNav: 'devices', scrollTop: 240 })

    // Switching device while already in ControlView must keep original return context
    mainPane.scrollTop = 0
    store.openDeviceControl('dev-ctx-2', { requestControl: false })
    expect(store.controlReturnContext).toEqual({ fromNav: 'devices', scrollTop: 240 })

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, ControlView },
      template: '<NMessageProvider><ControlView /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()

    expect(host.textContent).toContain('返回设备与日志')
    expect(host.textContent).toContain('电源与运维')
    expect(host.textContent).toContain('适应窗口')

    await store.closeDeviceControl()
    expect(store.nav).toBe('devices')
    expect(store.devicesPage).toBe(2)
    expect(mainPane.scrollTop).toBe(240)
    expect(store.controlReturnContext).toBeNull()

    app.unmount()
    host.remove()
    mainPane.remove()
  })

  it('removes duplicate add-device CTA from DevicesView header while retaining empty-state onboarding CTA', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    store.devices = [makeView('dev-18-1', 'SK3-18')]

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, DevicesView },
      template: '<NMessageProvider><DevicesView /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()

    const headText = host.querySelector('.view-head')?.textContent || ''
    expect(headText).not.toContain('添加设备')
    // P3-19 compact Chinese labels + isolated delete behind 更多 ▾
    expect(host.textContent).toContain('画面服务就绪')
    expect(host.textContent).toContain('只读')
    expect(host.textContent).toContain('更多')
    expect(host.textContent).not.toContain('VNC_READY')

    store.devices = []
    await nextTick()
    expect(host.textContent).toContain('+ 添加第一台设备')

    app.unmount()
    host.remove()
  })

  it('isolates SettingsView credentials draft from store.defaultCredentials and supports reset', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    const mcpSpy = vi.spyOn(api, 'getMcpInfo').mockResolvedValue({
      enabled: false,
      endpoint: 'http://127.0.0.1:8080/mcp',
      token_masked: 'pc_***',
      has_token: true,
      header_name: 'Authorization',
      header_hint: 'Bearer <token>',
    })
    const khSpy = vi.spyOn(api, 'listKnownHosts').mockResolvedValue({ known_hosts: [] })
    const dcSpy = vi.spyOn(api, 'getDiscoveryConfig').mockResolvedValue({
      enabled: true,
      auto_connect_authorized: true,
      selected_interfaces: [],
      initial_window_sec: 10,
      query_interval_sec: 30,
      http_probe_timeout_sec: 3,
      health_check_interval_sec: 15,
      failure_threshold: 3,
      max_concurrent_health_checks: 4,
      max_concurrent_ssh: 4,
      max_concurrent_auto_vnc: 4,
    })
    const ifSpy = vi.spyOn(api, 'listDiscoveryInterfaces').mockResolvedValue({ interfaces: [] })
    const stSpy = vi.spyOn(api, 'getDiscoveryStatus').mockResolvedValue(dummyDiscoveryStatus)
    const credSpy = vi.spyOn(api, 'getDefaultCredentials').mockResolvedValue({
      ssh_port: 22,
      ssh_user: 'anisoprint',
      auth_type: 'key',
      ssh_key_path: '',
      has_password: false,
      vnc_port: 5900,
      x11_display: ':0',
      xauthority_path: '/home/anisoprint/.Xauthority',
      use_as_sudo: true,
    })
    const impSpy = vi.spyOn(api, 'getDefaultCredentialsImpact').mockResolvedValue({
      total_devices: 0,
      inherited_devices: 0,
      auth_failed_count: 0,
      active_ssh_count: 0,
      active_streaming_count: 0,
      active_streaming_names: [],
    })

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, SettingsView },
      template: '<NMessageProvider><SettingsView /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))
    await nextTick()

    const userInput = Array.from(host.querySelectorAll('input')).find(
      (i) => i.value === 'anisoprint',
    ) as HTMLInputElement
    expect(userInput).toBeTruthy()
    userInput.value = 'dirty-user'
    userInput.dispatchEvent(new Event('input'))
    await nextTick()

    // Editing draft must NOT leak into store.defaultCredentials before Save
    expect(store.defaultCredentials?.ssh_user).toBe('anisoprint')
    expect(host.textContent).toContain('有未保存修改')

    const resetBtn = Array.from(host.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('取消修改'),
    ) as HTMLButtonElement
    expect(resetBtn).toBeTruthy()
    resetBtn.click()
    await nextTick()

    expect(userInput.value).toBe('anisoprint')
    expect(host.textContent).not.toContain('有未保存修改')

    mcpSpy.mockRestore()
    khSpy.mockRestore()
    dcSpy.mockRestore()
    ifSpy.mockRestore()
    stSpy.mockRestore()
    credSpy.mockRestore()
    impSpy.mockRestore()
    app.unmount()
    host.remove()
  })

  it('decouples SettingsView module loaders so one endpoint failure does not block others and supports retry', async () => {
    const pinia = createPinia()
    const mcpSpy = vi
      .spyOn(api, 'getMcpInfo')
      .mockRejectedValueOnce(new Error('MCP endpoint offline'))
      .mockResolvedValueOnce({
        enabled: true,
        endpoint: 'http://127.0.0.1:8080/mcp',
        token_masked: 'pc_***',
        has_token: true,
        header_name: 'Authorization',
        header_hint: 'Bearer <token>',
      })
    const khSpy = vi.spyOn(api, 'listKnownHosts').mockResolvedValue({ known_hosts: [] })
    const dcSpy = vi.spyOn(api, 'getDiscoveryConfig').mockResolvedValue({
      enabled: true,
      auto_connect_authorized: true,
      selected_interfaces: [],
      initial_window_sec: 10,
      query_interval_sec: 30,
      http_probe_timeout_sec: 3,
      health_check_interval_sec: 15,
      failure_threshold: 3,
      max_concurrent_health_checks: 4,
      max_concurrent_ssh: 4,
      max_concurrent_auto_vnc: 4,
    })
    const ifSpy = vi.spyOn(api, 'listDiscoveryInterfaces').mockResolvedValue({ interfaces: [] })
    const stSpy = vi.spyOn(api, 'getDiscoveryStatus').mockResolvedValue(dummyDiscoveryStatus)
    const credSpy = vi.spyOn(api, 'getDefaultCredentials').mockResolvedValue({
      ssh_port: 22,
      ssh_user: 'pi-ok',
      auth_type: 'key',
      ssh_key_path: '',
      has_password: false,
      vnc_port: 5900,
      x11_display: ':0',
      xauthority_path: '/home/pi-ok/.Xauthority',
      use_as_sudo: true,
    })
    const impSpy = vi.spyOn(api, 'getDefaultCredentialsImpact').mockResolvedValue({
      total_devices: 0,
      inherited_devices: 0,
      auth_failed_count: 0,
      active_ssh_count: 0,
      active_streaming_count: 0,
      active_streaming_names: [],
    })

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, SettingsView },
      template: '<NMessageProvider><SettingsView /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))
    await nextTick()

    expect(host.textContent).toContain('MCP endpoint offline')
    // Independent modules still render cleanly
    expect(host.textContent).toContain('全局默认账户与凭据')
    expect((host.querySelector('input[placeholder="anisoprint"]') as HTMLInputElement)?.value).toBe('pi-ok')

    const retryBtn = Array.from(host.querySelectorAll('button')).find((b) => b.textContent?.trim() === '重试') as HTMLButtonElement
    expect(retryBtn).toBeTruthy()
    retryBtn.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))
    await nextTick()

    expect(host.textContent).not.toContain('MCP endpoint offline')
    expect(host.textContent).toContain('http://127.0.0.1:8080/mcp')

    mcpSpy.mockRestore()
    khSpy.mockRestore()
    dcSpy.mockRestore()
    ifSpy.mockRestore()
    stSpy.mockRestore()
    credSpy.mockRestore()
    impSpy.mockRestore()
    app.unmount()
    host.remove()
  })

  it('deep-links into specific SettingsView tabs and returns to origin view', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    store.nav = 'devices'

    await store.openSettings('credentials')
    expect(store.nav).toBe('settings')
    expect(store.settingsTab).toBe('credentials')
    expect(store.settingsReturnNav).toBe('devices')

    await store.openSettings('known_hosts')
    expect(store.settingsTab).toBe('known_hosts')
    expect(store.settingsReturnNav).toBe('devices')

    store.returnFromSettings()
    expect(store.nav).toBe('devices')
    expect(store.settingsReturnNav).toBeNull()
  })

  it('unifies AuthMethodSelector options and hides password/sudo when switching to SSH Agent', async () => {
    const auth = ref<'password' | 'key' | 'agent'>('password')
    const keyPath = ref('')
    const secret = ref('secret123')
    const useSudo = ref(true)

    const host = document.createElement('div')
    document.body.appendChild(host)
    const app = createApp({
      components: { AuthMethodSelector },
      setup() {
        return { auth, keyPath, secret, useSudo }
      },
      template: `<AuthMethodSelector
        v-model:auth-type="auth"
        v-model:key-path="keyPath"
        v-model:secret="secret"
        v-model:use-as-sudo="useSudo"
        :show-sudo-option="true"
      />`,
    })
    app.mount(host)
    await nextTick()

    expect(host.textContent).toContain('SSH 密码')
    expect(host.textContent).toContain('sudo')

    const keyBtn = Array.from(host.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('SSH 私钥'),
    ) as HTMLButtonElement
    keyBtn.click()
    await nextTick()
    expect(auth.value).toBe('key')
    expect(host.textContent).toContain('私钥路径')
    expect(host.textContent).toContain('私钥口令')

    const agentBtn = Array.from(host.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('SSH Agent'),
    ) as HTMLButtonElement
    agentBtn.click()
    await nextTick()
    expect(auth.value).toBe('agent')
    expect(useSudo.value).toBe(false)
    expect(secret.value).toBe('')
    expect(host.textContent).not.toContain('SSH 密码')

    app.unmount()
    host.remove()
  })

  it('resolves device names, Chinese action labels, and server filters on AuditView', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    store.devices = [makeView('dev-audit-1', 'SK3-Audit-Printer')]

    const auditSpy = vi.spyOn(api, 'listAudit').mockResolvedValue({
      audit_logs: [
        {
          id: 1,
          timestamp: '2026-12-16T05:00:00Z',
          actor_type: 'mcp',
          client_id: 'claude-code',
          device_id: 'dev-audit-1',
          action: 'control.acquire',
          params_summary: 'lease granted',
          result: 'ok',
        },
      ],
      total: 1,
      page: 1,
      page_size: 25,
    })

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, AuditView },
      template: '<NMessageProvider><AuditView /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()
    await new Promise((r) => setTimeout(r, 15))
    await nextTick()

    expect(host.textContent).toContain('SK3-Audit-Printer')
    expect(host.textContent).toContain('获取控制权')
    expect(host.textContent).toContain('AI / MCP')
    expect(host.textContent).toContain('成功')
    expect(host.textContent).toContain('导出 CSV')

    auditSpy.mockRestore()
    app.unmount()
    host.remove()
  })

  it('provides unified semantic colors and Chinese labels via statusMeta helper', () => {
    expect(getDeviceStatusMeta('STREAMING')).toMatchObject({ label: '实时画面', tone: 'green', tagType: 'success' })
    expect(getDeviceStatusMeta('ONLINE')).toMatchObject({ label: '在线待连', tone: 'blue', tagType: 'info' })
    expect(getDeviceStatusMeta('HOST_KEY_UNTRUSTED')).toMatchObject({ label: '待确认指纹', tone: 'amber', tagType: 'warning' })
    expect(getDeviceStatusMeta('AUTH_FAILED')).toMatchObject({ label: '认证失败', tone: 'red', tagType: 'error' })
    expect(getDeviceStatusMeta('OFFLINE')).toMatchObject({ label: '设备离线', tone: 'gray', tagType: 'default' })
    expect(getAiModeMeta('INTERACTIVE')).toMatchObject({ label: '可交互', tone: 'amber', tagType: 'warning' })
  })

  it('clamps effectiveGridCols to viewport width and restores user preference when widened', () => {
    const store = useConsoleStore()
    store.setGridCols(4)
    store.setViewportWidth(1440)
    expect(store.maxSupportedCols).toBe(4)
    expect(store.effectiveGridCols).toBe(4)

    store.setViewportWidth(900)
    expect(store.maxSupportedCols).toBe(2)
    expect(store.effectiveGridCols).toBe(2)
    expect(store.gridCols).toBe(4)

    store.setViewportWidth(500)
    expect(store.maxSupportedCols).toBe(1)
    expect(store.effectiveGridCols).toBe(1)

    // Restores saved 4-col preference automatically when window widens again
    store.setViewportWidth(1440)
    expect(store.effectiveGridCols).toBe(4)
  })

  it('retains existing devices on refresh failure, surfaces backendReachable=false, and recovers cleanly', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    store.devices = [makeView('dev-ret-1', 'SK3-Retained')]

    const listSpy = vi
      .spyOn(api, 'listDevices')
      .mockRejectedValueOnce(new Error('HTTP 503 服务暂不可用'))
      .mockResolvedValueOnce({ devices: [makeView('dev-ret-1', 'SK3-Retained')] })
    const discSpy = vi.spyOn(api, 'listDiscoveredDevices').mockResolvedValue({ devices: [], status: dummyDiscoveryStatus })
    const credSpy = vi.spyOn(api, 'getDefaultCredentials').mockResolvedValue({
      ssh_port: 22,
      ssh_user: 'anisoprint',
      auth_type: 'key',
      ssh_key_path: '',
      has_password: false,
      vnc_port: 5900,
      x11_display: ':0',
      xauthority_path: '/home/anisoprint/.Xauthority',
      use_as_sudo: true,
    })

    await expect(store.refreshDevices()).rejects.toThrow('HTTP 503')
    expect(store.backendReachable).toBe(false)
    expect(store.lastError).toContain('503')
    // Retained devices must NOT be wiped on transient backend failure
    expect(store.devices).toHaveLength(1)

    await store.refreshDevices()
    expect(store.backendReachable).toBe(true)
    expect(store.lastError).toBe('')
    expect(store.initialLoaded).toBe(true)
    expect(store.lastSyncedAt).toBeTruthy()

    listSpy.mockRestore()
    discSpy.mockRestore()
    credSpy.mockRestore()
  })

  it('displays decoupled print job status on PrinterCard independently of connection state', async () => {
    const pinia = createPinia()
    const dev = reactive(makeView('dev-job-1', 'SK3-Job'))
    dev.device.auto_connect = false
    dev.status.print_job = {
      available: true,
      state: 'printing',
      filename: 'bracket.gcode',
      progress: 0.42,
    }

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, PrinterCard },
      setup() {
        return { dev }
      },
      template: '<NMessageProvider><PrinterCard :view="dev" session-id="tab-1" :stream-active="false" /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()

    expect(host.textContent).toContain('打印中 42% · bracket.gcode')
    expect(host.textContent).toContain('画面服务就绪')

    dev.status.print_job = { available: false }
    await nextTick()
    expect(host.textContent).toContain('任务状态未知')
    expect(host.textContent).toContain('画面服务就绪')

    app.unmount()
    host.remove()
  })

  it('keeps ControlView lease alive via heartbeat and visibilitychange, and clears state on lease_invalid', async () => {
    vi.useFakeTimers()
    const host = document.createElement('div')
    document.body.appendChild(host)
    let app: ReturnType<typeof createApp> | null = null
    try {
      const pinia = createPinia()
      const store = useConsoleStore(pinia)
      const dev = makeView('dev-hb-1', 'SK3-Heartbeat')
      store.devices = [dev]

      vi.spyOn(api, 'acquireControl').mockImplementation(async () => ({
        lease: {
          lease_id: 'lease-hb-1',
          owner_type: 'web',
          owner_session_id: store.tabSessionId,
          client_id: 'web-console',
          acquired_at: new Date().toISOString(),
          expires_at: new Date(Date.now() + 120_000).toISOString(),
        },
      }))
      const renewSpy = vi.spyOn(api, 'renewControl').mockImplementation(async () => ({
        lease: {
          lease_id: 'lease-hb-1',
          owner_type: 'web',
          owner_session_id: store.tabSessionId,
          client_id: 'web-console',
          acquired_at: new Date().toISOString(),
          expires_at: new Date(Date.now() + 120_000).toISOString(),
        },
      }))
      const releaseSpy = vi.spyOn(api, 'releaseControl').mockResolvedValue({ released: true })

      store.openDeviceControl('dev-hb-1', { requestControl: true })
      const { NMessageProvider } = await import('naive-ui')
      app = createApp({
        components: { NMessageProvider, ControlView },
        template: '<NMessageProvider><ControlView /></NMessageProvider>',
      })
      app.use(pinia)
      app.mount(host)
      await nextTick()
      await Promise.resolve()
      await nextTick()

      expect(store.isMyControl(store.devices[0].status)).toBe(true)

      // 1. After 45s, heartbeat triggers api.renewControl with exact session & lease IDs
      await vi.advanceTimersByTimeAsync(45_000)
      expect(renewSpy).toHaveBeenCalledTimes(1)
      expect(renewSpy).toHaveBeenCalledWith('dev-hb-1', store.tabSessionId, 'lease-hb-1')

      // 2. Returning to foreground triggers immediate renewal
      Object.defineProperty(document, 'hidden', { configurable: true, value: false })
      document.dispatchEvent(new Event('visibilitychange'))
      await Promise.resolve()
      expect(renewSpy).toHaveBeenCalledTimes(2)

      // 3. Releasing control stops further heartbeats
      const releaseBtn = Array.from(host.querySelectorAll('button')).find((b) =>
        b.textContent?.includes('切回只读'),
      ) as HTMLButtonElement
      releaseBtn.click()
      await Promise.resolve()
      await nextTick()
      expect(releaseSpy).toHaveBeenCalledTimes(1)

      await vi.advanceTimersByTimeAsync(90_000)
      expect(renewSpy).toHaveBeenCalledTimes(2)

      // 4. Re-acquire, then simulate 403 lease_invalid on next heartbeat -> clears local lease
      const reqBtn = Array.from(host.querySelectorAll('button')).find((b) =>
        b.textContent?.includes('申请控制'),
      ) as HTMLButtonElement
      reqBtn.click()
      await Promise.resolve()
      await nextTick()
      expect(store.isMyControl(store.devices[0].status)).toBe(true)

      renewSpy.mockRejectedValueOnce(new ApiError(403, 'lease_invalid', 'control lease is missing, expired, or does not match session'))
      await vi.advanceTimersByTimeAsync(45_000)
      await Promise.resolve()
      await nextTick()

      expect(store.heldLeases['dev-hb-1']).toBeUndefined()
      expect(store.devices[0].status.control_mode).toBe('READ_ONLY')
      expect(store.isMyControl(store.devices[0].status)).toBe(false)
    } finally {
      app?.unmount()
      host.remove()
      vi.useRealTimers()
    }
  })

  it('supports editing and deleting a machine from OverviewView PrinterCard more menu', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    const d1 = makeView('dev-ov-1', 'SK3-Overview-1')
    d1.device.auto_connect = false
    const d2 = makeView('dev-ov-2', 'SK3-Overview-2')
    d2.device.auto_connect = false
    store.devices = [d1, d2]

    const deleteApiSpy = vi.spyOn(api, 'deleteDevice').mockResolvedValue({ deleted: true })
    const editedDevices: string[] = []

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, OverviewView },
      setup() {
        return {
          onEdit: (dev: { id: string }) => editedDevices.push(dev.id),
        }
      },
      template: '<NMessageProvider><OverviewView @edit-device="onEdit" /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()

    // Open "更多操作" menu on the first PrinterCard
    const moreBtns = Array.from(host.querySelectorAll('button[aria-label="更多操作"]')) as HTMLButtonElement[]
    expect(moreBtns).toHaveLength(2)
    moreBtns[0].click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 30))

    const editMenuItem = Array.from(document.body.querySelectorAll('.n-dropdown-option-body')).find((el) =>
      el.textContent?.includes('编辑设备'),
    ) as HTMLElement | undefined
    expect(editMenuItem).toBeTruthy()
    editMenuItem!.click()
    await nextTick()
    expect(editedDevices).toEqual(['dev-ov-1'])

    // Re-open "更多 ▾" menu and select "删除设备"
    moreBtns[0].click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 30))

    const deleteMenuItem = Array.from(document.body.querySelectorAll('.n-dropdown-option-body')).find((el) =>
      el.textContent?.includes('删除设备'),
    ) as HTMLElement | undefined
    expect(deleteMenuItem).toBeTruthy()
    deleteMenuItem!.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 30))

    expect(document.body.textContent).toContain('确认删除设备')
    expect(document.body.textContent).toContain('SK3-Overview-1')

    const confirmBtn = Array.from(document.body.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('确认删除'),
    ) as HTMLButtonElement | undefined
    expect(confirmBtn).toBeTruthy()
    confirmBtn!.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 30))

    expect(deleteApiSpy).toHaveBeenCalledWith('dev-ov-1')
    expect(store.devices.map((v) => v.device.id)).toEqual(['dev-ov-2'])

    app.unmount()
    host.remove()
  })

  it('hides duplicate device-host on PrinterCard when device name equals host', async () => {
    const pinia = createPinia()
    const devSame = makeView('dev-ip-1', '192.168.110.10')
    devSame.device.host = '192.168.110.10'
    devSame.device.auto_connect = false

    const devCustom = makeView('dev-ip-2', '东区-02号机')
    devCustom.device.host = '192.168.110.20'
    devCustom.device.auto_connect = false

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, PrinterCard },
      setup() {
        return { devSame, devCustom }
      },
      template:
        '<NMessageProvider><PrinterCard :view="devSame" session-id="tab-1" :stream-active="false" :cols="2" /><PrinterCard :view="devCustom" session-id="tab-1" :stream-active="false" :cols="2" /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()

    const cards = Array.from(host.querySelectorAll('.printer-card'))
    expect(cards).toHaveLength(2)
    expect(cards[0].querySelector('.device-name')?.textContent).toBe('192.168.110.10')
    expect(cards[0].querySelector('.device-host')).toBeNull()
    expect(cards[1].querySelector('.device-name')?.textContent).toBe('东区-02号机')
    expect(cards[1].querySelector('.device-host')?.textContent).toBe('192.168.110.20')

    app.unmount()
    host.remove()
  })

  it('submits DeviceFormModal with blank name defaulting to host IP', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    const createSpy = vi.spyOn(api, 'createDevice').mockResolvedValue(makeView('dev-blank', '192.168.110.99'))
    const discSpy = vi.spyOn(api, 'listDiscoveredDevices').mockResolvedValue({
      devices: [],
      status: {
        running: true,
        enabled: true,
        auto_connect_authorized: true,
        active_interfaces: [],
        discovered_total: 0,
        unmanaged_count: 0,
        conflict_count: 0,
      },
    })

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, DeviceFormModal },
      template: '<NMessageProvider><DeviceFormModal :show="true" :editing="null" /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()

    const hostInput = document.body.querySelector('input[placeholder*="192.168.1.100 或 printer.local"]') as HTMLInputElement
    expect(hostInput).toBeTruthy()
    hostInput.value = '192.168.110.99'
    hostInput.dispatchEvent(new Event('input'))
    await nextTick()

    const form = document.body.querySelector('.device-dialog form') as HTMLFormElement
    expect(form.checkValidity()).toBe(true)
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))

    expect(createSpy).toHaveBeenCalledTimes(1)
    expect(createSpy.mock.calls[0][0]).toMatchObject({
      name: '192.168.110.99',
      host: '192.168.110.99',
    })
    expect(store.devices.some((d) => d.device.id === 'dev-blank')).toBe(true)

    createSpy.mockRestore()
    discSpy.mockRestore()
    app.unmount()
    host.remove()
  })

  it('skips mounting VncScreen for blocked/offline devices when returning from ControlView and resumes on recovery', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    vi.spyOn(store, 'refreshDevices').mockResolvedValue()
    vi.spyOn(store, 'startEvents').mockImplementation(() => {})

    const vOff = makeView('dev-off', 'Offline-01')
    vOff.status.reachability = 'OFFLINE'
    vOff.status.ssh_state = 'DISCONNECTED'
    vOff.status.vnc_state = 'UNKNOWN'
    vOff.status.summary_status = 'OFFLINE'

    const vReady = makeView('dev-ready', 'Ready-02')
    store.devices = [vOff, vReady]
    store.desiredStreams = { 'dev-off': true, 'dev-ready': true }

    const host = document.createElement('div')
    document.body.appendChild(host)
    const app = createApp(App).use(pinia)
    app.mount(host)
    await nextTick()

    // Enter ControlView for one device, then return to OverviewView.
    store.openDeviceControl('dev-ready')
    await nextTick()
    expect(host.querySelectorAll('.overview-wrap .vnc-stage')).toHaveLength(0)

    await store.closeDeviceControl()
    await nextTick()

    const cards = Array.from(host.querySelectorAll('.overview-wrap .printer-card'))
    expect(cards).toHaveLength(2)
    // Offline card must not mount VncScreen, and still exposes the retry button.
    expect(cards[0].querySelectorAll('.vnc-stage')).toHaveLength(0)
    expect(cards[0].textContent).toContain('重试连接')
    // Healthy VNC_READY card mounts VncScreen normally.
    expect(cards[1].querySelectorAll('.vnc-stage')).toHaveLength(1)

    // When the offline device recovers to VNC_READY, Overview mounts its VncScreen automatically.
    store.applyStatus({
      ...vOff.status,
      reachability: 'ONLINE',
      ssh_state: 'CONNECTED',
      vnc_state: 'VNC_READY',
      summary_status: 'VNC_READY',
    })
    await nextTick()

    expect(store.desiredStreams['dev-off']).toBe(true)
    expect(cards[0].querySelectorAll('.vnc-stage')).toHaveLength(1)
    expect(cards[1].querySelectorAll('.vnc-stage')).toHaveLength(1)

    app.unmount()
    host.remove()
  })

  it('moves single and multiple devices to a target group while keeping other fields intact', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    store.devices = [
      makeView('dev-g1', 'Printer-1', 'Lab-A'),
      makeView('dev-g2', 'Printer-2', 'Lab-A'),
    ]
    const updateSpy = vi.spyOn(api, 'updateDevice').mockImplementation(async (id, input) => {
      const existing = store.devices.find((v) => v.device.id === id)!
      return {
        ...existing,
        device: {
          ...existing.device,
          group_name: input.group_name,
        },
      }
    })

    await store.moveDeviceToGroup('dev-g1', '  ')
    expect(updateSpy).toHaveBeenCalledWith(
      'dev-g1',
      expect.objectContaining({ name: 'Printer-1', group_name: '默认分组' }),
    )
    expect(store.devices[0].device.group_name).toBe('默认分组')

    const res = await store.batchMoveDevicesToGroup(['dev-g1', 'dev-g2'], '东区产线')
    expect(res.targetGroup).toBe('东区产线')
    expect(res.succeeded).toBe(2)
    expect(res.failed).toHaveLength(0)
    expect(store.devices.map((v) => v.device.group_name)).toEqual(['东区产线', '东区产线'])

    updateSpy.mockRestore()
  })

  it('surfaces available updates in topbar pill and sidebar badge and navigates to updates settings', async () => {
    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    vi.spyOn(store, 'refreshDevices').mockResolvedValue()
    vi.spyOn(store, 'startEvents').mockImplementation(() => {})
    const checkSpy = vi.spyOn(api, 'checkUpdate').mockResolvedValue({
      current: 'v0.2.14',
      latest: 'v0.2.15',
      available: true,
      notes: '### ✨ 新功能\n- 定期检查更新',
      size: 1024 * 1024,
      checked_at: '2026-12-25T07:00:00Z',
      auto_check: true,
    })
    const autoCheckSpy = vi.spyOn(api, 'setUpdateAutoCheck').mockResolvedValue({ auto_check: false })

    const host = document.createElement('div')
    document.body.appendChild(host)
    const app = createApp(App).use(pinia)
    app.mount(host)

    try {
      expect(host.querySelector('.update-pill-btn')).toBeNull()
      expect(host.querySelector('.nav-badge-dot')).toBeNull()

      await store.refreshUpdate(true)
      await nextTick()

      const pill = host.querySelector('.update-pill-btn') as HTMLButtonElement | null
      expect(pill).not.toBeNull()
      expect(pill?.textContent).toContain('新版本 v0.2.15')
      expect(host.querySelector('.nav-badge-dot')).not.toBeNull()

      pill?.click()
      await nextTick()
      expect(store.nav).toBe('settings')
      expect(store.settingsTab).toBe('updates')

      await store.setUpdateAutoCheck(false)
      expect(store.updateInfo?.auto_check).toBe(false)
    } finally {
      app.unmount()
      host.remove()
      checkSpy.mockRestore()
      autoCheckSpy.mockRestore()
    }
  })

  it('opens single-device page on double-clicking machine card while ignoring interactive controls', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const dev = makeView('dev-dbl-1', 'SK3-Dbl')
    const onOpenControl = vi.fn()

    const host = document.createElement('div')
    document.body.appendChild(host)
    const { NMessageProvider } = await import('naive-ui')
    const app = createApp({
      components: { NMessageProvider, PrinterCard },
      setup() {
        return { dev, onOpenControl }
      },
      template:
        '<NMessageProvider><PrinterCard :view="dev" session-id="tab-1" :stream-active="false" :selectable="true" @open-control="onOpenControl" /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)

    try {
      const card = host.querySelector('.printer-card') as HTMLElement
      const header = host.querySelector('.card-header') as HTMLElement
      const moreBtn = host.querySelector('button[aria-label="更多操作"]') as HTMLElement

      // Double-clicking an interactive control button must NOT trigger open-control
      moreBtn.dispatchEvent(new MouseEvent('dblclick', { bubbles: true }))
      expect(onOpenControl).not.toHaveBeenCalled()

      // Card title is now a read-only label, so double-clicking header opens single-device page read-only
      header.dispatchEvent(new MouseEvent('dblclick', { bubbles: true }))
      expect(onOpenControl).toHaveBeenCalledTimes(1)
      expect(onOpenControl).toHaveBeenLastCalledWith('dev-dbl-1', false)

      card.dispatchEvent(new MouseEvent('dblclick', { bubbles: true }))
      expect(onOpenControl).toHaveBeenCalledTimes(2)
      expect(onOpenControl).toHaveBeenLastCalledWith('dev-dbl-1', false)
    } finally {
      app.unmount()
      host.remove()
    }
  })
})
