<script setup lang="ts">
import { computed, h, ref, watch } from 'vue'
import { NButton, NDataTable, NEmpty, NInput, NInputNumber, NModal, NPopconfirm, NRadio, NRadioGroup, NSelect, NSpace, NTag, useMessage } from 'naive-ui'
import type { DataTableColumns, DataTableRowKey } from 'naive-ui'
import { useConsoleStore } from '../stores/console'
import type { Device, DeviceView, StatusFilter } from '../types'

const emit = defineEmits<{
  (e: 'add'): void
  (e: 'edit', dev: Device): void
}>()

const store = useConsoleStore()
const message = useMessage()
const testingId = ref<string | null>(null)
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
  { type: 'selection' },
  {
    title: '名称',
    key: 'name',
    width: 170,
    render: (r) => {
      const isDup = store.duplicateNameSet.has(r.device.name.trim().toLowerCase())
      return h(NSpace, { size: 6, align: 'center', wrap: false }, () => [
        h('span', r.device.name),
        isDup ? h(NTag, { size: 'tiny', type: 'warning', bordered: false }, () => '重名') : null,
      ])
    },
  },
  {
    title: '主机 / SSH',
    key: 'host',
    width: 195,
    render: (r) => `${r.device.ssh_user}@${r.device.host}:${r.device.ssh_port}`,
  },
  { title: 'MAC', key: 'mac', width: 145, render: (r) => r.device.mac_address || '-' },
  { title: '分组', key: 'group', render: (r) => r.device.group_name, width: 105 },
  {
    title: 'AI 权限',
    key: 'ai_mode',
    width: 115,
    render: (r) => {
      const typeMap: Record<string, 'default' | 'info' | 'warning' | 'error'> = {
        DISABLED: 'error',
        READ_ONLY: 'info',
        INTERACTIVE: 'warning',
      }
      return h(NTag, { size: 'small', type: typeMap[r.device.ai_mode] || 'default', bordered: false }, () => r.device.ai_mode)
    },
  },
  {
    title: '状态',
    key: 'status',
    width: 140,
    render: (r) => h(NTag, { size: 'small', bordered: false }, () => r.status.summary_status),
  },
  {
    title: '操作',
    key: 'actions',
    width: 310,
    render: (r) =>
      h(NSpace, { size: 'small' }, () => [
        h(
          NButton,
          { size: 'tiny', secondary: true, loading: testingId.value === r.device.id, onClick: () => handleTest(r) },
          () => '测试',
        ),
        h(NButton, { size: 'tiny', type: 'primary', secondary: true, onClick: () => handleConnect(r) }, () => '连接控制'),
        h(
          NButton,
          {
            size: 'tiny',
            quaternary: true,
            onClick: () => {
              store.logDrawerDeviceId = r.device.id
            },
          },
          () => '导出日志',
        ),
        h(NButton, { size: 'tiny', quaternary: true, onClick: () => emit('edit', r.device) }, () => '编辑'),
        h(
          NPopconfirm,
          { onPositiveClick: () => handleDelete(r) },
          {
            default: () => `确定删除 ${r.device.name} 吗？会立即断开相关连接。`,
            trigger: () => h(NButton, { size: 'tiny', type: 'error', quaternary: true }, () => '删除'),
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
</style>
