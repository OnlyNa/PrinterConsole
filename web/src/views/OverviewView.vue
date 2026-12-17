<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { NAlert, NButton, NCheckbox, NEmpty, NInput, NModal, NPagination, NRadio, NRadioGroup, NSelect, NSpace, NSpin, useMessage } from 'naive-ui'
import PrinterCard from '../components/PrinterCard.vue'
import { useConsoleStore } from '../stores/console'
import type { Device, DeviceView } from '../types'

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

const MAX_WARM_SESSIONS = 24
const WARM_IDLE_TTL_MS = 45_000
const warmLastSeen = ref<Record<string, number>>({})
let warmGcTimer: number | null = null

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

  const next: Record<string, number> = {}
  for (const id of activePageIds) {
    if (desiredSet.has(id)) {
      next[id] = now
    }
  }
  const hiddenCandidates: Array<{ id: string; ts: number }> = []
  for (const [id, ts] of Object.entries(warmLastSeen.value)) {
    if (activePageIds.has(id) || !desiredSet.has(id)) continue
    if (now - ts < WARM_IDLE_TTL_MS) {
      hiddenCandidates.push({ id, ts })
    }
  }
  hiddenCandidates.sort((a, b) => b.ts - a.ts)
  const room = Math.max(0, MAX_WARM_SESSIONS - Object.keys(next).length)
  for (const item of hiddenCandidates.slice(0, room)) {
    next[item.id] = item.ts
  }
  warmLastSeen.value = next
}

const warmHiddenDevices = computed(() => {
  const pagedSet = new Set(pagedDevices.value.map((v) => v.device.id))
  return store.devices.filter(
    (v) =>
      !pagedSet.has(v.device.id) &&
      Boolean(warmLastSeen.value[v.device.id]) &&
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
const deleteConfirmTarget = ref<DeviceView | null>(null)
const deletingDevice = ref(false)

async function confirmDeleteDevice() {
  const target = deleteConfirmTarget.value
  if (!target || deletingDevice.value) return
  deletingDevice.value = true
  try {
    await store.deleteDevice(target.device.id)
    message.success(`已删除 ${target.device.name}`)
    deleteConfirmTarget.value = null
  } catch (err: any) {
    message.error(err?.message || '删除设备失败')
  } finally {
    deletingDevice.value = false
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
  syncWarmPool()
  warmGcTimer = window.setInterval(syncWarmPool, 5000)
})
onBeforeUnmount(() => {
  document.removeEventListener('fullscreenchange', syncFullscreen)
  if (searchDebounceTimer !== null) clearTimeout(searchDebounceTimer)
  if (warmGcTimer !== null) clearInterval(warmGcTimer)
})

const groupOptions = computed(() => [
  { label: `全部分组 (${store.devices.length})`, value: 'ALL' },
  ...store.groups.map((g) => ({ label: `${g.name} (${g.count})`, value: g.name })),
])

const pagedDevices = computed(() => {
  const start = (page.value - 1) * pageSize
  return store.filteredDevices.slice(start, start + pageSize)
})

watch([pagedDevices, () => store.desiredStreams, () => store.devices.length], () => {
  syncWarmPool()
}, { deep: true })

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

    <NAlert v-if="store.discoveryStatus?.warning" type="warning" size="small" :bordered="false">
      {{ store.discoveryStatus.warning }}
    </NAlert>

    <div v-if="store.attentionCount > 0 || store.attentionBreakdown.installing > 0" class="attention-strip">
      <button
        type="button"
        class="att-chip"
        :class="{ active: store.statusFilter === 'attention' && store.attentionCategory === 'all' }"
        @click="store.statusFilter = 'attention'; store.attentionCategory = 'all'"
      >
        全部待处理 ({{ store.attentionCount }})
      </button>
      <button
        v-if="store.attentionBreakdown.security > 0"
        type="button"
        class="att-chip danger"
        :class="{ active: store.statusFilter === 'attention' && store.attentionCategory === 'security' }"
        @click="store.statusFilter = 'attention'; store.attentionCategory = 'security'"
      >
        指纹/身份异常 ({{ store.attentionBreakdown.security }})
      </button>
      <button
        v-if="store.attentionBreakdown.untrusted > 0"
        type="button"
        class="att-chip warn"
        :class="{ active: store.statusFilter === 'attention' && store.attentionCategory === 'untrusted' }"
        @click="store.statusFilter = 'attention'; store.attentionCategory = 'untrusted'"
      >
        待首次信任 ({{ store.attentionBreakdown.untrusted }})
      </button>
      <button
        v-if="store.attentionBreakdown.vnc_missing > 0"
        type="button"
        class="att-chip warn"
        :class="{ active: store.statusFilter === 'attention' && store.attentionCategory === 'vnc_missing' }"
        @click="store.statusFilter = 'attention'; store.attentionCategory = 'vnc_missing'"
      >
        缺少画面服务 ({{ store.attentionBreakdown.vnc_missing }})
      </button>
      <button
        v-if="store.attentionBreakdown.auth_failed > 0"
        type="button"
        class="att-chip danger"
        :class="{ active: store.statusFilter === 'attention' && store.attentionCategory === 'auth_failed' }"
        @click="store.statusFilter = 'attention'; store.attentionCategory = 'auth_failed'"
      >
        SSH 认证失败 ({{ store.attentionBreakdown.auth_failed }})
      </button>
      <button
        v-if="store.attentionBreakdown.other > 0"
        type="button"
        class="att-chip danger"
        :class="{ active: store.statusFilter === 'attention' && store.attentionCategory === 'other' }"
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
        :stream-active="!!store.desiredStreams[item.view.device.id] && store.activeControlDeviceId !== item.view.device.id"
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
        @edit="(dev) => emit('edit-device', dev)"
        @delete="(v) => (deleteConfirmTarget = v)"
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

    <NModal
      :show="deleteConfirmTarget !== null"
      preset="card"
      title="确认删除设备"
      style="width: 440px; max-width: 94vw"
      @update:show="(v: boolean) => { if (!v) deleteConfirmTarget = null }"
    >
      <div v-if="deleteConfirmTarget">
        确定删除设备 <strong>{{ deleteConfirmTarget.device.name }}</strong>（<span class="mono">{{ deleteConfirmTarget.device.host }}</span>）吗？会立即断开相关控制与画面连接，历史审计记录仍将保留。
      </div>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="deleteConfirmTarget = null">取消</NButton>
          <NButton type="error" :loading="deletingDevice" @click="confirmDeleteDevice">确认删除</NButton>
        </NSpace>
      </template>
    </NModal>
  </div>
</template>

<style scoped>
.overview-wrap {
  display: flex;
  flex-direction: column;
  gap: 14px;
  min-height: 100%;
  background: var(--pc-bg);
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
  height: 26px;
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
.att-chip {
  height: 26px;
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
