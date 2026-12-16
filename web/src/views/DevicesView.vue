<script setup lang="ts">
import { computed, h, ref, watch } from 'vue'
import { NButton, NDataTable, NDropdown, NEmpty, NInput, NInputNumber, NModal, NRadio, NRadioGroup, NSelect, NSpace, NTag, useMessage } from 'naive-ui'
import type { DataTableColumns, DataTableRowKey, DropdownOption } from 'naive-ui'
import { useConsoleStore } from '../stores/console'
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

const hasActiveFilters = computed(
  () =>
    store.searchQuery.trim() !== '' ||
    store.selectedGroup !== 'ALL' ||
    store.statusFilter !== 'all' ||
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

const aiModeMeta: Record<string, { label: string; type: 'default' | 'info' | 'warning' | 'error' }> = {
  DISABLED: { label: '已禁用', type: 'error' },
  READ_ONLY: { label: '只读', type: 'info' },
  INTERACTIVE: { label: '可交互', type: 'warning' },
}

const deviceStatusMeta: Record<string, { label: string; type: 'default' | 'success' | 'info' | 'warning' | 'error' }> = {
  STREAMING: { label: '实时画面', type: 'success' },
  VNC_READY: { label: '画面服务就绪', type: 'success' },
  ONLINE: { label: '在线待连', type: 'info' },
  CONNECTING: { label: 'SSH 连接中', type: 'warning' },
  SSH_CONNECTED: { label: 'SSH 已连', type: 'info' },
  VNC_STARTING: { label: '启动 VNC', type: 'warning' },
  VNC_INSTALLING: { label: '正在安装 VNC', type: 'warning' },
  RECONNECTING: { label: '重连中', type: 'warning' },
  VNC_NOT_INSTALLED: { label: '未安装 VNC', type: 'warning' },
  AUTH_FAILED: { label: '认证失败', type: 'error' },
  HOST_KEY_UNTRUSTED: { label: '指纹待确认', type: 'warning' },
  HOST_KEY_MISMATCH: { label: '指纹变更警告', type: 'error' },
  IDENTITY_CONFLICT: { label: '身份冲突', type: 'error' },
  PORT_CONFLICT: { label: '端口冲突', type: 'error' },
  OFFLINE: { label: '设备离线', type: 'default' },
  ERROR: { label: '连接异常', type: 'error' },
  UNKNOWN: { label: '未连接', type: 'default' },
}

function rowMoreOptions(r: DeviceView): DropdownOption[] {
  const streamOn = !!store.desiredStreams[r.device.id]
  return [
    { label: testingId.value === r.device.id ? '正在测试...' : '测试连接', key: 'test' },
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
      const meta = deviceStatusMeta[r.status.summary_status] || { label: r.status.summary_status, type: 'default' as const }
      const detail = r.status.conflict_reason || r.status.last_error || ''
      return h('div', { class: 'cell-stack' }, [
        h(NSpace, { size: 6, align: 'center', wrap: false }, () => [
          h(NTag, { size: 'small', bordered: false }, () => r.device.group_name),
          h(NTag, { size: 'small', type: meta.type, bordered: false }, () => meta.label),
        ]),
        detail ? h('div', { class: 'cell-reason', title: detail }, detail) : null,
      ])
    },
  },
  {
    title: 'AI 权限',
    key: 'ai_mode',
    width: 96,
    render: (r) => {
      const meta = aiModeMeta[r.device.ai_mode] || { label: r.device.ai_mode, type: 'default' as const }
      return h(NTag, { size: 'small', type: meta.type, bordered: false }, () => meta.label)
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
        placeholder="搜索名称 / IP / 分组..."
        style="width: 220px"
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
        <NButton size="tiny" quaternary type="primary" @click="store.clearFilters()">清空筛选</NButton>
      </div>
    </div>

    <div v-if="store.devices.length === 0" class="filter-empty-box">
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
</style>
