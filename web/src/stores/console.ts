import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { api, eventsWsUrl, getTabSessionId } from '../api/client'
import type {
  DefaultCredentialsConfig,
  DefaultCredentialsInput,
  DeviceInput,
  DeviceStatus,
  DeviceView,
  DiscoveredDeviceRecord,
  DiscoveryServiceStatus,
  HostKeyChallenge,
  ScanTask,
  StatusFilter,
} from '../types'

export type NavSection = 'overview' | 'devices' | 'groups' | 'audit' | 'settings'

const REMEMBERED_STREAMS_KEY = 'pc-remembered-streams'
const MANUAL_DISCONNECT_KEY = 'pc-manual-disconnected'

function loadBoolMap(key: string): Record<string, boolean> {
  try {
    const raw = localStorage.getItem(key)
    if (!raw) return {}
    const parsed = JSON.parse(raw)
    return parsed && typeof parsed === 'object' ? parsed : {}
  } catch {
    return {}
  }
}

export const useConsoleStore = defineStore('console', () => {
  const devices = ref<DeviceView[]>([])
  const discoveredDevices = ref<DiscoveredDeviceRecord[]>([])
  const discoveryStatus = ref<DiscoveryServiceStatus | null>(null)
  const discoveryRefreshing = ref(false)
  const loading = ref(false)
  const nav = ref<NavSection>('overview')
  const sidebarCollapsed = ref(false)
  const theme = ref<'dark' | 'light'>((localStorage.getItem('pc-theme') as 'dark' | 'light') || 'dark')
  const gridCols = ref<1 | 2 | 3 | 4>((Number(localStorage.getItem('pc-grid-cols')) as 1 | 2 | 3 | 4) || 2)
  const searchQuery = ref('')
  const selectedGroup = ref('ALL')
  const statusFilter = ref<StatusFilter>('all')
  const activeControlDeviceId = ref<string | null>(null)
  const discoveryDrawerOpen = ref(false)
  const logDrawerDeviceId = ref<string | null>(null)

  // Track which devices the user wants actively streaming in Overview, persisted across restarts.
  const desiredStreams = ref<Record<string, boolean>>({})
  const rememberedStreams = ref<Record<string, boolean>>(loadBoolMap(REMEMBERED_STREAMS_KEY))
  const manualDisconnected = ref<Record<string, boolean>>(loadBoolMap(MANUAL_DISCONNECT_KEY))
  // Track active web control leases held by this browser tab.
  const heldLeases = ref<Record<string, string>>({})
  const tabSessionId = getTabSessionId()

  // Shared modal states for HostKey confirmation and VNC install consent.
  const hostKeyPrompt = ref<{ deviceId: string; deviceName: string; challenge: HostKeyChallenge } | null>(null)
  const vncInstallPrompt = ref<{ deviceId: string; deviceName: string } | null>(null)
  const defaultCredentials = ref<DefaultCredentialsConfig | null>(null)
  const latestScanTask = ref<ScanTask | null>(null)

  let eventsWs: WebSocket | null = null
  let eventsTimer: number | null = null
  let eventsStopped = false

  const groups = computed(() => {
    const counts = new Map<string, number>()
    for (const v of devices.value) {
      const g = v.device.group_name || '默认分组'
      counts.set(g, (counts.get(g) || 0) + 1)
    }
    return Array.from(counts.entries()).map(([name, count]) => ({ name, count }))
  })

  const filteredDevices = computed(() => {
    const q = searchQuery.value.trim().toLowerCase()
    return devices.value.filter((v) => {
      if (selectedGroup.value !== 'ALL' && v.device.group_name !== selectedGroup.value) {
        return false
      }
      if (statusFilter.value === 'streaming') {
        if (v.status.stream_state !== 'STREAMING' && v.status.summary_status !== 'VNC_READY') return false
      } else if (statusFilter.value === 'attention') {
        if (
          ![
            'VNC_NOT_INSTALLED',
            'VNC_INSTALLING',
            'AUTH_FAILED',
            'HOST_KEY_UNTRUSTED',
            'HOST_KEY_MISMATCH',
            'IDENTITY_CONFLICT',
            'PORT_CONFLICT',
            'ERROR',
          ].includes(v.status.summary_status)
        ) {
          return false
        }
      } else if (statusFilter.value === 'offline') {
        if (v.status.reachability !== 'OFFLINE' && v.status.summary_status !== 'OFFLINE') return false
      }
      if (!q) return true
      return (
        v.device.name.toLowerCase().includes(q) ||
        v.device.host.toLowerCase().includes(q) ||
        v.device.group_name.toLowerCase().includes(q) ||
        v.device.notes.toLowerCase().includes(q)
      )
    })
  })

  const streamingCount = computed(() =>
    devices.value.filter((v) => v.status.stream_state === 'STREAMING' || v.status.summary_status === 'VNC_READY').length,
  )

  const attentionCount = computed(() =>
    devices.value.filter((v) =>
      [
        'VNC_NOT_INSTALLED',
        'VNC_INSTALLING',
        'AUTH_FAILED',
        'HOST_KEY_UNTRUSTED',
        'HOST_KEY_MISMATCH',
        'IDENTITY_CONFLICT',
        'PORT_CONFLICT',
        'ERROR',
      ].includes(v.status.summary_status),
    ).length,
  )

  const onlineCount = computed(() =>
    devices.value.filter((v) => v.status.reachability === 'ONLINE' || v.status.stream_state === 'STREAMING').length,
  )

  const offlineCount = computed(() =>
    devices.value.filter((v) => v.status.reachability === 'OFFLINE').length,
  )

  const logDrawerDevice = computed(() =>
    devices.value.find((v) => v.device.id === logDrawerDeviceId.value) ?? null,
  )

  function saveStreamPrefs() {
    try {
      localStorage.setItem(REMEMBERED_STREAMS_KEY, JSON.stringify(rememberedStreams.value))
      localStorage.setItem(MANUAL_DISCONNECT_KEY, JSON.stringify(manualDisconnected.value))
    } catch {
      // ignore storage quota errors
    }
  }

  function rememberStream(id: string) {
    rememberedStreams.value[id] = true
    delete manualDisconnected.value[id]
    desiredStreams.value[id] = true
    saveStreamPrefs()
  }

  function markManualDisconnect(id: string) {
    delete rememberedStreams.value[id]
    manualDisconnected.value[id] = true
    desiredStreams.value[id] = false
    saveStreamPrefs()
  }

  function isManualDisconnected(id: string): boolean {
    return !!manualDisconnected.value[id]
  }

  function isAutoStreamTarget(view: DeviceView): boolean {
    const id = view.device.id
    if (manualDisconnected.value[id]) return false
    return Boolean(view.device.auto_connect || rememberedStreams.value[id])
  }

  function reconcileAutoStream(view: DeviceView) {
    const id = view.device.id
    if (manualDisconnected.value[id]) return
    const st = view.status
    const vncReady = st.vnc_state === 'VNC_READY' || st.stream_state === 'STREAMING' || st.summary_status === 'VNC_READY' || st.summary_status === 'STREAMING'
    if (vncReady && (rememberedStreams.value[id] || view.device.auto_connect)) {
      desiredStreams.value[id] = true
    }
  }

  const unmanagedDiscovered = computed(() => {
    const q = searchQuery.value.trim().toLowerCase()
    return discoveredDevices.value.filter((d) => {
      if (d.managed_device_id) return false
      if (!q) return true
      return (
        d.hostname.toLowerCase().includes(q) ||
        d.primary_ip.toLowerCase().includes(q) ||
        d.service_name.toLowerCase().includes(q)
      )
    })
  })

  const activeControlDevice = computed(() =>
    devices.value.find((v) => v.device.id === activeControlDeviceId.value) ?? null,
  )

  function setTheme(next: 'dark' | 'light') {
    theme.value = next
    localStorage.setItem('pc-theme', next)
  }

  function setGridCols(cols: 1 | 2 | 3 | 4) {
    gridCols.value = cols
    localStorage.setItem('pc-grid-cols', String(cols))
  }

  async function refreshDevices() {
    loading.value = true
    try {
      const [devRes, discRes, credRes] = await Promise.all([
        api.listDevices(),
        api.listDiscoveredDevices().catch(() => null),
        api.getDefaultCredentials().catch(() => null),
      ])
      devices.value = devRes.devices ?? []
      for (const v of devices.value) {
        reconcileAutoStream(v)
        const id = v.device.id
        // Auto-connect enabled or previously viewed machines connect immediately on load unless manually disconnected.
        if (
          (rememberedStreams.value[id] || v.device.auto_connect) &&
          !manualDisconnected.value[id] &&
          !desiredStreams.value[id] &&
          v.status.reachability !== 'OFFLINE' &&
          ['UNKNOWN', 'ONLINE'].includes(v.status.summary_status)
        ) {
          api.connectDevice(id).then((res) => applyStatus(res.status)).catch(() => {})
        }
      }
      if (discRes) {
        discoveredDevices.value = discRes.devices ?? []
        discoveryStatus.value = discRes.status ?? null
      }
      if (credRes) {
        defaultCredentials.value = credRes
      }
    } finally {
      loading.value = false
    }
  }

  async function loadDefaultCredentials() {
    defaultCredentials.value = await api.getDefaultCredentials()
    return defaultCredentials.value
  }

  async function saveDefaultCredentials(input: DefaultCredentialsInput) {
    const res = await api.updateDefaultCredentials(input)
    defaultCredentials.value = res
    await refreshDevices()
    return res
  }

  async function refreshDiscoveryOnly() {
    const discRes = await api.listDiscoveredDevices().catch(() => null)
    if (discRes) {
      discoveredDevices.value = discRes.devices ?? []
      discoveryStatus.value = discRes.status ?? null
    }
  }

  async function triggerMoonrakerRefresh() {
    discoveryRefreshing.value = true
    try {
      const res = await api.refreshDiscovery()
      discoveryStatus.value = res.status
    } finally {
      window.setTimeout(() => {
        discoveryRefreshing.value = false
        refreshDiscoveryOnly()
      }, 1500)
    }
  }

  async function authorizeDiscovered(discoveryId: string, overrides?: Partial<DeviceInput>) {
    const view = await api.authorizeDiscoveredDevice(discoveryId, overrides)
    await refreshDevices()
    return view
  }

  async function updateDiscoveredAddress(discoveryId: string, targetDeviceId: string) {
    const view = await api.updateDiscoveredDeviceAddress(discoveryId, targetDeviceId)
    await refreshDevices()
    return view
  }

  function locateExistingDevice(hostOrName: string) {
    searchQuery.value = hostOrName
    selectedGroup.value = 'ALL'
    statusFilter.value = 'all'
    nav.value = 'devices'
    discoveryDrawerOpen.value = false
  }

  function applyStatus(status: DeviceStatus) {
    const idx = devices.value.findIndex((v) => v.device.id === status.device_id)
    if (idx >= 0) {
      devices.value[idx] = { ...devices.value[idx], status }
      reconcileAutoStream(devices.value[idx])
    }
    if (status.control_mode !== 'WEB_CONTROL' || status.control_lease?.owner_type !== 'web') {
      delete heldLeases.value[status.device_id]
    }
  }

  function startEvents() {
    eventsStopped = false
    if (eventsWs && (eventsWs.readyState === WebSocket.OPEN || eventsWs.readyState === WebSocket.CONNECTING)) {
      return
    }
    const ws = new WebSocket(eventsWsUrl())
    eventsWs = ws
    ws.onmessage = (ev) => {
      try {
        const msg = JSON.parse(ev.data)
        if (msg.type === 'snapshot' && msg.statuses) {
          for (const st of Object.values(msg.statuses) as DeviceStatus[]) {
            applyStatus(st)
          }
        } else if (msg.type === 'device.status' && msg.payload) {
          applyStatus(msg.payload as DeviceStatus)
        } else if (msg.type === 'device.deleted' && msg.device_id) {
          devices.value = devices.value.filter((d) => d.device.id !== msg.device_id)
          delete desiredStreams.value[msg.device_id]
          delete heldLeases.value[msg.device_id]
          if (activeControlDeviceId.value === msg.device_id) {
            activeControlDeviceId.value = null
          }
        } else if (msg.type === 'discovery.progress' && msg.payload) {
          latestScanTask.value = msg.payload as ScanTask
        } else if (msg.type === 'discovery.started') {
          discoveryRefreshing.value = true
        } else if (msg.type === 'discovery.completed' && msg.payload) {
          discoveryRefreshing.value = false
          discoveryStatus.value = msg.payload as DiscoveryServiceStatus
          refreshDiscoveryOnly()
        } else if (msg.type === 'discovery.error') {
          discoveryRefreshing.value = false
          refreshDiscoveryOnly()
        } else if (msg.type === 'device.discovered' && msg.payload) {
          const rec = msg.payload as DiscoveredDeviceRecord
          const idx = discoveredDevices.value.findIndex((d) => d.discovery_id === rec.discovery_id)
          if (idx >= 0) {
            discoveredDevices.value[idx] = rec
          } else {
            discoveredDevices.value.unshift(rec)
          }
          refreshDiscoveryOnly()
        } else if (
          msg.type === 'device.address_changed' ||
          msg.type === 'device.identity_conflict' ||
          msg.type === 'device.online' ||
          msg.type === 'device.offline'
        ) {
          refreshDevices()
        }
      } catch {
        // Ignore malformed event frames.
      }
    }
    ws.onclose = () => {
      eventsWs = null
      if (!eventsStopped) {
        eventsTimer = window.setTimeout(() => startEvents(), 2000)
      }
    }
  }

  function stopEvents() {
    eventsStopped = true
    if (eventsTimer) {
      clearTimeout(eventsTimer)
      eventsTimer = null
    }
    if (eventsWs) {
      eventsWs.close()
      eventsWs = null
    }
  }

  async function createDevice(input: DeviceInput) {
    const view = await api.createDevice(input)
    devices.value.push(view)
    return view
  }

  async function updateDevice(id: string, input: DeviceInput) {
    const view = await api.updateDevice(id, input)
    const idx = devices.value.findIndex((v) => v.device.id === id)
    if (idx >= 0) devices.value[idx] = view
    return view
  }

  async function deleteDevice(id: string) {
    delete desiredStreams.value[id]
    delete rememberedStreams.value[id]
    delete manualDisconnected.value[id]
    saveStreamPrefs()
    delete heldLeases.value[id]
    await api.deleteDevice(id)
    devices.value = devices.value.filter((v) => v.device.id !== id)
    if (activeControlDeviceId.value === id) {
      activeControlDeviceId.value = null
    }
    if (logDrawerDeviceId.value === id) {
      logDrawerDeviceId.value = null
    }
  }

  function inspectStatusForPrompts(view: DeviceView, status: DeviceStatus) {
    if (status.host_key_challenge) {
      hostKeyPrompt.value = {
        deviceId: view.device.id,
        deviceName: view.device.name,
        challenge: status.host_key_challenge,
      }
      return
    }
  }

  async function startInstallVnc(id: string, sudoPassword = '') {
    const res = await api.installVnc(id, true, sudoPassword, true)
    applyStatus(res.status)
    rememberStream(id)
    return res.status
  }

  async function testDevice(id: string) {
    const res = await api.testDevice(id)
    applyStatus(res.status)
    const v = devices.value.find((d) => d.device.id === id)
    if (v) inspectStatusForPrompts(v, res.status)
    return res
  }

  async function connectStream(id: string) {
    const v = devices.value.find((d) => d.device.id === id)
    try {
      const res = await api.connectDevice(id)
      rememberStream(id)
      applyStatus(res.status)
    } catch (err: any) {
      await refreshDevices()
      const updated = devices.value.find((d) => d.device.id === id) || v
      if (updated) inspectStatusForPrompts(updated, updated.status)
      throw err
    }
  }

  async function disconnectStream(id: string) {
    markManualDisconnect(id)
    if (heldLeases.value[id]) {
      await releaseControl(id).catch(() => {})
    }
    await api.disconnectDevice(id, `${tabSessionId}:preview-${id}`).catch(() => {})
  }

  async function connectAllFiltered() {
    for (const v of filteredDevices.value) {
      connectStream(v.device.id).catch(() => {})
    }
  }

  async function disconnectAllFiltered() {
    for (const v of filteredDevices.value) {
      markManualDisconnect(v.device.id)
      await releaseControl(v.device.id).catch(() => {})
    }
  }

  async function acquireControl(id: string, takeover = false) {
    const res = await api.acquireControl(id, tabSessionId, takeover)
    heldLeases.value[id] = res.lease.lease_id
    const idx = devices.value.findIndex((v) => v.device.id === id)
    if (idx >= 0) {
      devices.value[idx] = {
        ...devices.value[idx],
        status: {
          ...devices.value[idx].status,
          control_mode: 'WEB_CONTROL',
          control_lease: res.lease,
        },
      }
    }
    return res.lease
  }

  async function releaseControl(id: string) {
    const leaseId = heldLeases.value[id] || ''
    delete heldLeases.value[id]
    await api.releaseControl(id, tabSessionId, leaseId)
    const idx = devices.value.findIndex((v) => v.device.id === id)
    if (idx >= 0 && devices.value[idx].status.control_lease?.lease_id === leaseId) {
      devices.value[idx] = {
        ...devices.value[idx],
        status: {
          ...devices.value[idx].status,
          control_mode: 'READ_ONLY',
          control_lease: undefined,
        },
      }
    }
  }

  async function revokeControl(id: string) {
    delete heldLeases.value[id]
    await api.revokeControl(id)
  }

  function openDeviceControl(id: string) {
    rememberStream(id)
    activeControlDeviceId.value = id
  }

  async function closeDeviceControl() {
    const id = activeControlDeviceId.value
    if (id && heldLeases.value[id]) {
      await releaseControl(id).catch(() => {})
    }
    activeControlDeviceId.value = null
  }

  return {
    devices,
    discoveredDevices,
    discoveryStatus,
    discoveryRefreshing,
    loading,
    nav,
    sidebarCollapsed,
    theme,
    gridCols,
    searchQuery,
    selectedGroup,
    statusFilter,
    activeControlDeviceId,
    activeControlDevice,
    discoveryDrawerOpen,
    logDrawerDeviceId,
    logDrawerDevice,
    desiredStreams,
    heldLeases,
    tabSessionId,
    hostKeyPrompt,
    vncInstallPrompt,
    defaultCredentials,
    latestScanTask,
    groups,
    filteredDevices,
    streamingCount,
    attentionCount,
    onlineCount,
    offlineCount,
    unmanagedDiscovered,
    setTheme,
    setGridCols,
    refreshDevices,
    applyStatus,
    loadDefaultCredentials,
    saveDefaultCredentials,
    startInstallVnc,
    refreshDiscoveryOnly,
    triggerMoonrakerRefresh,
    authorizeDiscovered,
    updateDiscoveredAddress,
    locateExistingDevice,
    startEvents,
    stopEvents,
    createDevice,
    updateDevice,
    deleteDevice,
    testDevice,
    connectStream,
    disconnectStream,
    isManualDisconnected,
    isAutoStreamTarget,
    connectAllFiltered,
    disconnectAllFiltered,
    acquireControl,
    releaseControl,
    revokeControl,
    openDeviceControl,
    closeDeviceControl,
  }
})
