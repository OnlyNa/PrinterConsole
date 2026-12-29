import { defineStore } from 'pinia'
import { computed, nextTick, ref, watch } from 'vue'
import { ApiError, api, eventsWsUrl, getTabSessionId, type UpdateInfo } from '../api/client'
import { firmware, type FirmwareRow, type FirmwareTask } from '../api/firmware'
import type {
  AttentionCategory,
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
export type SettingsTab = 'all' | 'mcp' | 'credentials' | 'discovery' | 'known_hosts' | 'updates'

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
  const initialLoaded = ref(false)
  const lastSyncedAt = ref<string | null>(null)
  const lastError = ref('')
  const backendReachable = ref(true)
  const nav = ref<NavSection>('overview')
  const settingsTab = ref<SettingsTab>('all')
  const settingsReturnNav = ref<NavSection | null>(null)
  const settingsDirty = ref(false)
  const deleteConfirmTarget = ref<DeviceView | null>(null)
  const deleteConfirmTargets = ref<DeviceView[]>([])
  const sidebarCollapsed = ref(false)
  const theme = ref<'dark' | 'light'>((localStorage.getItem('pc-theme') as 'dark' | 'light') || 'dark')
  const gridCols = ref<1 | 2 | 3 | 4>((Number(localStorage.getItem('pc-grid-cols')) as 1 | 2 | 3 | 4) || 2)
  const viewportWidth = ref<number>(typeof window !== 'undefined' ? window.innerWidth : 1440)
  const searchQuery = ref('')
  const selectedGroup = ref('ALL')
  const statusFilter = ref<StatusFilter>('all')
  const versionFilter = ref('ALL')
  const attentionCategory = ref<AttentionCategory>('all')
  const activeControlDeviceId = ref<string | null>(null)
  const controlAutoAcquire = ref(false)
  const controlReturnContext = ref<{ fromNav: NavSection; scrollTop: number } | null>(null)
  const devicesPage = ref(1)
  const overviewPage = ref(1)
  const discoveryDrawerOpen = ref(false)
  const updateInfo = ref<UpdateInfo | null>(null)
  const hasAvailableUpdate = computed(() => Boolean(updateInfo.value?.available && updateInfo.value?.latest))
  const logDrawerDeviceId = ref<string | null>(null)

  // Track which devices the user wants actively streaming in Overview, persisted across restarts.
  const desiredStreams = ref<Record<string, boolean>>({})
  const localStreamStates = ref<
    Record<string, 'idle' | 'connecting' | 'handshake' | 'live_frame' | 'reconnecting' | 'disconnected' | 'error'>
  >({})
  const rememberedStreams = ref<Record<string, boolean>>(loadBoolMap(REMEMBERED_STREAMS_KEY))
  const manualDisconnected = ref<Record<string, boolean>>(loadBoolMap(MANUAL_DISCONNECT_KEY))
  const selectedDeviceIds = ref<string[]>([])
  // Track active web control leases held by this browser tab.
  const heldLeases = ref<Record<string, string>>({})
  const tabSessionId = getTabSessionId()

  // Shared modal states for HostKey confirmation and VNC install consent.
  const hostKeyQueue = ref<Array<{ deviceId: string; deviceName: string; challenge: HostKeyChallenge }>>([])
  const hostKeyMismatches = ref<Array<{ deviceId: string; deviceName: string; challenge: HostKeyChallenge }>>([])
  const pinnedHostKeyDeviceId = ref<string | null>(null)
  const hostKeyModalVisible = ref(false)
  const hostKeyPrompt = computed(() => {
    if (!hostKeyModalVisible.value) return null
    if (pinnedHostKeyDeviceId.value) {
      const pinned =
        hostKeyMismatches.value.find((x) => x.deviceId === pinnedHostKeyDeviceId.value) ??
        hostKeyQueue.value.find((x) => x.deviceId === pinnedHostKeyDeviceId.value)
      if (pinned) return pinned
    }
    return hostKeyMismatches.value[0] ?? hostKeyQueue.value[0] ?? null
  })
  const vncInstallPrompt = ref<{ deviceId: string; deviceName: string } | null>(null)
  const defaultCredentials = ref<DefaultCredentialsConfig | null>(null)
  const latestScanTask = ref<ScanTask | null>(null)
  const firmwareTasks = ref<FirmwareTask[]>([])
  const firmwareModalState = ref<{ mode: 'new' | 'history'; ids: string[]; taskId?: string } | null>(null)
  const firmwareNotice = ref<{ taskId: string; tone: 'success' | 'warning' | 'error'; label: string } | null>(null)

  const isFirmwareRowActive = (r: FirmwareRow) => ['queued', 'upload', 'verify', 'install', 'reboot'].includes(r.state)
  const isFirmwareRowAttention = (r: FirmwareRow) => ['waiting', 'unknown'].includes(r.state)

  async function refreshFirmwareTasks() {
    try {
      const list = await firmware.list()
      if (Array.isArray(list)) {
        firmwareTasks.value = list
      }
    } catch {
      // Ignore transient errors during background polling.
    }
  }

  function upsertFirmwareTask(task: FirmwareTask) {
    const idx = firmwareTasks.value.findIndex((t) => t.id === task.id)
    if (idx >= 0) {
      firmwareTasks.value[idx] = task
    } else {
      firmwareTasks.value.unshift(task)
    }
  }

  function applyFirmwareProgress(taskId: string, row: FirmwareRow) {
    const task = firmwareTasks.value.find((t) => t.id === taskId)
    if (!task) {
      void refreshFirmwareTasks()
      return
    }
    const wasActive = task.rows.some(isFirmwareRowActive)
    const idx = task.rows.findIndex((r) => (row.job ? r.job === row.job : r.device_id === row.device_id))
    if (idx >= 0) {
      Object.assign(task.rows[idx], row)
    }
    const nowActive = task.rows.some(isFirmwareRowActive)
    if (wasActive && !nowActive && !firmwareModalState.value) {
      const hasAttention = task.rows.some(isFirmwareRowAttention)
      const hasFailed = task.rows.some((r) => r.state === 'failed' || r.state === 'interrupted')
      if (hasAttention) {
        firmwareNotice.value = { taskId, tone: 'warning', label: '固件升级待确认' }
      } else if (hasFailed) {
        firmwareNotice.value = { taskId, tone: 'error', label: '固件升级有失败' }
      } else {
        firmwareNotice.value = { taskId, tone: 'success', label: '固件升级已完成' }
      }
    }
  }

  function openFirmwareHistory(taskId?: string) {
    firmwareNotice.value = null
    firmwareModalState.value = { mode: 'history', ids: [], taskId }
  }

  function openFirmwareUpgrade(ids: string[]) {
    firmwareNotice.value = null
    firmwareModalState.value = { mode: 'new', ids }
  }

  function closeFirmwareModal() {
    firmwareModalState.value = null
    void refreshFirmwareTasks()
  }

  function dismissFirmwareNotice() {
    firmwareNotice.value = null
  }

  const activeFirmwareDeviceMap = computed<Record<string, { taskId: string; row: FirmwareRow }>>(() => {
    const map: Record<string, { taskId: string; row: FirmwareRow }> = {}
    for (const task of firmwareTasks.value) {
      for (const row of task.rows) {
        if (!isFirmwareRowActive(row) && !isFirmwareRowAttention(row)) continue
        const existing = map[row.device_id]
        if (!existing || (!isFirmwareRowActive(existing.row) && isFirmwareRowActive(row))) {
          map[row.device_id] = { taskId: task.id, row }
        }
      }
    }
    return map
  })

  const firmwareSummary = computed<{
    taskId: string
    tone: 'running' | 'warning' | 'error' | 'success'
    label: string
    detail: string
    activeCount: number
    totalCount: number
    progress: number
  } | null>(() => {
    const runningTask = firmwareTasks.value.find((t) => t.rows.some(isFirmwareRowActive))
    if (runningTask) {
      const activeRows = runningTask.rows.filter(isFirmwareRowActive)
      const finishedRows = runningTask.rows.filter((r) => !isFirmwareRowActive(r) && r.state !== 'skipped')
      const total = Math.max(activeRows.length + finishedRows.length, 1)
      const avg = Math.round(
        activeRows.reduce((sum, r) => sum + (r.progress || 0), 0) / Math.max(activeRows.length, 1),
      )
      const firstMsg = activeRows.find((r) => r.message)?.message || '正在升级'
      return {
        taskId: runningTask.id,
        tone: 'running',
        label: `固件升级 · ${activeRows.length}/${total} 台 · ${avg}%`,
        detail: `${runningTask.package.name}：${firstMsg}`,
        activeCount: activeRows.length,
        totalCount: total,
        progress: avg,
      }
    }
    const attentionTask = firmwareTasks.value.find((t) => t.rows.some(isFirmwareRowAttention))
    if (attentionTask) {
      const count = attentionTask.rows.filter(isFirmwareRowAttention).length
      return {
        taskId: attentionTask.id,
        tone: 'warning',
        label: `固件升级待确认 (${count})`,
        detail: `${attentionTask.package.name}：有 ${count} 台设备等待确认或核实`,
        activeCount: 0,
        totalCount: attentionTask.rows.length,
        progress: 95,
      }
    }
    if (firmwareNotice.value) {
      return {
        taskId: firmwareNotice.value.taskId,
        tone: firmwareNotice.value.tone,
        label: firmwareNotice.value.label,
        detail: '点击查看升级详情',
        activeCount: 0,
        totalCount: 0,
        progress: 100,
      }
    }
    return null
  })

  let eventsWs: WebSocket | null = null
  let eventsTimer: number | null = null
  let eventsStopped = false
  let discoveryRefreshTimer: number | null = null
  let devicesRefreshTimer: number | null = null

  function scheduleDiscoveryRefresh() {
    if (discoveryRefreshTimer !== null) return
    discoveryRefreshTimer = window.setTimeout(() => {
      discoveryRefreshTimer = null
      void refreshDiscoveryOnly()
    }, 350)
  }

  function scheduleDevicesRefresh() {
    if (devicesRefreshTimer !== null) return
    devicesRefreshTimer = window.setTimeout(() => {
      devicesRefreshTimer = null
      void refreshDevices().catch(() => {})
    }, 350)
  }

  const groups = computed(() => {
    const map = new Map<string, { count: number; attentionCount: number; hasCritical: boolean }>()
    for (const v of devices.value) {
      const g = v.device.group_name || '默认分组'
      const cur = map.get(g) || { count: 0, attentionCount: 0, hasCritical: false }
      cur.count++
      const cls = classifyAttention(v)
      if (cls) {
        cur.attentionCount++
        if (cls.category === 'security' || cls.category === 'auth_failed') {
          cur.hasCritical = true
        }
      }
      map.set(g, cur)
    }
    return Array.from(map.entries()).map(([name, meta]) => ({
      name,
      count: meta.count,
      attentionCount: meta.attentionCount,
      hasCritical: meta.hasCritical,
    }))
  })

  function classifyAttention(v: DeviceView): { category: Exclude<AttentionCategory, 'all'>; priority: number } | null {
    switch (v.status.summary_status) {
      case 'HOST_KEY_MISMATCH':
      case 'IDENTITY_CONFLICT':
        return { category: 'security', priority: 1 }
      case 'HOST_KEY_UNTRUSTED':
        return { category: 'untrusted', priority: 2 }
      case 'VNC_NOT_INSTALLED':
        return { category: 'vnc_missing', priority: 3 }
      case 'AUTH_FAILED':
        return { category: 'auth_failed', priority: 4 }
      case 'PORT_CONFLICT':
      case 'ERROR':
        return { category: 'other', priority: 5 }
      default:
        return null
    }
  }

  const groupDevices = computed(() =>
    selectedGroup.value === 'ALL'
      ? devices.value
      : devices.value.filter((v) => (v.device.group_name || '默认分组') === selectedGroup.value),
  )

  // A group can disappear when its last device is deleted or moved.
  watch(groups, (list) => {
    if (selectedGroup.value !== 'ALL' && !list.some((group) => group.name === selectedGroup.value)) {
      selectedGroup.value = 'ALL'
    }
  })

  const filteredDevices = computed(() => {
    const q = searchQuery.value.trim().toLowerCase()
    const list = groupDevices.value.filter((v) => {
      if (statusFilter.value === 'streaming') {
        if (localStreamStates.value[v.device.id] !== 'live_frame') return false
      } else if (statusFilter.value === 'attention') {
        const cls = classifyAttention(v)
        if (!cls) return false
        if (attentionCategory.value !== 'all' && cls.category !== attentionCategory.value) return false
      } else if (statusFilter.value === 'offline') {
        if (v.status.reachability !== 'OFFLINE' && v.status.summary_status !== 'OFFLINE') return false
      }
      const fwVer = (v.status.firmware_version || v.device.firmware_version || '').trim().replace(/^v/i, '')
      if (versionFilter.value === '__EMPTY__') {
        if (fwVer !== '') return false
      } else if (versionFilter.value !== 'ALL') {
        if (fwVer !== versionFilter.value) return false
      }
      if (!q) return true
      return (
        v.device.name.toLowerCase().includes(q) ||
        v.device.host.toLowerCase().includes(q) ||
        v.device.group_name.toLowerCase().includes(q) ||
        v.device.notes.toLowerCase().includes(q) ||
        fwVer.toLowerCase().includes(q)
      )
    })
    if (statusFilter.value === 'attention') {
      return [...list].sort((a, b) => (classifyAttention(a)?.priority ?? 99) - (classifyAttention(b)?.priority ?? 99))
    }
    return list
  })

  // Auto-prune selections that are no longer visible in the active filtered list
  // so batch actions never mutate/delete hidden devices from another group or filter.
  watch(filteredDevices, (list) => {
    if (selectedDeviceIds.value.length === 0) return
    const visibleIds = new Set(list.map((v) => v.device.id))
    const pruned = selectedDeviceIds.value.filter((id) => visibleIds.has(id))
    if (pruned.length !== selectedDeviceIds.value.length) {
      selectedDeviceIds.value = pruned
    }
  })

  function computeAttentionBreakdown(list: DeviceView[]) {
    const counts = {
      total: 0,
      security: 0,
      untrusted: 0,
      vnc_missing: 0,
      auth_failed: 0,
      other: 0,
      installing: 0,
    }
    for (const v of list) {
      if (v.status.summary_status === 'VNC_INSTALLING') {
        counts.installing++
        continue
      }
      const cls = classifyAttention(v)
      if (cls) {
        counts.total++
        counts[cls.category]++
      }
    }
    return counts
  }

  const liveFrameCount = computed(() =>
    devices.value.filter((v) => localStreamStates.value[v.device.id] === 'live_frame').length,
  )

  const streamingCount = liveFrameCount

  const vncReadyCount = computed(() =>
    devices.value.filter(
      (v) =>
        v.status.vnc_state === 'VNC_READY' ||
        v.status.summary_status === 'VNC_READY' ||
        v.status.stream_state === 'STREAMING',
    ).length,
  )

  const attentionBreakdown = computed(() => computeAttentionBreakdown(devices.value))

  const attentionCount = computed(() => attentionBreakdown.value.total)

  const onlineCount = computed(() =>
    devices.value.filter((v) => v.status.reachability === 'ONLINE').length,
  )

  const offlineCount = computed(() =>
    devices.value.filter((v) => v.status.reachability === 'OFFLINE' || v.status.summary_status === 'OFFLINE').length,
  )

  // Scoped metrics strictly aligned with the active sidebar group (groupDevices)
  const scopedDeviceIdSet = computed(() => new Set(groupDevices.value.map((v) => v.device.id)))

  const scopedLiveFrameCount = computed(() =>
    groupDevices.value.filter((v) => localStreamStates.value[v.device.id] === 'live_frame').length,
  )

  const scopedVncReadyCount = computed(() =>
    groupDevices.value.filter(
      (v) =>
        v.status.vnc_state === 'VNC_READY' ||
        v.status.summary_status === 'VNC_READY' ||
        v.status.stream_state === 'STREAMING',
    ).length,
  )

  const scopedAttentionBreakdown = computed(() => computeAttentionBreakdown(groupDevices.value))

  const scopedAttentionCount = computed(() => scopedAttentionBreakdown.value.total)

  const scopedOnlineCount = computed(() =>
    groupDevices.value.filter((v) => v.status.reachability === 'ONLINE').length,
  )

  const scopedOfflineCount = computed(() =>
    groupDevices.value.filter((v) => v.status.reachability === 'OFFLINE' || v.status.summary_status === 'OFFLINE').length,
  )

  const scopedHostKeyCount = computed(() => {
    const ids = scopedDeviceIdSet.value
    let count = 0
    for (const item of hostKeyMismatches.value) {
      if (ids.has(item.deviceId)) count++
    }
    for (const item of hostKeyQueue.value) {
      if (ids.has(item.deviceId)) count++
    }
    return count
  })

  const duplicateNameSet = computed(() => {
    const counts = new Map<string, number>()
    for (const v of devices.value) {
      const key = v.device.name.trim().toLowerCase()
      if (!key) continue
      counts.set(key, (counts.get(key) || 0) + 1)
    }
    const dups = new Set<string>()
    for (const [k, c] of counts.entries()) {
      if (c >= 2) dups.add(k)
    }
    return dups
  })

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

  function setLocalStreamState(
    id: string,
    state: 'idle' | 'connecting' | 'handshake' | 'live_frame' | 'reconnecting' | 'disconnected' | 'error',
  ) {
    localStreamStates.value[id] = state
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

  const unmanagedDiscovered = computed(() =>
    discoveredDevices.value.filter((d) => !d.managed_device_id),
  )

  const unmanagedConflictCount = computed(() =>
    unmanagedDiscovered.value.filter((d) => Boolean(d.identity_conflict)).length,
  )

  const activeControlDevice = computed(() =>
    devices.value.find((v) => v.device.id === activeControlDeviceId.value) ?? null,
  )

  // An external edit may move the active device to a different group.
  watch(
    () => activeControlDevice.value?.device,
    (device) => {
      if (!device && activeControlDeviceId.value) {
        void closeDeviceControl()
      } else if (device && selectedGroup.value !== 'ALL') {
        selectedGroup.value = device.group_name || '默认分组'
      }
    },
  )

  function setTheme(next: 'dark' | 'light') {
    theme.value = next
    localStorage.setItem('pc-theme', next)
  }

  function setGridCols(cols: 1 | 2 | 3 | 4) {
    gridCols.value = cols
    localStorage.setItem('pc-grid-cols', String(cols))
  }

  function setViewportWidth(width: number) {
    if (!Number.isFinite(width) || width <= 0) return
    viewportWidth.value = Math.round(width)
  }

  const maxSupportedCols = computed<1 | 2 | 3 | 4>(() => {
    const w = viewportWidth.value
    if (w < 640) return 1
    if (w < 980) return 2
    if (w < 1360) return 3
    return 4
  })

  const effectiveGridCols = computed<1 | 2 | 3 | 4>(() =>
    Math.min(gridCols.value, maxSupportedCols.value) as 1 | 2 | 3 | 4,
  )

  async function refreshDevices() {
    loading.value = true
    try {
      const [devRes, discRes, credRes] = await Promise.all([
        api.listDevices(),
        api.listDiscoveredDevices().catch(() => null),
        api.getDefaultCredentials().catch(() => null),
      ])
      if (updateInfo.value === null) {
        void api
          .getCachedUpdate()
          .then((res) => {
            if (res && updateInfo.value === null) {
              updateInfo.value = res
            }
          })
          .catch(() => {})
      }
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
      initialLoaded.value = true
      backendReachable.value = true
      lastError.value = ''
      lastSyncedAt.value = new Date().toISOString()
    } catch (err: any) {
      backendReachable.value = false
      lastError.value = err?.message || '无法连接本地控制台服务'
      throw err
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

  async function authorizeDiscovered(
    discoveryId: string,
    overrides?: Partial<DeviceInput>,
    opts?: { skipRefresh?: boolean },
  ) {
    const view = await api.authorizeDiscoveredDevice(discoveryId, overrides)
    if (opts?.skipRefresh) {
      if (!devices.value.some((v) => v.device.id === view.device.id)) {
        devices.value.push(view)
      }
      const rec = discoveredDevices.value.find((d) => d.discovery_id === discoveryId)
      if (rec) {
        rec.managed_device_id = view.device.id
      }
    } else {
      await refreshDevices()
    }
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
    versionFilter.value = 'ALL'
    attentionCategory.value = 'all'
    nav.value = 'devices'
    discoveryDrawerOpen.value = false
  }

  function clearFilters() {
    searchQuery.value = ''
    selectedGroup.value = 'ALL'
    statusFilter.value = 'all'
    versionFilter.value = 'ALL'
    attentionCategory.value = 'all'
  }

  function applyStatus(status: DeviceStatus) {
    const idx = devices.value.findIndex((v) => v.device.id === status.device_id)
    if (idx >= 0) {
      devices.value[idx] = { ...devices.value[idx], status }
      reconcileAutoStream(devices.value[idx])
      if (status.host_key_challenge) {
        enqueueHostKeyPrompt(
          {
            deviceId: status.device_id,
            deviceName: devices.value[idx].device.name,
            challenge: status.host_key_challenge,
          },
          false,
        )
      } else {
        resolveHostKeyPrompt(status.device_id)
      }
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
    ws.onopen = () => {
      backendReachable.value = true
      lastError.value = ''
    }
    ws.onmessage = (ev) => {
      try {
        const msg = JSON.parse(ev.data)
        if (msg.type === 'snapshot' && msg.statuses) {
          const idxById = new Map<string, number>()
          for (let i = 0; i < devices.value.length; i++) {
            idxById.set(devices.value[i].device.id, i)
          }
          for (const st of Object.values(msg.statuses) as DeviceStatus[]) {
            const idx = idxById.get(st.device_id)
            if (idx !== undefined) {
              devices.value[idx] = { ...devices.value[idx], status: st }
              reconcileAutoStream(devices.value[idx])
              if (st.host_key_challenge) {
                enqueueHostKeyPrompt(
                  {
                    deviceId: st.device_id,
                    deviceName: devices.value[idx].device.name,
                    challenge: st.host_key_challenge,
                  },
                  false,
                )
              } else {
                resolveHostKeyPrompt(st.device_id)
              }
            }
            if (st.control_mode !== 'WEB_CONTROL' || st.control_lease?.owner_type !== 'web') {
              delete heldLeases.value[st.device_id]
            }
          }
        } else if (msg.type === 'firmware.progress' && msg.payload) {
          applyFirmwareProgress(msg.payload.task_id, msg.payload.row)
          window.dispatchEvent(new CustomEvent('firmware-progress', { detail: msg.payload }))
        } else if (msg.type === 'device.status' && msg.payload) {
          applyStatus(msg.payload as DeviceStatus)
        } else if (msg.type === 'device.deleted' && msg.device_id) {
          devices.value = devices.value.filter((d) => d.device.id !== msg.device_id)
          selectedDeviceIds.value = selectedDeviceIds.value.filter((id) => id !== msg.device_id)
          resolveHostKeyPrompt(msg.device_id)
          delete desiredStreams.value[msg.device_id]
          delete heldLeases.value[msg.device_id]
          if (activeControlDeviceId.value === msg.device_id) {
            void closeDeviceControl()
          }
        } else if (msg.type === 'discovery.progress' && msg.payload) {
          latestScanTask.value = msg.payload as ScanTask
        } else if (msg.type === 'discovery.started') {
          discoveryRefreshing.value = true
        } else if (msg.type === 'discovery.completed' && msg.payload) {
          discoveryRefreshing.value = false
          discoveryStatus.value = msg.payload as DiscoveryServiceStatus
          scheduleDiscoveryRefresh()
        } else if (msg.type === 'discovery.error') {
          discoveryRefreshing.value = false
          scheduleDiscoveryRefresh()
        } else if (msg.type === 'device.discovered' && msg.payload) {
          const rec = msg.payload as DiscoveredDeviceRecord
          const idx = discoveredDevices.value.findIndex((d) => d.discovery_id === rec.discovery_id)
          if (idx >= 0) {
            discoveredDevices.value[idx] = rec
          } else {
            discoveredDevices.value.unshift(rec)
          }
          scheduleDiscoveryRefresh()
        } else if (msg.type === 'update.available' && msg.payload) {
          updateInfo.value = msg.payload as UpdateInfo
        } else if (
          msg.type === 'device.address_changed' ||
          msg.type === 'device.identity_conflict' ||
          msg.type === 'device.online' ||
          msg.type === 'device.offline'
        ) {
          scheduleDevicesRefresh()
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
    if (discoveryRefreshTimer !== null) {
      clearTimeout(discoveryRefreshTimer)
      discoveryRefreshTimer = null
    }
    if (devicesRefreshTimer !== null) {
      clearTimeout(devicesRefreshTimer)
      devicesRefreshTimer = null
    }
    if (eventsWs) {
      eventsWs.close()
      eventsWs = null
    }
  }

  async function createDevice(input: DeviceInput, opts?: { skipRefresh?: boolean }) {
    const view = await api.createDevice(input)
    if (!devices.value.some((v) => v.device.id === view.device.id)) {
      devices.value.push(view)
    }
    if (!opts?.skipRefresh) {
      await refreshDiscoveryOnly().catch(() => {})
    }
    return view
  }

  async function updateDevice(id: string, input: DeviceInput) {
    const view = await api.updateDevice(id, input)
    const idx = devices.value.findIndex((v) => v.device.id === id)
    if (idx >= 0) devices.value[idx] = view
    return view
  }

  async function renameDevice(id: string, newName: string) {
    const trimmed = newName.trim()
    if (!trimmed) throw new Error('设备名称不能为空')
    const cur = devices.value.find((v) => v.device.id === id)?.device
    if (!cur) throw new Error('未找到目标设备')
    return updateDevice(id, {
      name: trimmed,
      host: cur.host,
      ssh_port: cur.ssh_port,
      ssh_user: cur.ssh_user,
      auth_type: cur.auth_type,
      ssh_key_path: cur.ssh_key_path,
      vnc_port: cur.vnc_port,
      x11_display: cur.x11_display,
      xauthority_path: cur.xauthority_path,
      use_noxdamage: cur.use_noxdamage,
      group_name: cur.group_name,
      notes: cur.notes,
      sort_order: cur.sort_order,
      ai_mode: cur.ai_mode,
      auto_connect: cur.auto_connect,
    })
  }

  async function moveDeviceToGroup(id: string, newGroup: string) {
    const targetGroup = newGroup.trim() || '默认分组'
    const cur = devices.value.find((v) => v.device.id === id)?.device
    if (!cur) throw new Error('未找到目标设备')
    return updateDevice(id, {
      name: cur.name,
      host: cur.host,
      ssh_port: cur.ssh_port,
      ssh_user: cur.ssh_user,
      auth_type: cur.auth_type,
      ssh_key_path: cur.ssh_key_path,
      vnc_port: cur.vnc_port,
      x11_display: cur.x11_display,
      xauthority_path: cur.xauthority_path,
      use_noxdamage: cur.use_noxdamage,
      group_name: targetGroup,
      notes: cur.notes,
      sort_order: cur.sort_order,
      ai_mode: cur.ai_mode,
      auto_connect: cur.auto_connect,
    })
  }

  async function batchMoveDevicesToGroup(ids: string[], newGroup: string) {
    const targetGroup = newGroup.trim() || '默认分组'
    const uniqueIds = Array.from(new Set(ids))
    let succeeded = 0
    const failed: Array<{ id: string; name: string; error: string }> = []
    await runWithConcurrency(uniqueIds, 4, async (id) => {
      const dev = devices.value.find((v) => v.device.id === id)?.device
      try {
        await moveDeviceToGroup(id, targetGroup)
        succeeded++
      } catch (err: any) {
        failed.push({
          id,
          name: dev?.name || id,
          error: err?.message || '移动分组失败',
        })
      }
    })
    return { targetGroup, succeeded, failed }
  }

  function openDeleteConfirm(targets: DeviceView[]) {
    if (targets.length === 0) return
    if (targets.length === 1) {
      deleteConfirmTarget.value = targets[0]
      deleteConfirmTargets.value = []
    } else {
      deleteConfirmTarget.value = null
      deleteConfirmTargets.value = [...targets]
    }
  }

  function clearDeleteConfirm() {
    deleteConfirmTarget.value = null
    deleteConfirmTargets.value = []
  }

  async function deleteDevice(id: string) {
    delete desiredStreams.value[id]
    delete localStreamStates.value[id]
    delete rememberedStreams.value[id]
    delete manualDisconnected.value[id]
    saveStreamPrefs()
    try {
      localStorage.removeItem(`pc-term-history:${id}`)
    } catch {
      // ignore
    }
    delete heldLeases.value[id]
    await api.deleteDevice(id)
    devices.value = devices.value.filter((v) => v.device.id !== id)
    selectedDeviceIds.value = selectedDeviceIds.value.filter((x) => x !== id)
    resolveHostKeyPrompt(id)
    if (activeControlDeviceId.value === id) {
      await closeDeviceControl()
    }
    if (logDrawerDeviceId.value === id) {
      logDrawerDeviceId.value = null
    }
  }

  async function deleteDevices(ids: string[]) {
    const uniqueIds = Array.from(new Set(ids))
    let succeeded = 0
    const failed: Array<{ id: string; name: string; error: string }> = []
    await runWithConcurrency(uniqueIds, 4, async (id) => {
      const dev = devices.value.find((v) => v.device.id === id)?.device
      try {
        await deleteDevice(id)
        succeeded++
      } catch (err: any) {
        failed.push({
          id,
          name: dev?.name || id,
          error: err?.message || '删除设备失败',
        })
      }
    })
    return { succeeded, failed }
  }

  async function batchTrustHostKeys(ids: string[]) {
    const uniqueIds = Array.from(new Set(ids))
    let succeeded = 0
    let skippedMismatch = 0
    const failed: Array<{ id: string; name: string; error: string }> = []
    const untrustedTargets: Array<{ id: string; name: string; challenge: HostKeyChallenge }> = []

    for (const id of uniqueIds) {
      const view = devices.value.find((v) => v.device.id === id)
      const ch = view?.status.host_key_challenge
      if (!view || !ch) continue
      if (ch.mismatch) {
        skippedMismatch++
        continue
      }
      untrustedTargets.push({ id, name: view.device.name, challenge: ch })
    }

    await runWithConcurrency(untrustedTargets, 4, async (item) => {
      try {
        await api.trustHostKey({
          host_port: item.challenge.host_port,
          key_type: item.challenge.key_type,
          fingerprint_sha256: item.challenge.fingerprint_sha256,
          public_key_base64: item.challenge.public_key_base64,
        })
        resolveHostKeyPrompt(item.id)
        succeeded++
        await connectStream(item.id).catch(() => {})
      } catch (err: any) {
        failed.push({
          id: item.id,
          name: item.name,
          error: err?.message || '保存主机指纹失败',
        })
      }
    })

    return { succeeded, skippedMismatch, failed }
  }

  function enqueueHostKeyPrompt(
    item: { deviceId: string; deviceName: string; challenge: HostKeyChallenge },
    openModal = true,
    pin = false,
  ) {
    const targetList = item.challenge.mismatch ? hostKeyMismatches : hostKeyQueue
    const otherList = item.challenge.mismatch ? hostKeyQueue : hostKeyMismatches
    otherList.value = otherList.value.filter((x) => x.deviceId !== item.deviceId)

    const existingIdx = targetList.value.findIndex((x) => x.deviceId === item.deviceId)
    if (existingIdx >= 0) {
      targetList.value[existingIdx] = item
      if ((openModal || pin) && existingIdx > 0) {
        const [moved] = targetList.value.splice(existingIdx, 1)
        targetList.value.unshift(moved)
      }
    } else if (pin) {
      targetList.value.unshift(item)
    } else {
      targetList.value.push(item)
    }

    if (pin) {
      pinnedHostKeyDeviceId.value = item.deviceId
    }
    if (openModal) {
      hostKeyModalVisible.value = true
    }
  }

  function resolveHostKeyPrompt(deviceId: string) {
    hostKeyQueue.value = hostKeyQueue.value.filter((x) => x.deviceId !== deviceId)
    hostKeyMismatches.value = hostKeyMismatches.value.filter((x) => x.deviceId !== deviceId)
    if (pinnedHostKeyDeviceId.value === deviceId) {
      pinnedHostKeyDeviceId.value = null
    }
    if (hostKeyQueue.value.length === 0 && hostKeyMismatches.value.length === 0) {
      hostKeyModalVisible.value = false
    }
  }

  function skipCurrentHostKeyPrompt() {
    const cur = hostKeyPrompt.value
    if (!cur) return
    pinnedHostKeyDeviceId.value = null
    if (cur.challenge.mismatch) {
      if (hostKeyMismatches.value.length > 1) {
        const first = hostKeyMismatches.value.shift()
        if (first) hostKeyMismatches.value.push(first)
      } else {
        hostKeyModalVisible.value = false
      }
      return
    }
    if (hostKeyQueue.value.length > 1) {
      const first = hostKeyQueue.value.shift()
      if (first) hostKeyQueue.value.push(first)
    } else {
      hostKeyModalVisible.value = false
    }
  }

  function closeHostKeyModal() {
    pinnedHostKeyDeviceId.value = null
    hostKeyModalVisible.value = false
  }

  function openHostKeyQueue(preferredDeviceIds?: Set<string>) {
    pinnedHostKeyDeviceId.value = null
    if (preferredDeviceIds && preferredDeviceIds.size > 0) {
      const prioritize = <T extends { deviceId: string }>(list: T[]): T[] => {
        const matched: T[] = []
        const rest: T[] = []
        for (const item of list) {
          if (preferredDeviceIds.has(item.deviceId)) matched.push(item)
          else rest.push(item)
        }
        return [...matched, ...rest]
      }
      hostKeyMismatches.value = prioritize(hostKeyMismatches.value)
      hostKeyQueue.value = prioritize(hostKeyQueue.value)
    }
    if (hostKeyMismatches.value.length > 0 || hostKeyQueue.value.length > 0) {
      hostKeyModalVisible.value = true
    }
  }

  function inspectStatusForPrompts(view: DeviceView, status: DeviceStatus) {
    if (status.host_key_challenge) {
      enqueueHostKeyPrompt(
        {
          deviceId: view.device.id,
          deviceName: view.device.name,
          challenge: status.host_key_challenge,
        },
        true,
      )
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

  function toggleSelectDevice(id: string, checked?: boolean) {
    const exists = selectedDeviceIds.value.includes(id)
    const next = checked ?? !exists
    if (next && !exists) {
      selectedDeviceIds.value.push(id)
    } else if (!next && exists) {
      selectedDeviceIds.value = selectedDeviceIds.value.filter((x) => x !== id)
    }
  }

  function selectDeviceIds(ids: string[], append = false) {
    if (append) {
      const merged = new Set([...selectedDeviceIds.value, ...ids])
      selectedDeviceIds.value = Array.from(merged)
    } else {
      selectedDeviceIds.value = Array.from(new Set(ids))
    }
  }

  function clearSelectedDevices() {
    selectedDeviceIds.value = []
  }

  function getReconnectPlan(ids: string[]) {
    const idSet = new Set(ids)
    const candidates = devices.value.filter((v) => idSet.has(v.device.id))
    const targets: DeviceView[] = []
    let skippedStreaming = 0
    let skippedOffline = 0
    for (const v of candidates) {
      if (v.status.reachability === 'OFFLINE') {
        skippedOffline++
        continue
      }
      if (desiredStreams.value[v.device.id] && v.status.stream_state === 'STREAMING') {
        skippedStreaming++
        continue
      }
      targets.push(v)
    }
    return { targets, skippedStreaming, skippedOffline }
  }

  async function runWithConcurrency<T>(items: T[], limit: number, fn: (item: T) => Promise<void>) {
    let idx = 0
    const workers = Array.from({ length: Math.min(limit, items.length) }, async () => {
      while (idx < items.length) {
        const cur = items[idx++]
        await fn(cur)
      }
    })
    await Promise.all(workers)
  }

  async function reconnectDevices(ids: string[]) {
    const plan = getReconnectPlan(ids)
    let succeeded = 0
    const failed: Array<{ id: string; name: string; error: string }> = []
    await runWithConcurrency(plan.targets, 4, async (v) => {
      try {
        await connectStream(v.device.id)
        succeeded++
      } catch (err: any) {
        failed.push({
          id: v.device.id,
          name: v.device.name,
          error: err?.message || '连接失败',
        })
      }
    })
    return {
      attempted: plan.targets.length,
      succeeded,
      failed,
      skippedStreaming: plan.skippedStreaming,
      skippedOffline: plan.skippedOffline,
    }
  }

  async function disconnectDevices(ids: string[], opts: { persistManualDisconnect: boolean }) {
    const uniqueIds = Array.from(new Set(ids))
    await runWithConcurrency(uniqueIds, 6, async (id) => {
      if (opts.persistManualDisconnect) {
        markManualDisconnect(id)
      } else {
        desiredStreams.value[id] = false
      }
      if (heldLeases.value[id]) {
        await releaseControl(id).catch(() => {})
      }
      await api.disconnectDevice(id, `${tabSessionId}:preview-${id}`).catch(() => {})
    })
    return { disconnected: uniqueIds.length }
  }

  async function connectAllFiltered() {
    return reconnectDevices(filteredDevices.value.map((v) => v.device.id))
  }

  async function disconnectAllFiltered() {
    return disconnectDevices(
      filteredDevices.value.map((v) => v.device.id),
      { persistManualDisconnect: false },
    )
  }

  function isMyControl(status?: DeviceStatus): boolean {
    if (!status || status.control_mode !== 'WEB_CONTROL') return false
    const lease = status.control_lease
    if (!lease) return false
    if (lease.owner_session_id) {
      return lease.owner_session_id === tabSessionId
    }
    const myLease = heldLeases.value[status.device_id]
    return Boolean(myLease && lease.lease_id === myLease)
  }

  async function acquireControl(id: string, takeover = false) {
    const requestedFromControl = activeControlDeviceId.value === id
    const res = await api.acquireControl(id, tabSessionId, takeover)
    if (res.lease.owner_session_id && res.lease.owner_session_id !== tabSessionId) {
      throw new Error('服务端确认的控制者并非当前窗口')
    }
    if (requestedFromControl && activeControlDeviceId.value !== id) {
      await api.releaseControl(id, tabSessionId, res.lease.lease_id)
      return res.lease
    }
    heldLeases.value[id] = res.lease.lease_id
    const idx = devices.value.findIndex((v) => v.device.id === id)
    if (idx >= 0) {
      devices.value[idx] = {
        ...devices.value[idx],
        status: {
          ...devices.value[idx].status,
          control_mode: 'WEB_CONTROL',
          control_lease: res.lease,
          has_ai_session: false,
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
    if (idx >= 0 && (!leaseId || devices.value[idx].status.control_lease?.lease_id === leaseId)) {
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

  async function renewControl(id: string) {
    const leaseId = heldLeases.value[id] || ''
    try {
      const res = await api.renewControl(id, tabSessionId, leaseId)
      if ((heldLeases.value[id] || '') !== leaseId) return res.lease
      heldLeases.value[id] = res.lease.lease_id
      const idx = devices.value.findIndex((v) => v.device.id === id)
      if (idx >= 0) {
        devices.value[idx] = {
          ...devices.value[idx],
          status: {
            ...devices.value[idx].status,
            control_mode: 'WEB_CONTROL',
            control_lease: res.lease,
            has_ai_session: false,
          },
        }
      }
      return res.lease
    } catch (err) {
      if ((heldLeases.value[id] || '') !== leaseId) throw err
      if (err instanceof ApiError && (err.status === 403 || err.code === 'lease_invalid')) {
        delete heldLeases.value[id]
        const idx = devices.value.findIndex((v) => v.device.id === id)
        if (idx >= 0 && devices.value[idx].status.control_lease?.owner_session_id === tabSessionId) {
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
      throw err
    }
  }

  async function revokeControl(id: string) {
    delete heldLeases.value[id]
    const res = await api.revokeControl(id)
    if (res.status) {
      applyStatus(res.status)
    } else {
      const idx = devices.value.findIndex((v) => v.device.id === id)
      if (idx >= 0) {
        devices.value[idx] = {
          ...devices.value[idx],
          status: {
            ...devices.value[idx].status,
            control_mode: 'READ_ONLY',
            control_lease: undefined,
            has_ai_session: false,
          },
        }
      }
    }
    return res
  }

  async function stopAIControl(id: string) {
    return revokeControl(id)
  }

  async function takeoverControl(id: string) {
    return acquireControl(id, true)
  }

  function openControlTab() {
    const candidates = groupDevices.value
    const lastId = activeControlDeviceId.value || localStorage.getItem('pc-last-control-device')
    const target = candidates.find((v) => v.device.id === lastId) ?? candidates[0]
    if (target && target.device.id !== activeControlDeviceId.value) {
      openDeviceControl(target.device.id)
    }
  }

  function openDeviceControl(id: string, opts?: { requestControl?: boolean }) {
    const previous = activeControlDeviceId.value
    if (previous && previous !== id && heldLeases.value[previous]) {
      void releaseControl(previous).catch(() => {})
    }
    if (!previous) {
      const mainPane =
        typeof document !== 'undefined' ? (document.querySelector('.main-pane') as HTMLElement | null) : null
      controlReturnContext.value = {
        fromNav: nav.value,
        scrollTop: mainPane?.scrollTop ?? 0,
      }
    }
    rememberStream(id)
    controlAutoAcquire.value = Boolean(opts?.requestControl)
    activeControlDeviceId.value = id
    localStorage.setItem('pc-last-control-device', id)
  }

  async function closeDeviceControl() {
    const id = activeControlDeviceId.value
    const ctx = controlReturnContext.value
    controlReturnContext.value = null
    controlAutoAcquire.value = false
    activeControlDeviceId.value = null
    if (ctx) {
      nav.value = ctx.fromNav
    }
    if (id && heldLeases.value[id]) {
      await releaseControl(id).catch(() => {})
    }
    if (ctx && typeof document !== 'undefined') {
      await nextTick()
      if (activeControlDeviceId.value || nav.value !== ctx.fromNav) return
      const mainPane = document.querySelector('.main-pane') as HTMLElement | null
      if (mainPane) {
        mainPane.scrollTop = ctx.scrollTop
      }
    }
  }

  async function refreshUpdate(force = false) {
    const res = force ? await api.checkUpdate() : await api.getCachedUpdate()
    updateInfo.value = res
    return res
  }

  async function setUpdateAutoCheck(enabled: boolean) {
    const res = await api.setUpdateAutoCheck(enabled)
    if (updateInfo.value) {
      updateInfo.value = { ...updateInfo.value, auto_check: res.auto_check }
    }
    return res
  }

  async function openSettings(tab: SettingsTab = 'all', returnNav?: NavSection) {
    const origin = returnNav ?? (nav.value !== 'settings' ? nav.value : settingsReturnNav.value ?? 'overview')
    if (activeControlDeviceId.value) {
      await closeDeviceControl()
    }
    settingsReturnNav.value = origin
    settingsTab.value = tab
    nav.value = 'settings'
  }

  function returnFromSettings() {
    const target = settingsReturnNav.value || 'overview'
    settingsReturnNav.value = null
    nav.value = target
  }

  return {
    devices,
    discoveredDevices,
    discoveryStatus,
    discoveryRefreshing,
    loading,
    initialLoaded,
    lastSyncedAt,
    lastError,
    backendReachable,
    nav,
    settingsTab,
    settingsReturnNav,
    settingsDirty,
    deleteConfirmTarget,
    deleteConfirmTargets,
    openDeleteConfirm,
    clearDeleteConfirm,
    openSettings,
    returnFromSettings,
    sidebarCollapsed,
    theme,
    gridCols,
    searchQuery,
    selectedGroup,
    statusFilter,
    versionFilter,
    attentionCategory,
    activeControlDeviceId,
    activeControlDevice,
    controlAutoAcquire,
    controlReturnContext,
    devicesPage,
    overviewPage,
    discoveryDrawerOpen,
    updateInfo,
    hasAvailableUpdate,
    refreshUpdate,
    setUpdateAutoCheck,
    logDrawerDeviceId,
    logDrawerDevice,
    desiredStreams,
    localStreamStates,
    selectedDeviceIds,
    heldLeases,
    tabSessionId,
    hostKeyPrompt,
    hostKeyQueue,
    hostKeyMismatches,
    hostKeyModalVisible,
    enqueueHostKeyPrompt,
    resolveHostKeyPrompt,
    skipCurrentHostKeyPrompt,
    closeHostKeyModal,
    openHostKeyQueue,
    vncInstallPrompt,
    defaultCredentials,
    latestScanTask,
    firmwareTasks,
    firmwareModalState,
    firmwareNotice,
    activeFirmwareDeviceMap,
    firmwareSummary,
    refreshFirmwareTasks,
    upsertFirmwareTask,
    applyFirmwareProgress,
    openFirmwareHistory,
    openFirmwareUpgrade,
    closeFirmwareModal,
    dismissFirmwareNotice,
    groups,
    groupDevices,
    filteredDevices,
    streamingCount,
    liveFrameCount,
    vncReadyCount,
    attentionCount,
    attentionBreakdown,
    onlineCount,
    offlineCount,
    scopedDeviceIdSet,
    scopedLiveFrameCount,
    scopedVncReadyCount,
    scopedAttentionBreakdown,
    scopedAttentionCount,
    scopedOnlineCount,
    scopedOfflineCount,
    scopedHostKeyCount,
    duplicateNameSet,
    unmanagedDiscovered,
    unmanagedConflictCount,
    viewportWidth,
    maxSupportedCols,
    effectiveGridCols,
    setViewportWidth,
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
    clearFilters,
    startEvents,
    stopEvents,
    createDevice,
    updateDevice,
    renameDevice,
    moveDeviceToGroup,
    batchMoveDevicesToGroup,
    deleteDevice,
    deleteDevices,
    batchTrustHostKeys,
    testDevice,
    connectStream,
    disconnectStream,
    setLocalStreamState,
    toggleSelectDevice,
    selectDeviceIds,
    clearSelectedDevices,
    getReconnectPlan,
    reconnectDevices,
    disconnectDevices,
    isManualDisconnected,
    isAutoStreamTarget,
    connectAllFiltered,
    disconnectAllFiltered,
    acquireControl,
    releaseControl,
    renewControl,
    revokeControl,
    stopAIControl,
    takeoverControl,
    isMyControl,
    openControlTab,
    openDeviceControl,
    closeDeviceControl,
  }
})
