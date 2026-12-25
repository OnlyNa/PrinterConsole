<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { NAlert, NButton, NCheckbox, NEmpty, NInput, NModal, NPagination, NRadio, NRadioGroup, NSelect, NSpace, NSpin, NTag, useMessage } from 'naive-ui'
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

type BatchScope = 'page' | 'filtered' | 'selected'
const batchModalMode = ref<'disconnect' | 'reconnect' | null>(null)
const batchScope = ref<BatchScope>('page')
const persistManualDisconnect = ref(false)
const batchRunning = ref(false)
const groupMoveOpen = ref(false)
const groupMoveIds = ref<string[]>([])

const statusLabels: Record<StatusFilter, string> = {
  all: '全部',
  streaming: '本窗画面',
  attention: '待处理',
  offline: '离线',
}

const hasActiveFilters = computed(
  () =>
    store.searchQuery.trim() !== '' ||
    store.selectedGroup !== 'ALL' ||
    store.statusFilter !== 'all' ||
    store.versionFilter !== 'ALL' ||
    store.attentionCategory !== 'all',
)

function openMoveGroupForDevice(view: DeviceView) {
  groupMoveIds.value = [view.device.id]
  groupMoveOpen.value = true
}

function openBatchMoveGroup() {
  if (store.selectedDeviceIds.length === 0) return
  groupMoveIds.value = [...store.selectedDeviceIds]
  groupMoveOpen.value = true
}

function selectStatusFilter(f: StatusFilter) {
  store.statusFilter = f
  if (f !== 'attention') {
    store.attentionCategory = 'all'
  }
}

const pageAllSelected = computed(
  () =>
    pagedDevices.value.length > 0 &&
    pagedDevices.value.every((v) => store.selectedDeviceIds.includes(v.device.id)),
)

function toggleSelectPage() {
  const pageIds = pagedDevices.value.map((v) => v.device.id)
  if (pageAllSelected.value) {
    store.selectDeviceIds(store.selectedDeviceIds.filter((id) => !pageIds.includes(id)))
  } else {
    store.selectDeviceIds(pageIds, true)
  }
}

const batchScopeIds = computed(() => {
  if (batchScope.value === 'selected') return [...store.selectedDeviceIds]
  if (batchScope.value === 'filtered') return store.filteredDevices.map((v) => v.device.id)
  return pagedDevices.value.map((v) => v.device.id)
})

const reconnectPreview = computed(() => store.getReconnectPlan(batchScopeIds.value))

function openBatchModal(mode: 'disconnect' | 'reconnect') {
  batchScope.value = store.selectedDeviceIds.length > 0 ? 'selected' : 'page'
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

const groupOptions = computed(() => [
  { label: `全部分组 (${store.devices.length})`, value: 'ALL' },
  ...store.groups.map((g) => ({ label: `${g.name} (${g.count})`, value: g.name })),
])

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
      <nav class="seg-strip" aria-label="设备状态过滤">
        <button
          type="button"
          class="seg-btn"
          :class="{ active: store.statusFilter === 'all' }"
          :aria-pressed="store.statusFilter === 'all'"
          :title="`已管理设备 ${store.devices.length} 台 · 在线 ${store.onlineCount} 台 · 服务就绪 ${store.vncReadyCount} 台`"
          @click="selectStatusFilter('all')"
        >
          <span>已管理</span>
          <span class="mono seg-cnt">{{ store.devices.length }}</span>
        </button>
        <button
          type="button"
          class="seg-btn"
          :class="{ active: store.statusFilter === 'streaming' }"
          :aria-pressed="store.statusFilter === 'streaming'"
          :title="`当前窗口实时画面 ${store.liveFrameCount} 台（远端服务就绪 ${store.vncReadyCount} 台 / 设备在线 ${store.onlineCount} 台）`"
          @click="selectStatusFilter('streaming')"
        >
          <span class="dot dot-green" />
          <span>本窗画面</span>
          <span class="mono seg-cnt">{{ store.liveFrameCount }}</span>
        </button>
        <span class="seg-substat mono" title="远端设备在线数 / x11vnc 服务就绪数">
          在线 {{ store.onlineCount }} · 就绪 {{ store.vncReadyCount }}
        </span>
        <button
          type="button"
          class="seg-btn"
          :class="{ active: store.statusFilter === 'attention' }"
          :aria-pressed="store.statusFilter === 'attention'"
          @click="selectStatusFilter('attention')"
        >
          <span
            class="dot"
            :class="store.attentionBreakdown.security > 0 || store.attentionBreakdown.auth_failed > 0 ? 'dot-red' : 'dot-amber'"
          />
          <span>待处理</span>
          <span class="mono seg-cnt">{{ store.attentionCount }}</span>
        </button>
        <button
          type="button"
          class="seg-btn"
          :class="{ active: store.statusFilter === 'offline' }"
          :aria-pressed="store.statusFilter === 'offline'"
          @click="selectStatusFilter('offline')"
        >
          <span class="dot dot-red" />
          <span>离线</span>
          <span class="mono seg-cnt">{{ store.offlineCount }}</span>
        </button>
      </nav>

      <div class="seg-strip grid-switcher" role="group" aria-label="每行列数">
        <button
          type="button"
          class="grid-icon-btn"
          :class="{ active: store.effectiveGridCols <= 2 }"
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
        </button>
        <button
          type="button"
          class="grid-icon-btn"
          :class="{ active: store.effectiveGridCols === 3 }"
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
        </button>
        <button
          type="button"
          class="grid-icon-btn"
          :class="{ active: store.effectiveGridCols === 4 }"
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
        </button>
      </div>
    </div>

    <div class="subbar">
      <div class="subbar-left">
        <NInput
          :value="searchDraft"
          size="small"
          clearable
          placeholder="搜索名称 / IP / 分组..."
          style="width: 220px"
          @update:value="onSearchInput"
        />
        <NSelect
          v-model:value="store.selectedGroup"
          size="small"
          :options="groupOptions"
          style="width: 170px"
        />
        <span class="count-hint">共 {{ store.filteredDevices.length }} 台</span>
        <NButton v-if="pagedDevices.length > 0" size="tiny" quaternary @click="toggleSelectPage">
          {{ pageAllSelected ? '取消本页全选' : '全选本页' }}
        </NButton>
        <template v-if="store.selectedDeviceIds.length > 0">
          <span class="count-hint">已选 {{ store.selectedDeviceIds.length }} 台</span>
          <NButton size="tiny" secondary @click="openBatchMoveGroup">移动分组</NButton>
          <NButton size="tiny" quaternary @click="store.clearSelectedDevices()">清空</NButton>
        </template>
      </div>

      <div class="subbar-dock">
        <button class="dock-btn" type="button" @click="openBatchModal('reconnect')">
          <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <path d="M21 12a9 9 0 1 1-9-9c2.52 0 4.93 1 6.74 2.74L21 8" />
            <path d="M21 3v5h-5" />
          </svg>
          <span>重连在线</span>
        </button>
        <span class="dock-sep" />
        <button class="dock-btn danger" type="button" @click="openBatchModal('disconnect')">
          <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <path d="M18.36 6.64a9 9 0 1 1-12.73 0" />
            <line x1="12" y1="2" x2="12" y2="12" />
          </svg>
          <span>批量断开</span>
        </button>
        <span class="dock-sep" />
        <button class="dock-btn" :class="{ active: isFullscreen }" type="button" @click="toggleFullscreen">
          <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <polyline points="15 3 21 3 21 9" />
            <polyline points="9 21 3 21 3 15" />
            <line x1="21" y1="3" x2="14" y2="10" />
            <line x1="3" y1="21" x2="10" y2="14" />
          </svg>
          <span>{{ isFullscreen ? '退出全屏' : '全屏' }}</span>
        </button>
      </div>
    </div>

    <div v-if="hasActiveFilters" class="active-filter-chips">
      <NTag v-if="store.searchQuery.trim()" size="small" closable @close="store.searchQuery = ''">
        关键词: {{ store.searchQuery.trim() }}
      </NTag>
      <NTag v-if="store.selectedGroup !== 'ALL'" size="small" closable @close="store.selectedGroup = 'ALL'">
        分组: {{ store.selectedGroup }}
      </NTag>
      <NTag
        v-if="store.statusFilter !== 'all'"
        size="small"
        closable
        @close="store.statusFilter = 'all'; store.attentionCategory = 'all'"
      >
        状态: {{ statusLabels[store.statusFilter] }}
      </NTag>
      <NTag
        v-if="store.versionFilter !== 'ALL'"
        size="small"
        closable
        @close="store.versionFilter = 'ALL'"
      >
        固件版本: {{ store.versionFilter === '__EMPTY__' ? '未获取版本' : `v${store.versionFilter}` }}
      </NTag>
      <NButton size="tiny" quaternary type="primary" @click="store.clearFilters()">清空筛选</NButton>
    </div>

    <NAlert v-if="store.discoveryStatus?.warning" type="warning" size="small" :bordered="false">
      {{ store.discoveryStatus.warning }}
    </NAlert>

    <div v-if="store.attentionCount > 0 || store.attentionBreakdown.installing > 0" class="attention-strip">
      <button
        type="button"
        class="att-chip"
        :class="{ active: store.statusFilter === 'attention' && store.attentionCategory === 'all' }"
        :aria-pressed="store.statusFilter === 'attention' && store.attentionCategory === 'all'"
        @click="store.statusFilter = 'attention'; store.attentionCategory = 'all'"
      >
        全部待处理 ({{ store.attentionCount }})
      </button>
      <button
        v-if="store.attentionBreakdown.security > 0"
        type="button"
        class="att-chip danger"
        :class="{ active: store.statusFilter === 'attention' && store.attentionCategory === 'security' }"
        :aria-pressed="store.statusFilter === 'attention' && store.attentionCategory === 'security'"
        @click="store.statusFilter = 'attention'; store.attentionCategory = 'security'"
      >
        指纹/身份异常 ({{ store.attentionBreakdown.security }})
      </button>
      <button
        v-if="store.attentionBreakdown.untrusted > 0"
        type="button"
        class="att-chip warn"
        :class="{ active: store.statusFilter === 'attention' && store.attentionCategory === 'untrusted' }"
        :aria-pressed="store.statusFilter === 'attention' && store.attentionCategory === 'untrusted'"
        @click="store.statusFilter = 'attention'; store.attentionCategory = 'untrusted'"
      >
        待首次信任 ({{ store.attentionBreakdown.untrusted }})
      </button>
      <button
        v-if="store.attentionBreakdown.vnc_missing > 0"
        type="button"
        class="att-chip warn"
        :class="{ active: store.statusFilter === 'attention' && store.attentionCategory === 'vnc_missing' }"
        :aria-pressed="store.statusFilter === 'attention' && store.attentionCategory === 'vnc_missing'"
        @click="store.statusFilter = 'attention'; store.attentionCategory = 'vnc_missing'"
      >
        缺少画面服务 ({{ store.attentionBreakdown.vnc_missing }})
      </button>
      <button
        v-if="store.attentionBreakdown.auth_failed > 0"
        type="button"
        class="att-chip danger"
        :class="{ active: store.statusFilter === 'attention' && store.attentionCategory === 'auth_failed' }"
        :aria-pressed="store.statusFilter === 'attention' && store.attentionCategory === 'auth_failed'"
        @click="store.statusFilter = 'attention'; store.attentionCategory = 'auth_failed'"
      >
        SSH 认证失败 ({{ store.attentionBreakdown.auth_failed }})
      </button>
      <button
        v-if="store.attentionBreakdown.other > 0"
        type="button"
        class="att-chip danger"
        :class="{ active: store.statusFilter === 'attention' && store.attentionCategory === 'other' }"
        :aria-pressed="store.statusFilter === 'attention' && store.attentionCategory === 'other'"
        @click="store.statusFilter = 'attention'; store.attentionCategory = 'other'"
      >
        其他故障 ({{ store.attentionBreakdown.other }})
      </button>
      <span v-if="store.attentionBreakdown.installing > 0" class="att-installing">
        后台安装服务中 {{ store.attentionBreakdown.installing }} 台
      </span>
      <NButton
        v-if="store.hostKeyQueue.length + store.hostKeyMismatches.length > 0"
        size="tiny"
        type="warning"
        secondary
        @click="store.openHostKeyQueue()"
      >
        逐台确认指纹 ({{ store.hostKeyQueue.length + store.hostKeyMismatches.length }})
      </NButton>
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
      :title="batchModalMode === 'disconnect' ? '确认批量断开画面连接' : '重连在线设备'"
      style="width: 480px; max-width: 94vw"
      @update:show="(v: boolean) => { if (!v) batchModalMode = null }"
    >
      <div class="batch-modal-body">
        <div class="batch-field-label">选择作用范围：</div>
        <NRadioGroup v-model:value="batchScope">
          <NSpace vertical size="small">
            <NRadio value="page">
              仅本页设备（当前第 {{ page }} 页，共 {{ pagedDevices.length }} 台）
            </NRadio>
            <NRadio value="filtered">
              全部筛选结果（共 {{ store.filteredDevices.length }} 台，含其他分页）
            </NRadio>
            <NRadio value="selected" :disabled="store.selectedDeviceIds.length === 0">
              已选设备（{{ store.selectedDeviceIds.length }} 台）
            </NRadio>
          </NSpace>
        </NRadioGroup>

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
.seg-strip {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 3px;
  border-radius: 8px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
  flex-wrap: wrap;
}
.seg-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 4px 9px;
  border-radius: 6px;
  border: none;
  background: transparent;
  color: var(--pc-muted);
  font-size: 12px;
  cursor: pointer;
  transition: color 0.15s, background-color 0.15s;
}
.seg-btn:hover {
  color: var(--pc-text);
}
.seg-btn.active {
  background: var(--pc-surface);
  color: var(--pc-text);
  font-weight: 500;
}
.seg-cnt {
  font-size: var(--pc-fs-meta);
  opacity: 0.85;
}
.seg-substat {
  font-size: 12px;
  color: var(--pc-muted);
  padding: 0 8px;
  white-space: nowrap;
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
.grid-icon-btn {
  width: 28px;
  height: 28px;
  border-radius: 5px;
  border: none;
  background: transparent;
  color: var(--pc-muted);
  display: grid;
  place-items: center;
  cursor: pointer;
  transition: all 0.15s;
}
.grid-icon-btn:hover:not(:disabled) {
  color: var(--pc-text);
}
.grid-icon-btn:disabled {
  opacity: 0.35;
  cursor: not-allowed;
}
.grid-icon-btn.active {
  background: rgba(52, 211, 153, 0.14);
  color: var(--pc-green);
}
.subbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px;
}
.subbar-left {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
.count-hint {
  font-size: 12px;
  color: var(--pc-muted);
}
.subbar-dock {
  display: inline-flex;
  align-items: center;
  padding: 3px;
  border-radius: 9px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  gap: 2px;
}
.dock-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 28px;
  padding: 0 10px;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--pc-muted);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: background 0.15s ease, color 0.15s ease;
}
.dock-btn:hover {
  background: var(--pc-hover);
  color: var(--pc-text);
}
.dock-btn.active {
  background: var(--pc-surface-alt);
  color: var(--pc-green);
}
.dock-btn.danger:hover {
  background: rgba(248, 113, 113, 0.12);
  color: var(--pc-red);
}
.dock-sep {
  width: 1px;
  height: 14px;
  background: var(--pc-border);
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
  gap: 6px;
}
.active-filter-chips {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}
.att-chip {
  height: 28px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  color: var(--pc-text-secondary);
  font-size: 12px;
  cursor: pointer;
}
.att-chip.danger {
  border-color: rgba(248, 113, 113, 0.35);
  color: var(--pc-red);
}
.att-chip.warn {
  border-color: rgba(245, 158, 11, 0.35);
  color: var(--pc-amber);
}
.att-chip.active {
  background: var(--pc-surface-alt);
  border-color: var(--pc-blue);
  font-weight: 600;
}
.att-installing {
  font-size: 12px;
  color: var(--pc-muted);
  margin-left: auto;
}
.warm-pool-hidden {
  display: none;
}
</style>
