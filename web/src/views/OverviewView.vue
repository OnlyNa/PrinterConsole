<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { NAlert, NButton, NCheckbox, NEmpty, NInput, NModal, NPagination, NSpace, NSpin, NTag, useMessage } from 'naive-ui'
import BatchRenameModal from '../components/BatchRenameModal.vue'
import DeviceBatchBar from '../components/DeviceBatchBar.vue'
import DeviceDeleteModal from '../components/DeviceDeleteModal.vue'
import GroupMoveModal from '../components/GroupMoveModal.vue'
import PrinterCard from '../components/PrinterCard.vue'
import { useConsoleStore } from '../stores/console'
import type { Device, DeviceView, StatusFilter } from '../types'

const emit = defineEmits<{
  (e: 'add-device'): void
  (e: 'edit-device', dev: Device): void
}>()

const store = useConsoleStore()
const message = useMessage()
const overviewRef = ref<HTMLElement | null>(null)
const page = computed({
  get: () => store.overviewPage,
  set: (v: number) => {
    store.overviewPage = v
  },
})
const pageSize = 12
const isFullscreen = ref(false)
const searchDraft = ref(store.searchQuery)
let searchDebounceTimer: number | null = null

const MAX_WARM_SESSIONS = 8
const WARM_IDLE_TTL_MS = 45_000
const OVERVIEW_AWAY_PAUSE_MS = 20_000
const warmLastSeenAt: Record<string, number> = {}
const warmHiddenIds = ref<string[]>([])
const pageHidden = ref(typeof document !== 'undefined' ? document.hidden : false)
const navAwayPaused = ref(false)
let navAwayTimer: number | null = null
const overviewStreamsAllowed = computed(
  () => !store.activeControlDeviceId && !pageHidden.value && !navAwayPaused.value,
)
const NON_STREAMABLE_STATUSES = new Set([
  'OFFLINE',
  'AUTH_FAILED',
  'HOST_KEY_UNTRUSTED',
  'HOST_KEY_MISMATCH',
  'IDENTITY_CONFLICT',
  'PORT_CONFLICT',
  'VNC_NOT_INSTALLED',
  'VNC_INSTALLING',
])

function isStreamBlocked(view: DeviceView): boolean {
  return Boolean(view.status.host_key_challenge) || NON_STREAMABLE_STATUSES.has(view.status.summary_status)
}
let warmGcTimer: number | null = null

function handleVisibilityChange() {
  pageHidden.value = typeof document !== 'undefined' ? document.hidden : false
}

watch(
  () => store.nav,
  (nextNav) => {
    if (navAwayTimer !== null) {
      clearTimeout(navAwayTimer)
      navAwayTimer = null
    }
    if (nextNav === 'overview') {
      navAwayPaused.value = false
    } else {
      // Keep preview sessions warm briefly for quick tab switches, then pause
      // hidden VNC streams when staying on Devices / Audit / Settings.
      navAwayTimer = window.setTimeout(() => {
        navAwayTimer = null
        if (store.nav !== 'overview') {
          navAwayPaused.value = true
        }
      }, OVERVIEW_AWAY_PAUSE_MS)
    }
  },
  { immediate: true },
)

watch(
  () => store.searchQuery,
  (val) => {
    if (val !== searchDraft.value) searchDraft.value = val
  },
)

function onSearchInput(val: string) {
  searchDraft.value = val
  if (searchDebounceTimer !== null) {
    clearTimeout(searchDebounceTimer)
  }
  searchDebounceTimer = window.setTimeout(() => {
    store.searchQuery = val
    searchDebounceTimer = null
  }, 250)
}

watch(
  () => [store.searchQuery, store.selectedGroup, store.statusFilter, store.attentionCategory],
  () => {
    page.value = 1
  },
)

function syncWarmPool() {
  const now = Date.now()
  const activePageIds = new Set(pagedDevices.value.map((v) => v.device.id))
  const desiredSet = new Set(
    store.devices.filter((v) => !!store.desiredStreams[v.device.id]).map((v) => v.device.id),
  )

  const nextTimestamps: Record<string, number> = {}
  for (const id of activePageIds) {
    if (desiredSet.has(id)) {
      nextTimestamps[id] = now
    }
  }
  const hiddenCandidates: Array<{ id: string; ts: number }> = []
  for (const [id, ts] of Object.entries(warmLastSeenAt)) {
    if (activePageIds.has(id) || !desiredSet.has(id)) continue
    if (now - ts < WARM_IDLE_TTL_MS) {
      hiddenCandidates.push({ id, ts })
    }
  }
  hiddenCandidates.sort((a, b) => b.ts - a.ts)
  const room = Math.max(0, MAX_WARM_SESSIONS - Object.keys(nextTimestamps).length)
  const nextHiddenIds: string[] = []
  for (const item of hiddenCandidates.slice(0, room)) {
    nextTimestamps[item.id] = item.ts
    nextHiddenIds.push(item.id)
  }

  for (const key of Object.keys(warmLastSeenAt)) {
    if (!(key in nextTimestamps)) delete warmLastSeenAt[key]
  }
  Object.assign(warmLastSeenAt, nextTimestamps)

  // Only mutate the reactive list when the hidden warm set actually changes,
  // avoiding unnecessary grid recomputations on every 5s GC tick.
  const prev = warmHiddenIds.value
  if (prev.length !== nextHiddenIds.length || prev.some((id, idx) => id !== nextHiddenIds[idx])) {
    warmHiddenIds.value = nextHiddenIds
  }
}

const warmHiddenDevices = computed(() => {
  if (warmHiddenIds.value.length === 0) return []
  const hiddenSet = new Set(warmHiddenIds.value)
  const pagedSet = new Set(pagedDevices.value.map((v) => v.device.id))
  return store.devices.filter(
    (v) =>
      !pagedSet.has(v.device.id) &&
      hiddenSet.has(v.device.id) &&
      Boolean(store.desiredStreams[v.device.id]),
  )
})

const renderedCards = computed(() => [
  ...pagedDevices.value.map((v) => ({ view: v, isWarmHidden: false })),
  ...warmHiddenDevices.value.map((v) => ({ view: v, isWarmHidden: true })),
])

const batchModalMode = ref<'disconnect' | 'reconnect' | null>(null)
const persistManualDisconnect = ref(false)
const batchRunning = ref(false)
const batchTrusting = ref(false)
const groupMoveOpen = ref(false)
const groupMoveIds = ref<string[]>([])
const batchRenameOpen = ref(false)
const batchRenameIds = ref<string[]>([])

const selectedDevices = computed(() => {
  const idSet = new Set(store.selectedDeviceIds)
  return store.devices.filter((v) => idSet.has(v.device.id))
})

const selectedUntrustedCount = computed(
  () =>
    selectedDevices.value.filter(
      (v) => Boolean(v.status.host_key_challenge) && !v.status.host_key_challenge?.mismatch,
    ).length,
)

const selectedMismatchCount = computed(
  () =>
    selectedDevices.value.filter(
      (v) => Boolean(v.status.host_key_challenge?.mismatch),
    ).length,
)

const hasNarrowedFilters = computed(
  () =>
    store.searchQuery.trim() !== '' ||
    store.statusFilter !== 'all' ||
    store.versionFilter !== 'ALL' ||
    store.attentionCategory !== 'all',
)

const scopedHasCritical = computed(
  () => store.scopedAttentionBreakdown.security > 0 || store.scopedAttentionBreakdown.auth_failed > 0,
)

const scopedHostKeyDetail = computed(() => {
  const parts: string[] = []
  if (store.scopedAttentionBreakdown.security > 0) {
    parts.push(`指纹变更 ${store.scopedAttentionBreakdown.security}`)
  }
  if (store.scopedAttentionBreakdown.untrusted > 0) {
    parts.push(`首次待信任 ${store.scopedAttentionBreakdown.untrusted}`)
  }
  return parts.join(' · ')
})

const showActionStrip = computed(() => {
  if (store.statusFilter === 'attention') {
    return store.scopedAttentionCount > 0 || store.scopedAttentionBreakdown.installing > 0
  }
  return store.scopedHostKeyCount > 0 || store.scopedAttentionBreakdown.installing > 0
})

function resetViewFilters() {
  searchDraft.value = ''
  store.searchQuery = ''
  store.statusFilter = 'all'
  store.attentionCategory = 'all'
  store.versionFilter = 'ALL'
}

function openBatchDelete() {
  if (selectedDevices.value.length === 0) return
  store.openDeleteConfirm(selectedDevices.value)
}

async function handleBatchTrustHostKeys() {
  if (store.selectedDeviceIds.length === 0 || batchTrusting.value) return
  batchTrusting.value = true
  try {
    const res = await store.batchTrustHostKeys([...store.selectedDeviceIds])
    if (res.failed.length > 0) {
      message.warning(
        `批量信任完成：成功 ${res.succeeded} 台，失败 ${res.failed.length} 台${res.skippedMismatch > 0 ? `（跳过 ${res.skippedMismatch} 台指纹变更设备，需逐台核实）` : ''}`,
      )
    } else if (res.skippedMismatch > 0) {
      message.success(
        `已批量信任 ${res.succeeded} 台首次连接设备（跳过 ${res.skippedMismatch} 台高危指纹变更设备，请逐台核实）`,
      )
    } else {
      message.success(`已批量信任 ${res.succeeded} 台设备指纹并开始连接`)
    }
    store.clearSelectedDevices()
  } finally {
    batchTrusting.value = false
  }
}

function openMoveGroupForDevice(view: DeviceView) {
  groupMoveIds.value = [view.device.id]
  groupMoveOpen.value = true
}

function openBatchMoveGroup() {
  if (store.selectedDeviceIds.length === 0) return
  groupMoveIds.value = [...store.selectedDeviceIds]
  groupMoveOpen.value = true
}

function openBatchRename() {
  if (store.selectedDeviceIds.length === 0) return
  batchRenameIds.value = [...store.selectedDeviceIds]
  batchRenameOpen.value = true
}

function openBatchUpgrade() {
  if (store.selectedDeviceIds.length === 0) return
  store.openFirmwareUpgrade([...store.selectedDeviceIds])
}

function selectStatusFilter(f: StatusFilter) {
  store.statusFilter = f
  if (f !== 'attention') {
    store.attentionCategory = 'all'
  }
}

const pageSelectedCount = computed(
  () => pagedDevices.value.filter((v) => store.selectedDeviceIds.includes(v.device.id)).length,
)

const pageAllSelected = computed(
  () => pagedDevices.value.length > 0 && pageSelectedCount.value === pagedDevices.value.length,
)

const pageSomeSelected = computed(
  () => pageSelectedCount.value > 0 && !pageAllSelected.value,
)

function toggleSelectPage() {
  const pageIds = pagedDevices.value.map((v) => v.device.id)
  if (pageAllSelected.value) {
    store.selectDeviceIds(store.selectedDeviceIds.filter((id) => !pageIds.includes(id)))
  } else {
    store.selectDeviceIds(pageIds, true)
  }
}

const batchScopeIds = computed(() => [...store.selectedDeviceIds])

const reconnectPreview = computed(() => store.getReconnectPlan(batchScopeIds.value))

function openBatchModal(mode: 'disconnect' | 'reconnect') {
  if (store.selectedDeviceIds.length === 0) return
  persistManualDisconnect.value = false
  batchModalMode.value = mode
}

async function confirmBatchAction() {
  const ids = batchScopeIds.value
  if (ids.length === 0) return
  batchRunning.value = true
  try {
    if (batchModalMode.value === 'disconnect') {
      const res = await store.disconnectDevices(ids, {
        persistManualDisconnect: persistManualDisconnect.value,
      })
      message.info(
        persistManualDisconnect.value
          ? `已断开 ${res.disconnected} 台设备并记住手动断开状态`
          : `已临时断开 ${res.disconnected} 台设备（未影响其他页面与自动连接配置）`,
      )
    } else if (batchModalMode.value === 'reconnect') {
      const res = await store.reconnectDevices(ids)
      if (res.failed.length > 0) {
        message.warning(
          `重连完成：成功 ${res.succeeded} 台，失败 ${res.failed.length} 台（跳过正常画面 ${res.skippedStreaming} 台、离线 ${res.skippedOffline} 台）`,
        )
      } else {
        message.success(
          `重连完成：已发起 ${res.succeeded} 台（跳过正常画面 ${res.skippedStreaming} 台、离线 ${res.skippedOffline} 台）`,
        )
      }
    }
    batchModalMode.value = null
  } finally {
    batchRunning.value = false
  }
}

function syncFullscreen() {
  isFullscreen.value = document.fullscreenElement === overviewRef.value
}

onMounted(() => {
  document.addEventListener('fullscreenchange', syncFullscreen)
  document.addEventListener('visibilitychange', handleVisibilityChange)
  syncWarmPool()
  warmGcTimer = window.setInterval(syncWarmPool, 5000)
})
onBeforeUnmount(() => {
  document.removeEventListener('fullscreenchange', syncFullscreen)
  document.removeEventListener('visibilitychange', handleVisibilityChange)
  if (searchDebounceTimer !== null) clearTimeout(searchDebounceTimer)
  if (warmGcTimer !== null) clearInterval(warmGcTimer)
  if (navAwayTimer !== null) clearTimeout(navAwayTimer)
})

const pagedDevices = computed(() => {
  const start = (page.value - 1) * pageSize
  return store.filteredDevices.slice(start, start + pageSize)
})

watch(
  () => [
    pagedDevices.value.map((v) => v.device.id).join(','),
    Object.keys(store.desiredStreams)
      .filter((k) => store.desiredStreams[k])
      .sort()
      .join(','),
    store.devices.length,
  ],
  () => {
    syncWarmPool()
  },
)

watch(
  () => store.filteredDevices.length,
  () => {
    const maxPage = Math.max(1, Math.ceil(store.filteredDevices.length / pageSize))
    if (page.value > maxPage) page.value = maxPage
  },
)

async function handleConnect(id: string) {
  try {
    await store.connectStream(id)
  } catch (err: any) {
    message.error(err?.message || '连接设备失败')
  }
}

async function handleDisconnect(id: string) {
  await store.disconnectStream(id)
}

async function handleRevoke(id: string) {
  try {
    await store.stopAIControl(id)
    message.info('已停止 AI 控制，当前为只读观察')
  } catch (err: any) {
    message.error(err?.message || '停止 AI 控制失败')
  }
}

async function handleTakeover(id: string) {
  try {
    await store.takeoverControl(id)
    store.openDeviceControl(id)
    message.success('服务端已确认接管，你正在控制')
  } catch (err: any) {
    message.error(`人工接管失败（当前仍为只读观察）：${err?.message || '未知错误'}`)
  }
}

function handleConfirmHostKey(view: DeviceView) {
  if (view.status.host_key_challenge) {
    store.enqueueHostKeyPrompt(
      {
        deviceId: view.device.id,
        deviceName: view.device.name,
        challenge: view.status.host_key_challenge,
      },
      true,
      true,
    )
  }
}

async function handleInstallVnc(id: string, sudoPassword: string) {
  try {
    await store.startInstallVnc(id, sudoPassword)
    message.info('已开始在对应设备卡片后台安装 x11vnc')
  } catch (err: any) {
    message.error(err?.message || '触发安装 x11vnc 失败')
  }
}

function toggleFullscreen() {
  if (!overviewRef.value) return
  if (document.fullscreenElement) {
    document.exitFullscreen().catch(() => {})
  } else {
    overviewRef.value.requestFullscreen().catch(() => {})
  }
}
</script>

<template>
  <div ref="overviewRef" class="overview-wrap">
    <div class="overview-filter-bar">
      <div class="filter-bar-left">
        <NTag
          v-if="store.selectedGroup !== 'ALL'"
          size="small"
          type="info"
          closable
          class="scope-tag"
          :title="`当前作用域：${store.selectedGroup}（点击 × 返回全部设备）`"
          @close="store.selectedGroup = 'ALL'"
        >
          分组: {{ store.selectedGroup }}
        </NTag>

        <nav class="pc-seg" aria-label="设备状态过滤">
          <NButton
            size="tiny"
            :type="store.statusFilter === 'all' ? 'primary' : undefined"
            :secondary="store.statusFilter === 'all'"
            :quaternary="store.statusFilter !== 'all'"
            :aria-pressed="store.statusFilter === 'all'"
            :title="`当前分组共 ${store.groupDevices.length} 台 · 在线 ${store.scopedOnlineCount} 台 · 服务就绪 ${store.scopedVncReadyCount} 台`"
            @click="selectStatusFilter('all')"
          >
            <span>全部</span>
            <span class="mono seg-cnt">{{ store.groupDevices.length }}</span>
          </NButton>
          <NButton
            size="tiny"
            :class="{ 'seg-zero': store.scopedLiveFrameCount === 0 && store.statusFilter !== 'streaming' }"
            :type="store.statusFilter === 'streaming' ? 'primary' : undefined"
            :secondary="store.statusFilter === 'streaming'"
            :quaternary="store.statusFilter !== 'streaming'"
            :aria-pressed="store.statusFilter === 'streaming'"
            :title="`当前窗口实时画面 ${store.scopedLiveFrameCount} 台（远端服务就绪 ${store.scopedVncReadyCount} 台 / 设备在线 ${store.scopedOnlineCount} 台）`"
            @click="selectStatusFilter('streaming')"
          >
            <span class="dot dot-green" />
            <span>实时画面</span>
            <span class="mono seg-cnt">{{ store.scopedLiveFrameCount }}</span>
          </NButton>
          <NButton
            size="tiny"
            :class="{ 'seg-zero': store.scopedAttentionCount === 0 && store.statusFilter !== 'attention' }"
            :type="store.statusFilter === 'attention' ? 'primary' : undefined"
            :secondary="store.statusFilter === 'attention'"
            :quaternary="store.statusFilter !== 'attention'"
            :aria-pressed="store.statusFilter === 'attention'"
            @click="selectStatusFilter('attention')"
          >
            <span
              class="dot"
              :class="scopedHasCritical ? 'dot-red' : 'dot-amber'"
            />
            <span>待处理</span>
            <span class="mono seg-cnt">{{ store.scopedAttentionCount }}</span>
          </NButton>
          <NButton
            size="tiny"
            :class="{ 'seg-zero': store.scopedOfflineCount === 0 && store.statusFilter !== 'offline' }"
            :type="store.statusFilter === 'offline' ? 'primary' : undefined"
            :secondary="store.statusFilter === 'offline'"
            :quaternary="store.statusFilter !== 'offline'"
            :aria-pressed="store.statusFilter === 'offline'"
            @click="selectStatusFilter('offline')"
          >
            <span class="dot dot-offline" />
            <span>离线</span>
            <span class="mono seg-cnt">{{ store.scopedOfflineCount }}</span>
          </NButton>
        </nav>

        <NInput
          :value="searchDraft"
          size="small"
          clearable
          placeholder="搜索名称 / IP..."
          style="width: 196px"
          @update:value="onSearchInput"
        />

        <NTag
          v-if="store.versionFilter !== 'ALL'"
          size="small"
          closable
          @close="store.versionFilter = 'ALL'"
        >
          {{ store.versionFilter === '__EMPTY__' ? '未获取版本' : `v${store.versionFilter}` }}
        </NTag>

        <span
          v-if="hasNarrowedFilters"
          class="count-hint mono"
          :title="`当前匹配 ${store.filteredDevices.length} 台 · 当前作用域 ${store.groupDevices.length} 台 · 全局 ${store.devices.length} 台`"
        >
          显示 {{ store.filteredDevices.length }} / {{ store.groupDevices.length }} 台
        </span>
        <span
          v-else-if="store.selectedGroup !== 'ALL'"
          class="count-hint mono"
          :title="`当前分组 ${store.groupDevices.length} 台 · 全局共 ${store.devices.length} 台`"
        >
          共 {{ store.groupDevices.length }} 台（全局 {{ store.devices.length }} 台）
        </span>

        <NButton
          v-if="hasNarrowedFilters"
          size="tiny"
          quaternary
          type="primary"
          @click="resetViewFilters"
        >
          重置筛选
        </NButton>
      </div>

      <div class="filter-bar-right">
        <NButton
          v-if="pagedDevices.length > 0"
          size="small"
          :type="pageSelectedCount > 0 ? 'primary' : undefined"
          secondary
          :aria-pressed="pageAllSelected"
          @click="toggleSelectPage"
        >
          <span class="sel-chk" :class="{ checked: pageAllSelected || pageSomeSelected }" aria-hidden="true">
            <svg v-if="pageAllSelected" width="9" height="9" viewBox="0 0 12 12" fill="none" stroke="currentColor" stroke-width="2.2">
              <path d="M2 6.5 4.8 9 10 3" />
            </svg>
            <svg v-else-if="pageSomeSelected" width="9" height="9" viewBox="0 0 12 12" fill="none" stroke="currentColor" stroke-width="2.2">
              <path d="M2.5 6h7" />
            </svg>
          </span>
          <span>
            {{ pageAllSelected ? '取消全选' : pageSomeSelected ? `已选 ${store.selectedDeviceIds.length} 台` : '全选本页' }}
          </span>
        </NButton>

        <span v-if="pagedDevices.length > 0" class="pc-sep" aria-hidden="true" />
        <div class="pc-seg" role="group" aria-label="每行列数">
          <NButton
            size="tiny"
            class="pc-icon-btn"
            :type="store.effectiveGridCols <= 2 ? 'primary' : undefined"
            :secondary="store.effectiveGridCols <= 2"
            :quaternary="store.effectiveGridCols > 2"
            :disabled="2 > store.maxSupportedCols"
            :aria-label="2 > store.maxSupportedCols ? `当前视口宽度仅支持 ${store.maxSupportedCols} 列` : '2列视图'"
            :aria-pressed="store.effectiveGridCols <= 2"
            :title="2 > store.maxSupportedCols ? `当前视口宽度仅支持 ${store.maxSupportedCols} 列，拉宽窗口后自动恢复` : '2列视图'"
            @click="store.setGridCols(2)"
          >
            <svg width="14" height="14" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true">
              <rect x="1.5" y="1.5" width="5.5" height="5.5" rx="1.2" />
              <rect x="9" y="1.5" width="5.5" height="5.5" rx="1.2" />
              <rect x="1.5" y="9" width="5.5" height="5.5" rx="1.2" />
              <rect x="9" y="9" width="5.5" height="5.5" rx="1.2" />
            </svg>
          </NButton>
          <NButton
            size="tiny"
            class="pc-icon-btn"
            :type="store.effectiveGridCols === 3 ? 'primary' : undefined"
            :secondary="store.effectiveGridCols === 3"
            :quaternary="store.effectiveGridCols !== 3"
            :disabled="3 > store.maxSupportedCols"
            :aria-label="3 > store.maxSupportedCols ? `当前视口宽度最多支持 ${store.maxSupportedCols} 列` : '3列视图'"
            :aria-pressed="store.effectiveGridCols === 3"
            :title="3 > store.maxSupportedCols ? `当前视口宽度最多支持 ${store.maxSupportedCols} 列，拉宽窗口后自动恢复` : '3列视图'"
            @click="store.setGridCols(3)"
          >
            <svg width="14" height="14" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true">
              <rect x="1.5" y="1.5" width="3.5" height="3.5" rx="0.8" />
              <rect x="6.25" y="1.5" width="3.5" height="3.5" rx="0.8" />
              <rect x="11" y="1.5" width="3.5" height="3.5" rx="0.8" />
              <rect x="1.5" y="6.25" width="3.5" height="3.5" rx="0.8" />
              <rect x="6.25" y="6.25" width="3.5" height="3.5" rx="0.8" />
              <rect x="11" y="6.25" width="3.5" height="3.5" rx="0.8" />
              <rect x="1.5" y="11" width="3.5" height="3.5" rx="0.8" />
              <rect x="6.25" y="11" width="3.5" height="3.5" rx="0.8" />
              <rect x="11" y="11" width="3.5" height="3.5" rx="0.8" />
            </svg>
          </NButton>
          <NButton
            size="tiny"
            class="pc-icon-btn"
            :type="store.effectiveGridCols === 4 ? 'primary' : undefined"
            :secondary="store.effectiveGridCols === 4"
            :quaternary="store.effectiveGridCols !== 4"
            :disabled="4 > store.maxSupportedCols"
            :aria-label="4 > store.maxSupportedCols ? `当前视口宽度最多支持 ${store.maxSupportedCols} 列` : '4列视图'"
            :aria-pressed="store.effectiveGridCols === 4"
            :title="4 > store.maxSupportedCols ? `当前视口宽度最多支持 ${store.maxSupportedCols} 列，拉宽窗口后自动恢复` : '4列视图'"
            @click="store.setGridCols(4)"
          >
            <svg width="14" height="14" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true">
              <rect x="1" y="1" width="2.6" height="2.6" rx="0.6" />
              <rect x="4.8" y="1" width="2.6" height="2.6" rx="0.6" />
              <rect x="8.6" y="1" width="2.6" height="2.6" rx="0.6" />
              <rect x="12.4" y="1" width="2.6" height="2.6" rx="0.6" />
              <rect x="1" y="4.8" width="2.6" height="2.6" rx="0.6" />
              <rect x="4.8" y="4.8" width="2.6" height="2.6" rx="0.6" />
              <rect x="8.6" y="4.8" width="2.6" height="2.6" rx="0.6" />
              <rect x="12.4" y="4.8" width="2.6" height="2.6" rx="0.6" />
              <rect x="1" y="8.6" width="2.6" height="2.6" rx="0.6" />
              <rect x="4.8" y="8.6" width="2.6" height="2.6" rx="0.6" />
              <rect x="8.6" y="8.6" width="2.6" height="2.6" rx="0.6" />
              <rect x="12.4" y="8.6" width="2.6" height="2.6" rx="0.6" />
              <rect x="1" y="12.4" width="2.6" height="2.6" rx="0.6" />
              <rect x="4.8" y="12.4" width="2.6" height="2.6" rx="0.6" />
              <rect x="8.6" y="12.4" width="2.6" height="2.6" rx="0.6" />
              <rect x="12.4" y="12.4" width="2.6" height="2.6" rx="0.6" />
            </svg>
          </NButton>
        </div>

        <NButton
          size="small"
          :type="isFullscreen ? 'primary' : undefined"
          secondary
          :aria-pressed="isFullscreen"
          @click="toggleFullscreen"
        >
          <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <polyline points="15 3 21 3 21 9" />
            <polyline points="9 21 3 21 3 15" />
            <line x1="21" y1="3" x2="14" y2="10" />
            <line x1="3" y1="21" x2="10" y2="14" />
          </svg>
          <span>{{ isFullscreen ? '退出全屏' : '全屏' }}</span>
        </NButton>
      </div>
    </div>

    <DeviceBatchBar
      :count="store.selectedDeviceIds.length"
      :untrusted-count="selectedUntrustedCount"
      :mismatch-count="selectedMismatchCount"
      :trusting="batchTrusting"
      @trust-hostkeys="handleBatchTrustHostKeys"
      @upgrade="openBatchUpgrade"
      @reconnect="openBatchModal('reconnect')"
      @move-group="openBatchMoveGroup"
      @rename="openBatchRename"
      @disconnect="openBatchModal('disconnect')"
      @delete="openBatchDelete"
      @clear="store.clearSelectedDevices()"
    />

    <NAlert v-if="store.discoveryStatus?.warning" type="warning" size="small" :bordered="false">
      {{ store.discoveryStatus.warning }}
    </NAlert>

    <div
      v-if="showActionStrip"
      class="attention-strip"
      :class="{
        'tone-critical': scopedHasCritical,
        'tone-warning': !scopedHasCritical && (store.scopedAttentionCount > 0 || store.scopedHostKeyCount > 0),
      }"
    >
      <template v-if="store.statusFilter === 'attention'">
        <div class="att-left" role="group" aria-label="待处理分类筛选">
          <span class="att-label">按原因细分</span>
          <NButton
            size="tiny"
            :type="store.attentionCategory === 'all' ? 'primary' : undefined"
            :secondary="store.attentionCategory === 'all'"
            :quaternary="store.attentionCategory !== 'all'"
            :aria-pressed="store.attentionCategory === 'all'"
            @click="store.attentionCategory = 'all'"
          >
            全部 {{ store.scopedAttentionCount }}
          </NButton>
          <NButton
            v-if="store.scopedAttentionBreakdown.security > 0"
            size="tiny"
            type="error"
            :secondary="store.attentionCategory === 'security'"
            :quaternary="store.attentionCategory !== 'security'"
            :aria-pressed="store.attentionCategory === 'security'"
            @click="store.attentionCategory = 'security'"
          >
            指纹变更 {{ store.scopedAttentionBreakdown.security }}
          </NButton>
          <NButton
            v-if="store.scopedAttentionBreakdown.untrusted > 0"
            size="tiny"
            type="warning"
            :secondary="store.attentionCategory === 'untrusted'"
            :quaternary="store.attentionCategory !== 'untrusted'"
            :aria-pressed="store.attentionCategory === 'untrusted'"
            @click="store.attentionCategory = 'untrusted'"
          >
            首次待信任 {{ store.scopedAttentionBreakdown.untrusted }}
          </NButton>
          <NButton
            v-if="store.scopedAttentionBreakdown.vnc_missing > 0"
            size="tiny"
            type="warning"
            :secondary="store.attentionCategory === 'vnc_missing'"
            :quaternary="store.attentionCategory !== 'vnc_missing'"
            :aria-pressed="store.attentionCategory === 'vnc_missing'"
            @click="store.attentionCategory = 'vnc_missing'"
          >
            缺画面服务 {{ store.scopedAttentionBreakdown.vnc_missing }}
          </NButton>
          <NButton
            v-if="store.scopedAttentionBreakdown.auth_failed > 0"
            size="tiny"
            type="error"
            :secondary="store.attentionCategory === 'auth_failed'"
            :quaternary="store.attentionCategory !== 'auth_failed'"
            :aria-pressed="store.attentionCategory === 'auth_failed'"
            @click="store.attentionCategory = 'auth_failed'"
          >
            认证失败 {{ store.scopedAttentionBreakdown.auth_failed }}
          </NButton>
          <NButton
            v-if="store.scopedAttentionBreakdown.other > 0"
            size="tiny"
            type="error"
            :secondary="store.attentionCategory === 'other'"
            :quaternary="store.attentionCategory !== 'other'"
            :aria-pressed="store.attentionCategory === 'other'"
            @click="store.attentionCategory = 'other'"
          >
            其他 {{ store.scopedAttentionBreakdown.other }}
          </NButton>
        </div>

        <div class="att-right">
          <span v-if="store.scopedAttentionBreakdown.installing > 0" class="att-installing">
            后台安装中 {{ store.scopedAttentionBreakdown.installing }} 台
          </span>
          <NButton
            v-if="store.scopedHostKeyCount > 0"
            size="tiny"
            :type="store.scopedAttentionBreakdown.security > 0 ? 'error' : 'warning'"
            secondary
            @click="store.openHostKeyQueue(store.scopedDeviceIdSet)"
          >
            逐台确认指纹 ({{ store.scopedHostKeyCount }})
          </NButton>
        </div>
      </template>

      <template v-else>
        <div class="att-summary">
          <span class="dot" :class="scopedHasCritical ? 'dot-red' : 'dot-amber'" />
          <span v-if="store.scopedHostKeyCount > 0" class="att-summary-text">
            <strong>{{ store.scopedHostKeyCount }}</strong> 台设备需要确认 SSH 指纹
          </span>
          <span v-if="scopedHostKeyDetail" class="att-summary-detail">
            （{{ scopedHostKeyDetail }}）
          </span>
          <span v-if="store.scopedAttentionBreakdown.installing > 0" class="att-installing">
            后台安装中 {{ store.scopedAttentionBreakdown.installing }} 台
          </span>
        </div>

        <div class="att-right">
          <NButton
            v-if="store.scopedHostKeyCount > 0"
            size="tiny"
            :type="store.scopedAttentionBreakdown.security > 0 ? 'error' : 'warning'"
            secondary
            @click="store.openHostKeyQueue(store.scopedDeviceIdSet)"
          >
            逐台确认指纹 ({{ store.scopedHostKeyCount }})
          </NButton>
        </div>
      </template>
    </div>

    <div
      v-if="renderedCards.length > 0"
      v-show="store.filteredDevices.length > 0"
      class="device-grid"
      :style="{ gridTemplateColumns: `repeat(${store.effectiveGridCols}, minmax(0, 1fr))` }"
    >
      <PrinterCard
        v-for="item in renderedCards"
        :key="item.view.device.id"
        v-show="!item.isWarmHidden"
        :view="item.view"
        :cols="store.effectiveGridCols"
        :session-id="`${store.tabSessionId}:preview-${item.view.device.id}`"
        :stream-active="overviewStreamsAllowed && !!store.desiredStreams[item.view.device.id] && !isStreamBlocked(item.view)"
        :selectable="true"
        :selected="store.selectedDeviceIds.includes(item.view.device.id)"
        @update:selected="(checked) => store.toggleSelectDevice(item.view.device.id, checked)"
        @connect="handleConnect"
        @disconnect="handleDisconnect"
        @open-control="(id, req) => store.openDeviceControl(id, { requestControl: Boolean(req) })"
        @revoke-control="handleRevoke"
        @takeover-control="handleTakeover"
        @confirm-hostkey="handleConfirmHostKey"
        @install-vnc="handleInstallVnc"
        @open-settings="store.openSettings('credentials')"
        @move-group="openMoveGroupForDevice"
        @edit="(dev) => emit('edit-device', dev)"
        @delete="(v) => (store.deleteConfirmTarget = v)"
      />
    </div>

    <div v-if="store.loading && !store.initialLoaded && store.devices.length === 0" class="empty-wrap">
      <NSpace vertical align="center" size="small">
        <NSpin size="medium" />
        <span style="color: var(--pc-muted)">正在同步设备列表...</span>
      </NSpace>
    </div>

    <div v-else-if="!store.initialLoaded && store.lastError && store.devices.length === 0" class="empty-wrap">
      <NEmpty :description="`读取设备列表失败：${store.lastError}`">
        <template #extra>
          <NButton type="primary" size="small" :loading="store.loading" @click="store.refreshDevices().catch(() => {})">
            重新加载
          </NButton>
        </template>
      </NEmpty>
    </div>

    <div v-else-if="store.filteredDevices.length === 0" class="empty-wrap">
      <NEmpty
        :description="
          store.devices.length === 0
            ? '尚未管理任何打印机，可点击右上角「局域网发现」导入或手动添加'
            : '当前筛选条件下无匹配设备'
        "
      >
        <template #extra>
          <NSpace>
            <NButton v-if="store.devices.length > 0" size="small" secondary @click="store.clearFilters()">
              清空筛选
            </NButton>
            <NButton size="small" secondary @click="store.discoveryDrawerOpen = true">
              查看局域网发现 ({{ store.unmanagedDiscovered.length }})
            </NButton>
            <NButton type="primary" size="small" @click="emit('add-device')">手动添加打印机</NButton>
          </NSpace>
        </template>
      </NEmpty>
    </div>

    <div v-if="store.filteredDevices.length > pageSize" class="pager-row">
      <NPagination v-model:page="page" :page-size="pageSize" :item-count="store.filteredDevices.length" size="small" />
    </div>

    <NModal
      :show="batchModalMode !== null"
      preset="card"
      :title="batchModalMode === 'disconnect' ? `确认断开已选 ${batchScopeIds.length} 台画面连接` : `重连已选 ${batchScopeIds.length} 台在线设备`"
      style="width: 480px; max-width: 94vw"
      @update:show="(v: boolean) => { if (!v) batchModalMode = null }"
    >
      <div class="batch-modal-body">
        <div class="batch-target-list">
          已选设备（{{ selectedDevices.length }} 台）：
          {{ selectedDevices.slice(0, 8).map((v) => v.device.name).join('、') }}
          <template v-if="selectedDevices.length > 8">
            等 {{ selectedDevices.length }} 台
          </template>
        </div>

        <template v-if="batchModalMode === 'disconnect'">
          <NCheckbox v-model:checked="persistManualDisconnect" style="margin-top: 8px">
            记住手动断开状态（刷新页面后不再自动连屏，直到手动重新连接）
          </NCheckbox>
          <div class="batch-hint">
            未勾选时仅在当前窗口临时断开选定范围的画面，不影响刷新或自动重连设置。
          </div>
        </template>

        <template v-else-if="batchModalMode === 'reconnect'">
          <NAlert type="info" :bordered="false" size="small">
            将尝试重连 <strong>{{ reconnectPreview.targets.length }}</strong> 台在线且未正常出画设备
            （自动跳过 <strong>{{ reconnectPreview.skippedStreaming }}</strong> 台已正常画面、
            <strong>{{ reconnectPreview.skippedOffline }}</strong> 台离线设备）。
          </NAlert>
          <div v-if="reconnectPreview.targets.length > 0" class="batch-target-list">
            目标设备：{{ reconnectPreview.targets.slice(0, 8).map((v) => v.device.name).join('、') }}
            <template v-if="reconnectPreview.targets.length > 8">
              等 {{ reconnectPreview.targets.length }} 台
            </template>
          </div>
        </template>
      </div>

      <template #footer>
        <NSpace justify="end">
          <NButton @click="batchModalMode = null">取消</NButton>
          <NButton
            :type="batchModalMode === 'disconnect' ? 'error' : 'primary'"
            :loading="batchRunning"
            :disabled="batchModalMode === 'disconnect' ? batchScopeIds.length === 0 : reconnectPreview.targets.length === 0"
            @click="confirmBatchAction"
          >
            {{
              batchModalMode === 'disconnect'
                ? `确认断开 (${batchScopeIds.length} 台)`
                : `开始重连 (${reconnectPreview.targets.length} 台)`
            }}
          </NButton>
        </NSpace>
      </template>
    </NModal>

    <GroupMoveModal
      v-model:show="groupMoveOpen"
      :device-ids="groupMoveIds"
    />
    <BatchRenameModal
      v-model:show="batchRenameOpen"
      :device-ids="batchRenameIds"
      @renamed="store.clearSelectedDevices()"
    />
    <DeviceDeleteModal />
  </div>
</template>

<style scoped>
.overview-wrap {
  display: flex;
  flex-direction: column;
  gap: 12px;
  min-height: 100%;
  background: var(--pc-bg);
}
.overview-filter-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px 12px;
}
.filter-bar-left,
.filter-bar-right {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.seg-cnt {
  font-size: var(--pc-fs-meta);
  opacity: 0.85;
}
.seg-zero {
  opacity: 0.55;
}
.scope-tag {
  font-weight: 600;
}
.sel-chk {
  width: 13px;
  height: 13px;
  border-radius: 3px;
  border: 1.5px solid var(--pc-muted);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}
.sel-chk.checked {
  border-color: var(--pc-primary);
  background: var(--pc-primary);
  color: var(--pc-primary-fg);
}
.dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  flex-shrink: 0;
}
.dot-green {
  background: var(--pc-green);
}
.dot-amber {
  background: var(--pc-amber);
}
.dot-red {
  background: var(--pc-red);
}
.dot-offline {
  background: var(--pc-muted);
}
.grid-icon-btn {
  min-inline-size: 28px;
  padding: 0 5px;
}
.count-hint {
  font-size: 12px;
  color: var(--pc-muted);
  white-space: nowrap;
}
.empty-wrap {
  flex: 1;
  display: grid;
  place-items: center;
  min-height: 360px;
  border: 1px dashed var(--pc-border);
  border-radius: 10px;
  background: var(--pc-surface);
}
.device-grid {
  display: grid;
  gap: 14px;
  align-content: start;
}
.pager-row {
  display: flex;
  justify-content: flex-end;
  padding: 4px 0;
}
.batch-modal-body {
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.batch-field-label {
  font-size: 13px;
  font-weight: 600;
}
.batch-hint {
  font-size: 12px;
  color: var(--pc-muted);
}
.batch-target-list {
  font-size: 12px;
  color: var(--pc-text-secondary);
  line-height: 1.5;
}
.attention-strip {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 12px;
  padding: 6px 11px;
  border-radius: 7px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
}
.attention-strip.tone-critical {
  border-color: var(--pc-red-border);
  background: linear-gradient(90deg, var(--pc-red-soft), var(--pc-surface-alt) 45%);
}
.attention-strip.tone-warning {
  border-color: var(--pc-amber-border);
  background: linear-gradient(90deg, var(--pc-amber-soft), var(--pc-surface-alt) 45%);
}
.attention-strip.tone-subtle {
  border-style: dashed;
}
.att-left,
.att-right,
.att-summary {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}
.att-label {
  font-size: 12px;
  font-weight: 600;
  color: var(--pc-muted);
}
.att-summary-text {
  font-size: 12px;
  color: var(--pc-text-secondary);
}
.att-summary-text strong {
  color: var(--pc-text);
  font-weight: 600;
}
.att-summary-detail {
  font-size: 12px;
  color: var(--pc-muted);
}
.att-installing {
  font-size: 12px;
  color: var(--pc-muted);
}
.warm-pool-hidden {
  display: none;
}
</style>
