<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { NButton, NDataTable, NSpace, NTag } from 'naive-ui'
import type { DataTableColumns } from 'naive-ui'
import { h } from 'vue'
import { api } from '../api/client'
import type { AuditRecord } from '../types'

const logs = ref<AuditRecord[]>([])
const loading = ref(false)

async function load() {
  loading.value = true
  try {
    const res = await api.listAudit('', 150)
    logs.value = res.audit_logs ?? []
  } finally {
    loading.value = false
  }
}

onMounted(load)

const columns: DataTableColumns<AuditRecord> = [
  {
    title: '时间',
    key: 'timestamp',
    width: 170,
    render: (r) => new Date(r.timestamp).toLocaleString(),
  },
  {
    title: '来源',
    key: 'actor_type',
    width: 80,
    render: (r) => h(NTag, { size: 'tiny', type: r.actor_type === 'mcp' ? 'warning' : 'info', bordered: false }, () => r.actor_type),
  },
  { title: '客户端', key: 'client_id', width: 130 },
  { title: '设备', key: 'device_id', width: 120 },
  { title: '动作', key: 'action', width: 140 },
  { title: '参数摘要 (已脱敏)', key: 'params_summary' },
  {
    title: '结果',
    key: 'result',
    width: 80,
    render: (r) =>
      h(NTag, { size: 'tiny', type: r.result === 'ok' ? 'success' : 'error', bordered: false }, () => r.result),
  },
  { title: '错误', key: 'error_msg' },
]
</script>

<template>
  <div class="audit-view">
    <div class="view-head">
      <h3>操作与 AI 审计日志（敏感文本已脱敏）</h3>
      <NSpace>
        <NButton size="small" secondary :loading="loading" @click="load">刷新</NButton>
      </NSpace>
    </div>
    <NDataTable :columns="columns" :data="logs" size="small" :pagination="{ pageSize: 20 }" />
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
}
.view-head h3 {
  margin: 0;
  font-size: 15px;
}
</style>
