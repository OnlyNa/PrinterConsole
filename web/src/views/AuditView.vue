<script setup lang="ts">
import { computed, h, onBeforeUnmount, onMounted, ref } from 'vue'
import { NAlert, NButton, NDataTable, NEmpty, NInput, NPagination, NSelect, NSpace, NSpin, NTag, useMessage } from 'naive-ui'
import type { DataTableColumns } from 'naive-ui'
import { api, downloadFileWithProgress } from '../api/client'
import { useConsoleStore } from '../stores/console'
import type { AuditRecord } from '../types'

const store = useConsoleStore()
const message = useMessage()
const dateTimeFormatter = new Intl.DateTimeFormat(undefined, {
  year: 'numeric',
  month: '2-digit',
  day: '2-digit',
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
  hour12: false,
})

const logs = ref<AuditRecord[]>([])
const total = ref(0)
const page = ref(1)
const pageSize = 25
const loading = ref(false)
const initialLoaded = ref(false)
const loadError = ref('')

const filterDeviceId = ref<string | null>(null)
const filterActor = ref<string | null>(null)
const filterResult = ref<string | null>(null)
const filterQuery = ref('')
let queryDebounceTimer: number | null = null

function onQueryInput(val: string) {
  filterQuery.value = val
  if (queryDebounceTimer !== null) clearTimeout(queryDebounceTimer)
  queryDebounceTimer = window.setTimeout(() => {
    queryDebounceTimer = null
    void load(true)
  }, 300)
}

onBeforeUnmount(() => {
  if (queryDebounceTimer !== null) clearTimeout(queryDebounceTimer)
})

const deviceNameMap = computed(() => {
  const m = new Map<string, string>()
  for (const v of store.devices) {
    m.set(v.device.id, `${v.device.name} (${v.device.host})`)
  }
  return m
})

const deviceOptions = computed(() => [
  { label: '全部设备', value: '' },
  ...store.devices.map((v) => ({ label: `${v.device.name} (${v.device.host})`, value: v.device.id })),
])

const actorOptions = [
  { label: '全部来源', value: '' },
  { label: 'Web 控制台', value: 'web' },
  { label: 'AI / MCP', value: 'mcp' },
  { label: '系统', value: 'system' },
]

const resultOptions = [
  { label: '全部结果', value: '' },
  { label: '成功', value: 'ok' },
  { label: '拒绝', value: 'denied' },
  { label: '异常', value: 'error' },
]

const actionLabels: Record<string, string> = {
  'device.create': '添加设备',
  'device.update': '更新设备',
  'device.delete': '删除设备',
  'device.test': '测试连接',
  'vnc.connect': '连接画面',
  'vnc.disconnect': '断开画面',
  'vnc.install': '安装 VNC 服务',
  'control.acquire': '获取控制权',
  'control.release': '释放控制权',
  'control.takeover': '人工接管',
  'control.revoke': '撤回控制权',
  'terminal.exec': '执行终端命令',
  'terminal.pty.open': '打开交互终端',
  'terminal.pty.close': '关闭交互终端',
  'gcode.exec': '发送 G-code 指令',
  'gcode.emergency_stop': '触发急停 (M112)',
  'gcode.preset_create': '新增常用 G-code',
  'gcode.preset_update': '更新常用 G-code',
  'gcode.preset_delete': '删除常用 G-code',
  'settings.credentials': '更新默认凭据',
  'mcp.token_rotate': '轮换 MCP 令牌',
  'mcp.token_revoke': '撤销 MCP 令牌',
}

function formatAction(action: string): string {
  return actionLabels[action] || action
}

function formatActor(actor: string): { label: string; type: 'info' | 'warning' | 'default' } {
  if (actor === 'mcp') return { label: 'AI / MCP', type: 'warning' }
  if (actor === 'web') return { label: 'Web 控制台', type: 'info' }
  return { label: actor || '系统', type: 'default' }
}

function formatResult(res: string): { label: string; type: 'success' | 'warning' | 'error' } {
  if (res === 'ok') return { label: '成功', type: 'success' }
  if (res === 'denied') return { label: '拒绝', type: 'warning' }
  return { label: res || '异常', type: 'error' }
}

async function load(resetPage = false) {
  if (resetPage) page.value = 1
  loading.value = true
  loadError.value = ''
  try {
    const res = await api.listAudit({
      device_id: filterDeviceId.value || '',
      actor_type: filterActor.value || '',
      result: filterResult.value || '',
      q: filterQuery.value.trim(),
      page: page.value,
      page_size: pageSize,
    })
    logs.value = res.audit_logs ?? []
    total.value = typeof res.total === 'number' ? res.total : logs.value.length
    initialLoaded.value = true
  } catch (err: any) {
    loadError.value = err?.message || '读取审计日志失败'
  } finally {
    loading.value = false
  }
}

async function handleExport(format: 'csv' | 'json') {
  try {
    const url = api.exportAuditUrl(
      {
        device_id: filterDeviceId.value || '',
        actor_type: filterActor.value || '',
        result: filterResult.value || '',
        q: filterQuery.value.trim(),
      },
      format,
    )
    const saved = await downloadFileWithProgress(url, `audit-logs.${format}`)
    message.success(`已导出脱敏审计日志：${saved}`)
  } catch (err: any) {
    message.error(err?.message || '导出审计日志失败')
  }
}

function clearFilters() {
  filterDeviceId.value = null
  filterActor.value = null
  filterResult.value = null
  filterQuery.value = ''
  load(true)
}

onMounted(() => {
  load()
})

const columns: DataTableColumns<AuditRecord> = [
  {
    title: '时间',
    key: 'timestamp',
    width: 168,
    render: (r) => {
      const ts = Date.parse(r.timestamp)
      return Number.isNaN(ts) ? r.timestamp : dateTimeFormatter.format(ts)
    },
  },
  {
    title: '来源',
    key: 'actor_type',
    width: 96,
    render: (r) => {
      const m = formatActor(r.actor_type)
      return h(NTag, { size: 'tiny', type: m.type, bordered: false }, () => m.label)
    },
  },
  { title: '客户端', key: 'client_id', width: 120, ellipsis: { tooltip: true } },
  {
    title: '设备',
    key: 'device_id',
    width: 170,
    ellipsis: { tooltip: true },
    render: (r) => (r.device_id ? deviceNameMap.value.get(r.device_id) || r.device_id : '-'),
  },
  {
    title: '动作',
    key: 'action',
    width: 140,
    render: (r) => h('span', { title: r.action }, formatAction(r.action)),
  },
  { title: '参数摘要（已脱敏）', key: 'params_summary', ellipsis: { tooltip: true } },
  {
    title: '结果',
    key: 'result',
    width: 80,
    render: (r) => {
      const m = formatResult(r.result)
      return h(NTag, { size: 'tiny', type: m.type, bordered: false }, () => m.label)
    },
  },
  { title: '错误详情', key: 'error_msg', ellipsis: { tooltip: true } },
]
</script>

<template>
  <div class="audit-view">
    <div class="view-head">
      <div class="view-head-left">
        <h3 style="margin: 0; font-size: var(--pc-fs-title); font-weight: 700">操作审计</h3>
        <span class="scope-count">共 {{ total }} 条</span>
      </div>
      <NSpace size="small">
        <NButton size="small" secondary @click="handleExport('csv')">导出 CSV</NButton>
        <NButton size="small" secondary @click="handleExport('json')">导出 JSON</NButton>
        <NButton size="small" secondary :loading="loading" @click="load(false)">刷新</NButton>
      </NSpace>
    </div>

    <div class="audit-filter-bar">
      <NSelect
        v-model:value="filterDeviceId"
        size="small"
        clearable
        :options="deviceOptions"
        placeholder="按设备筛选"
        style="width: 190px"
        @update:value="load(true)"
      />
      <NSelect
        v-model:value="filterActor"
        size="small"
        clearable
        :options="actorOptions"
        placeholder="来源"
        style="width: 125px"
        @update:value="load(true)"
      />
      <NSelect
        v-model:value="filterResult"
        size="small"
        clearable
        :options="resultOptions"
        placeholder="结果"
        style="width: 115px"
        @update:value="load(true)"
      />
      <NInput
        :value="filterQuery"
        size="small"
        clearable
        placeholder="搜索动作 / 参数 / 错误关键字..."
        style="width: 220px"
        @update:value="onQueryInput"
        @keydown.enter="load(true)"
      />
      <NButton size="small" type="primary" secondary @click="load(true)">查询</NButton>
      <NButton
        v-if="filterDeviceId || filterActor || filterResult || filterQuery"
        size="small"
        quaternary
        @click="clearFilters"
      >
        重置
      </NButton>
    </div>

    <NAlert v-if="loadError && logs.length > 0" type="error" size="small" :bordered="false">
      <NSpace align="center" justify="space-between">
        <span>刷新失败（已保留上次数据）：{{ loadError }}</span>
        <NButton size="tiny" secondary @click="load(false)">重试</NButton>
      </NSpace>
    </NAlert>

    <div v-if="!initialLoaded && loading && logs.length === 0" style="padding: 32px 0; text-align: center">
      <NSpin size="small" />
      <div style="margin-top: 8px; color: var(--pc-muted)">正在加载审计日志...</div>
    </div>
    <div v-else-if="loadError && logs.length === 0" style="padding: 28px 0">
      <NEmpty :description="`读取审计日志失败：${loadError}`">
        <template #extra>
          <NButton size="small" type="primary" :loading="loading" @click="load(false)">重试</NButton>
        </template>
      </NEmpty>
    </div>
    <NDataTable v-else :columns="columns" :data="logs" :loading="loading" size="small" :pagination="false" />

    <div v-if="total > pageSize" class="pager-row">
      <NPagination
        v-model:page="page"
        :page-size="pageSize"
        :item-count="total"
        size="small"
        @update:page="load(false)"
      />
    </div>
  </div>
</template>

<style scoped>
.audit-view {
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
.view-head h3 {
  margin: 0;
  font-size: 15px;
}
.scope-count {
  font-size: 12px;
  color: var(--pc-muted);
}
.audit-filter-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}
.pager-row {
  display: flex;
  justify-content: flex-end;
}
</style>
