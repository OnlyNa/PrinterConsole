<script setup lang="ts">
import { computed, h, ref, watch } from 'vue'
import { NButton, NDataTable, NDropdown, NEmpty, NInput, NInputNumber, NModal, NRadio, NRadioGroup, NSelect, NSpace, NSpin, NTag, useMessage } from 'naive-ui'
import type { DataTableColumns, DataTableRowKey, DropdownOption } from 'naive-ui'
import GroupMoveModal from '../components/GroupMoveModal.vue'
import { useConsoleStore } from '../stores/console'
import { getAiModeMeta, getDeviceStatusMeta } from '../utils/statusMeta'
import type { Device, DeviceView, StatusFilter } from '../types'

const emit = defineEmits<{
  (e: 'add'): void
  (e: 'edit', dev: Device): void
}>()

const store = useConsoleStore()
const message = useMessage()
const testingId = ref<string | null>(null)
const deleteConfirmTarget = ref<DeviceView | null>(null)
const deletingDevice = ref(false)
const checkedRowKeys = ref<DataTableRowKey[]>([])
const groupMoveOpen = ref(false)
const groupMoveIds = ref<string[]>([])
const batchRenameOpen = ref(false)
const renameMode = ref<'sequence' | 'ip_last'>('sequence')
const renamePrefix = ref('东区-')
const renameStart = ref(1)
const renameSuffix = ref('号机')
const renamingBatch = ref(false)

const groupOptions = computed(() => [
  { label: `全部分组 (${store.devices.length})`, value: 'ALL' },
  ...store.groups.map((g) => ({ label: `${g.name} (${g.count})`, value: g.name })),
])

const statusOptions: Array<{ label: string; value: StatusFilter }> = [
  { label: '全部状态', value: 'all' },
  { label: '本窗画面中', value: 'streaming' },
  { label: '待处理异常', value: 'attention' },
  { label: '离线设备', value: 'offline' },
]

const statusLabels: Record<StatusFilter, string> = {
  all: '全部状态',
  streaming: '本窗画面中',
  attention: '待处理异常',
  offline: '离线设备',
}

function normalizeFirmwareVersion(ver?: string): string {
  return (ver || '').trim().replace(/^v/i, '')
}

function getDeviceFirmwareVersion(r: DeviceView): string {
  return normalizeFirmwareVersion(r.status.firmware_version || r.device.firmware_version)
}

const versionOptions = computed(() => {
  const counts = new Map<string, number>()
  let emptyCount = 0
  for (const r of store.devices) {
    const v = getDeviceFirmwareVersion(r)
    if (!v) {
      emptyCount += 1
    } else {
      counts.set(v, (counts.get(v) || 0) + 1)
    }
  }
  const sorted = Array.from(counts.keys()).sort((a, b) => b.localeCompare(a, undefined, { numeric: true }))
  const opts = [
    { label: `全部版本 (${store.devices.length})`, value: 'ALL' },
    ...sorted.map((v) => ({ label: `v${v} (${counts.get(v)})`, value: v })),
  ]
  if (emptyCount > 0) {
    opts.push({ label: `未获取版本 (${emptyCount})`, value: '__EMPTY__' })
  }
  return opts
})

watch(versionOptions, (opts) => {
  if (store.versionFilter !== 'ALL' && !opts.some((o) => o.value === store.versionFilter)) {
    store.versionFilter = 'ALL'
  }
})

const hasActiveFilters = computed(
  () =>
    store.searchQuery.trim() !== '' ||
    store.selectedGroup !== 'ALL' ||
    store.statusFilter !== 'all' ||
    store.versionFilter !== 'ALL' ||
    store.attentionCategory !== 'all',
)

const selectedDevicesForRename = computed(() => {
  const keySet = new Set(checkedRowKeys.value.map(String))
  return store.filteredDevices.filter((v) => keySet.has(v.device.id))
})

const renamePreviewList = computed(() =>
  selectedDevicesForRename.value.map((v, idx) => {
    const token =
      renameMode.value === 'sequence'
        ? String(renameStart.value + idx).padStart(2, '0')
        : v.device.host.split('.').pop() || String(idx + 1)
    return {
      id: v.device.id,
      host: v.device.host,
      oldName: v.device.name,
      newName: `${renamePrefix.value}${token}${renameSuffix.value}`.trim(),
    }
  }),
)

function openBatchRename() {
  if (checkedRowKeys.value.length === 0) {
    message.info('请先勾选需要批量重命名的设备')
    return
  }
  batchRenameOpen.value = true
}

function openBatchMoveGroup() {
  if (checkedRowKeys.value.length === 0) {
    message.info('请先勾选需要移动分组的设备')
    return
  }
  groupMoveIds.value = checkedRowKeys.value.map(String)
  groupMoveOpen.value = true
}

function openSingleMoveGroup(r: DeviceView) {
  groupMoveIds.value = [r.device.id]
  groupMoveOpen.value = true
}

function handleGroupMoved() {
  if (groupMoveIds.value.length > 1) {
    checkedRowKeys.value = []
  }
  groupMoveIds.value = []
}

async function applyBatchRename() {
  renamingBatch.value = true
  let ok = 0
  let fail = 0
  try {
    for (const item of renamePreviewList.value) {
      if (!item.newName) continue
      try {
        await store.renameDevice(item.id, item.newName)
        ok++
      } catch {
        fail++
      }
    }
    if (fail > 0) {
      message.warning(`批量重命名完成：成功 ${ok} 台，失败 ${fail} 台`)
    } else {
      message.success(`已批量重命名 ${ok} 台设备`)
    }
    batchRenameOpen.value = false
    checkedRowKeys.value = []
  } finally {
    renamingBatch.value = false
  }
}

async function handleTest(v: DeviceView) {
  testingId.value = v.device.id
  try {
    const res = await store.testDevice(v.device.id)
    if (res.ok) {
      message.success(`${v.device.name} 测试通过 (${res.status.summary_status})`)
    } else {
      message.warning(`${v.device.name}: ${res.error || res.status.last_error}`)
    }
  } catch (err: any) {
    message.error(err?.message || '测试失败')
  } finally {
    testingId.value = null
  }
}

async function handleConnect(v: DeviceView) {
  try {
    await store.connectStream(v.device.id)
    store.openDeviceControl(v.device.id, { requestControl: true })
  } catch (err: any) {
    message.error(err?.message || '连接失败')
  }
}

async function handleDelete(v: DeviceView) {
  await store.deleteDevice(v.device.id)
  message.success(`已删除 ${v.device.name}`)
}

async function confirmDeleteDevice() {
  const target = deleteConfirmTarget.value
  if (!target || deletingDevice.value) return
  deletingDevice.value = true
  try {
    await handleDelete(target)
    deleteConfirmTarget.value = null
  } catch (err: any) {
    message.error(err?.message || '删除设备失败')
  } finally {
    deletingDevice.value = false
  }
}

function rowMoreOptions(r: DeviceView): DropdownOption[] {
  const streamOn = !!store.desiredStreams[r.device.id]
  return [
    { label: testingId.value === r.device.id ? '正在测试...' : '测试连接', key: 'test' },
    { label: '移动分组', key: 'move_group' },
    { label: '编辑设备', key: 'edit' },
    streamOn ? { label: '断开预览流', key: 'disconnect' } : { label: '建立连接', key: 'connect' },
    { type: 'divider', key: 'div-danger' },
    { label: '删除设备', key: 'delete', props: { style: 'color: var(--pc-red)' } },
  ]
}

async function handleRowMoreSelect(key: string, r: DeviceView) {
  switch (key) {
    case 'test':
      await handleTest(r)
      break
    case 'move_group':
      openSingleMoveGroup(r)
      break
    case 'edit':
      emit('edit', r.device)
      break
    case 'connect':
      await store.connectStream(r.device.id).catch((err: any) => message.error(err?.message || '连接失败'))
      break
    case 'disconnect':
      await store.disconnectDevices([r.device.id], { persistManualDisconnect: false }).catch(() => {})
      message.info(`已断开 ${r.device.name}`)
      break
    case 'delete':
      deleteConfirmTarget.value = r
      break
  }
}

const pageSize = 20

const tablePagination = computed(() => ({
  page: store.devicesPage,
  pageSize,
  'onUpdate:page': (p: number) => {
    store.devicesPage = p
  },
}))

watch(
  () => store.filteredDevices.length,
  (total) => {
    const maxPage = Math.max(1, Math.ceil(total / pageSize))
    if (store.devicesPage > maxPage) {
      store.devicesPage = maxPage
    }
  },
  { immediate: true },
)

const columns: DataTableColumns<DeviceView> = [
  { type: 'selection', width: 42 },
  {
    title: '设备与地址',
    key: 'name',
    minWidth: 230,
    render: (r) => {
      const isDup = store.duplicateNameSet.has(r.device.name.trim().toLowerCase())
      return h('div', { class: 'cell-stack' }, [
        h(NSpace, { size: 6, align: 'center', wrap: false }, () => [
          h('strong', { class: 'cell-title' }, r.device.name),
          isDup ? h(NTag, { size: 'tiny', type: 'warning', bordered: false }, () => '重名') : null,
        ]),
        h('div', { class: 'cell-sub mono' }, [
          `${r.device.ssh_user}@${r.device.host}:${r.device.ssh_port}`,
          r.device.mac_address ? ` · ${r.device.mac_address}` : '',
        ].join('')),
      ])
    },
  },
  {
    title: '分组与状态',
    key: 'status',
    minWidth: 200,
    render: (r) => {
      const meta = getDeviceStatusMeta(r.status.summary_status)
      const fw = store.activeFirmwareDeviceMap[r.device.id]
      const detail = r.status.conflict_reason || r.status.last_error || ''
      return h('div', { class: 'cell-stack' }, [
        h(NSpace, { size: 6, align: 'center', wrap: false }, () => [
          h(NTag, { size: 'small', bordered: false }, () => r.device.group_name),
          h(NTag, { size: 'small', type: meta.tagType, bordered: false }, () => meta.label),
          fw
            ? h(
                NTag,
                {
                  size: 'small',
                  type: fw.row.state === 'waiting' || fw.row.state === 'unknown' ? 'warning' : 'info',
                  bordered: false,
                  style: 'cursor: pointer',
                  onClick: () => store.openFirmwareHistory(fw.taskId),
                },
                () =>
                  fw.row.state === 'waiting'
                    ? '待确认重启'
                    : fw.row.state === 'unknown'
                      ? '升级待核实'
                      : fw.row.state === 'queued'
                        ? '排队升级'
                        : `升级中 ${fw.row.progress}%`,
              )
            : null,
        ]),
        detail ? h('div', { class: 'cell-reason', title: detail }, detail) : null,
      ])
    },
  },
  {
    title: '固件版本',
    key: 'firmware_version',
    width: 145,
    render: (r) => {
      const fwVer = getDeviceFirmwareVersion(r)
      if (!fwVer) {
        return h('span', { class: 'ver-empty', title: '设备尚未在线同步过固件版本号' }, '—')
      }
      const isOffline = r.status.reachability === 'OFFLINE' || r.status.summary_status === 'OFFLINE'
      const moonrakerVer = (r.status.moonraker_version || r.device.moonraker_version || '').trim()
      const tipLines = [`上位机固件: v${fwVer}`]
      if (moonrakerVer) tipLines.push(`Moonraker: ${moonrakerVer}`)
      if (isOffline) tipLines.push('状态: 离线前最后已知版本')
      return h('div', { class: 'cell-stack' }, [
        h('div', [
          h(
            'span',
            {
              class: ['ver-pill', 'mono', isOffline ? 'cached' : ''].filter(Boolean).join(' '),
              title: tipLines.join('\n'),
            },
            `v${fwVer}`,
          ),
        ]),
        isOffline ? h('span', { class: 'ver-sub' }, '离线缓存') : null,
      ])
    },
  },
  {
    title: 'AI 权限',
    key: 'ai_mode',
    width: 96,
    render: (r) => {
      const meta = getAiModeMeta(r.device.ai_mode)
      return h(NTag, { size: 'small', type: meta.tagType, bordered: false }, () => meta.label)
    },
  },
  {
    title: '操作',
    key: 'actions',
    width: 196,
    render: (r) =>
      h(NSpace, { size: 'small', wrap: false }, () => [
        h(NButton, { size: 'tiny', type: 'primary', secondary: true, onClick: () => handleConnect(r) }, () => '控制'),
        h(
          NButton,
          {
            size: 'tiny',
            quaternary: true,
            onClick: () => {
              store.logDrawerDeviceId = r.device.id
            },
          },
          () => '日志',
        ),
        h(
          NDropdown,
          {
            trigger: 'click',
            options: rowMoreOptions(r),
            onSelect: (k: string | number) => handleRowMoreSelect(String(k), r),
          },
          {
            default: () => h(NButton, { size: 'tiny', quaternary: true }, () => '更多 ▾'),
          },
        ),
      ]),
  },
]
</script>

<template>
  <div class="devices-view">
    <div class="view-head">
      <div class="view-head-left">
        <h3>设备与日志管理</h3>
        <span class="scope-count">显示 {{ store.filteredDevices.length }} 台，共 {{ store.devices.length }} 台</span>
      </div>
      <NSpace size="small">
        <NButton size="small" secondary @click="store.openFirmwareHistory()">升级记录</NButton>
        <NButton size="small" type="primary" :disabled="!checkedRowKeys.length" @click="store.openFirmwareUpgrade(checkedRowKeys.map(String))">批量升级固件 ({{ checkedRowKeys.length }})</NButton>
        <NButton size="small" secondary :disabled="checkedRowKeys.length === 0" @click="openBatchMoveGroup">
          批量移动分组 ({{ checkedRowKeys.length }})
        </NButton>
        <NButton size="small" secondary :disabled="checkedRowKeys.length === 0" @click="openBatchRename">
          批量重命名 ({{ checkedRowKeys.length }})
        </NButton>
      </NSpace>
    </div>

    <div class="devices-filter-bar">
      <NInput
        v-model:value="store.searchQuery"
        size="small"
        clearable
        placeholder="搜索名称 / IP / 分组 / 版本号..."
        style="width: 235px"
      />
      <NSelect
        v-model:value="store.selectedGroup"
        size="small"
        :options="groupOptions"
        style="width: 165px"
      />
      <NSelect
        v-model:value="store.statusFilter"
        size="small"
        :options="statusOptions"
        style="width: 145px"
        @update:value="(v: StatusFilter) => { if (v !== 'attention') store.attentionCategory = 'all' }"
      />
      <NSelect
        v-model:value="store.versionFilter"
        size="small"
        :options="versionOptions"
        style="width: 170px"
      />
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
    </div>

    <div v-if="store.loading && !store.initialLoaded && store.devices.length === 0" class="filter-empty-box" style="text-align: center">
      <NSpin size="small" />
      <div style="margin-top: 8px; color: var(--pc-muted)">正在同步设备列表...</div>
    </div>
    <div v-else-if="!store.initialLoaded && store.lastError && store.devices.length === 0" class="filter-empty-box">
      <NEmpty :description="`读取设备列表失败：${store.lastError}`">
        <template #extra>
          <NButton size="small" type="primary" :loading="store.loading" @click="store.refreshDevices().catch(() => {})">
            重新加载
          </NButton>
        </template>
      </NEmpty>
    </div>
    <div v-else-if="store.devices.length === 0" class="filter-empty-box">
      <NEmpty description="尚未添加任何设备，点击下方或右上角「添加设备」开始管理">
        <template #extra>
          <NButton type="primary" size="small" @click="emit('add')">+ 添加第一台设备</NButton>
        </template>
      </NEmpty>
    </div>
    <div v-else-if="store.filteredDevices.length === 0" class="filter-empty-box">
      <NEmpty description="当前筛选条件下无匹配设备">
        <template #extra>
          <NButton size="small" type="primary" @click="store.clearFilters()">清空筛选</NButton>
        </template>
      </NEmpty>
    </div>
    <NDataTable
      v-else
      v-model:checked-row-keys="checkedRowKeys"
      :columns="columns"
      :data="store.filteredDevices"
      :row-key="(r: DeviceView) => r.device.id"
      size="small"
      :pagination="tablePagination"
    />

    <GroupMoveModal
      v-model:show="groupMoveOpen"
      :device-ids="groupMoveIds"
      @moved="handleGroupMoved"
    />

    <NModal v-model:show="batchRenameOpen" preset="card" title="批量规范命名" style="width: 540px; max-width: 94vw">
      <div class="rename-modal-body">
        <NRadioGroup v-model:value="renameMode">
          <NSpace>
            <NRadio value="sequence">按工位序号递增（如 东区-01号机）</NRadio>
            <NRadio value="ip_last">按 IP 末段编号（如 东区-197号机）</NRadio>
          </NSpace>
        </NRadioGroup>
        <NSpace align="center" wrap>
          <NInput v-model:value="renamePrefix" size="small" placeholder="前缀，如 东区-" style="width: 150px" />
          <NInputNumber v-if="renameMode === 'sequence'" v-model:value="renameStart" size="small" :min="1" style="width: 96px" />
          <NInput v-model:value="renameSuffix" size="small" placeholder="后缀，如 号机" style="width: 120px" />
        </NSpace>
        <div class="rename-preview-list">
          <div v-for="item in renamePreviewList" :key="item.id" class="rename-preview-row mono">
            <span>{{ item.oldName }} ({{ item.host }})</span>
            <span>→</span>
            <strong>{{ item.newName }}</strong>
          </div>
        </div>
      </div>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="batchRenameOpen = false">取消</NButton>
          <NButton type="primary" :loading="renamingBatch" @click="applyBatchRename">
            确认重命名 ({{ renamePreviewList.length }} 台)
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
.devices-view {
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.view-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
}
.view-head-left {
  display: flex;
  align-items: baseline;
  gap: 10px;
}
.scope-count {
  font-size: 12px;
  color: var(--pc-muted);
}
.devices-filter-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}
.active-filter-chips {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}
.filter-empty-box {
  padding: 36px 0;
  border: 1px dashed var(--pc-border);
  border-radius: 10px;
  background: var(--pc-surface);
}
.view-head h3 {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
}
.rename-modal-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.rename-preview-list {
  max-height: 220px;
  overflow-y: auto;
  border: 1px solid var(--pc-border);
  border-radius: 8px;
  padding: 8px 10px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.rename-preview-row {
  display: grid;
  grid-template-columns: 1fr auto 1fr;
  gap: 8px;
  font-size: 12px;
}
:deep(.cell-stack) {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
:deep(.cell-title) {
  font-size: 13px;
  font-weight: 600;
}
:deep(.cell-sub) {
  font-size: 12px;
  color: var(--pc-muted);
}
:deep(.cell-reason) {
  font-size: 12px;
  color: var(--pc-amber);
  max-width: 240px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
:deep(.ver-pill) {
  display: inline-flex;
  align-items: center;
  font-size: 12px;
  line-height: 1.25;
  padding: 3px 8px;
  border-radius: 5px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
  color: var(--pc-text);
  white-space: nowrap;
}
:deep(.ver-pill.cached) {
  color: var(--pc-muted);
  border-style: dashed;
}
:deep(.ver-empty) {
  color: var(--pc-muted);
  font-size: 12px;
}
:deep(.ver-sub) {
  font-size: 11px;
  color: var(--pc-muted);
}
</style>
