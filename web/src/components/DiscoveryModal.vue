<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { NAlert, NButton, NCheckbox, NDataTable, NInput, NInputNumber, NModal, NProgress, NSelect, NSpace, NTag, useMessage } from 'naive-ui'
import type { DataTableColumns } from 'naive-ui'
import { h } from 'vue'
import { api } from '../api/client'
import { useConsoleStore } from '../stores/console'
import type { CandidateDevice, LocalSubnet, ScanTask } from '../types'

const props = defineProps<{ show: boolean }>()
const emit = defineEmits<{ (e: 'update:show', v: boolean): void }>()

const store = useConsoleStore()
const message = useMessage()

const subnets = ref<LocalSubnet[]>([])
const cidr = ref('')
const sshPort = ref(22)
const task = ref<ScanTask | null>(null)
const selectedHosts = ref<string[]>([])
const adding = ref(false)
const batchProgress = ref({ done: 0, total: 0, succeeded: 0 })
const batchFailedItems = ref<{ host: string; label: string; reason: string }[]>([])
const batchSummary = ref<{ type: 'success' | 'warning'; text: string } | null>(null)
const batchGroupName = ref('局域网发现')
const sshUserOverride = ref('')
const vncPortOverride = ref<number | null>(null)
let pollTimer: number | null = null

const activeDefaultsLabel = computed(() => {
  const def = store.defaultCredentials
  if (!def) return '尚未加载全局默认凭据（后端将自动套用当前默认配置）'
  const authLabel = def.auth_type === 'password' ? '密码认证' : def.auth_type === 'agent' ? 'SSH Agent' : 'SSH 私钥'
  return `用户 ${def.ssh_user || 'anisoprint'} · 端口 ${def.ssh_port || 22} · ${authLabel} · VNC ${def.vnc_port || 5900}`
})

const subnetOptions = computed(() =>
  subnets.value.map((s) => ({
    label: `${s.interface} (${s.ip}) → ${s.cidr}`,
    value: s.cidr,
  })),
)

const progressPct = computed(() => {
  if (!task.value || task.value.total <= 0) return 0
  return Math.min(100, Math.round((task.value.scanned / task.value.total) * 100))
})

watch(
  () => props.show,
  async (val) => {
    if (!val) {
      stopPoll()
      return
    }
    if (!store.defaultCredentials) {
      await store.loadDefaultCredentials().catch(() => {})
    }
    if (store.defaultCredentials?.ssh_port) {
      sshPort.value = store.defaultCredentials.ssh_port
    }
    try {
      const res = await api.listSubnets()
      subnets.value = res.subnets ?? []
      if (!cidr.value && subnets.value.length > 0) {
        cidr.value = subnets.value[0].cidr
      }
    } catch {
      // ignore
    }
  },
  { immediate: true },
)

watch(
  () => store.latestScanTask,
  (t) => {
    if (t && task.value && t.task_id === task.value.task_id) {
      task.value = t
      if (t.status !== 'running') stopPoll()
    }
  },
)

function stopPoll() {
  if (pollTimer !== null) {
    clearInterval(pollTimer)
    pollTimer = null
  }
}

onBeforeUnmount(() => {
  stopPoll()
})

async function startScan() {
  if (!cidr.value.trim()) {
    message.warning('请输入或选择网段 CIDR')
    return
  }
  selectedHosts.value = []
  try {
    const started = await api.startScan(cidr.value.trim(), sshPort.value)
    task.value = started
    stopPoll()
    pollTimer = window.setInterval(async () => {
      if (!task.value || task.value.status !== 'running') {
        stopPoll()
        return
      }
      try {
        const latest = await api.getScan(task.value.task_id)
        task.value = latest
        if (latest.status !== 'running') stopPoll()
      } catch {
        stopPoll()
      }
    }, 800)
  } catch (err: any) {
    message.error(err?.message || '启动扫描失败')
  }
}

async function cancelScan() {
  if (!task.value) return
  await api.cancelScan(task.value.task_id).catch(() => {})
  stopPoll()
}

function findExistingByHost(host: string, port: number) {
  return store.devices.find(
    (v) => v.device.ssh_port === port && (v.device.host === host || (v.device.known_ips || []).includes(host)),
  )
}

function toggleHost(host: string, checked: boolean) {
  if (checked) {
    if (!selectedHosts.value.includes(host)) selectedHosts.value.push(host)
  } else {
    selectedHosts.value = selectedHosts.value.filter((h) => h !== host)
  }
}

async function runBatchHosts(targetHosts: string[]) {
  if (!task.value || targetHosts.length === 0 || adding.value) return
  adding.value = true
  batchFailedItems.value = []
  batchSummary.value = null
  batchProgress.value = { done: 0, total: targetHosts.length, succeeded: 0 }

  let created = 0
  const failures: { host: string; label: string; reason: string }[] = []

  try {
    const def = store.defaultCredentials
    const effectiveUser = sshUserOverride.value.trim() || def?.ssh_user || ''
    const effectiveAuth = def?.auth_type || undefined
    const effectiveVncPort = vncPortOverride.value && vncPortOverride.value > 0 ? vncPortOverride.value : def?.vnc_port || 0
    const useInheritedXauth = !sshUserOverride.value.trim() || sshUserOverride.value.trim() === def?.ssh_user

    for (const host of targetHosts) {
      const cand = task.value.candidates.find((c) => c.host === host)
      if (!cand) {
        batchProgress.value = { ...batchProgress.value, done: batchProgress.value.done + 1 }
        continue
      }
      const label = `${cand.hostname || cand.host} (${cand.host})`
      try {
        await store.createDevice(
          {
            name: cand.host,
            host: cand.host,
            ssh_port: cand.ssh_port || def?.ssh_port || 0,
            ssh_user: effectiveUser,
            auth_type: effectiveAuth ?? 'key',
            ssh_key_path: effectiveAuth === 'key' ? (def?.ssh_key_path || '') : '',
            vnc_port: effectiveVncPort,
            x11_display: def?.x11_display || '',
            xauthority_path: useInheritedXauth ? (def?.xauthority_path || '') : '',
            use_noxdamage: true,
            group_name: batchGroupName.value.trim() || '局域网发现',
            notes: cand.ssh_banner || '',
            sort_order: 0,
            ai_mode: 'READ_ONLY',
          },
          { skipRefresh: true },
        )
        created++
        selectedHosts.value = selectedHosts.value.filter((h) => h !== host)
      } catch (err: any) {
        failures.push({ host, label, reason: err?.message || '导入失败' })
      } finally {
        batchProgress.value = {
          done: batchProgress.value.done + 1,
          total: targetHosts.length,
          succeeded: created,
        }
      }
    }

    await store.refreshDevices().catch(() => {})
    batchFailedItems.value = failures

    if (failures.length === 0) {
      batchSummary.value = {
        type: 'success',
        text: `已导入 ${created} 台候选设备（默认只读 AI 权限）`,
      }
      message.success(batchSummary.value.text)
      emit('update:show', false)
    } else {
      selectedHosts.value = failures.map((f) => f.host)
      batchSummary.value = {
        type: 'warning',
        text: `批量导入完成：成功 ${created} 台，失败 ${failures.length} 台`,
      }
      message.warning(batchSummary.value.text)
    }
  } finally {
    adding.value = false
  }
}

async function addSelected() {
  await runBatchHosts([...selectedHosts.value])
}

async function retryFailedHosts() {
  await runBatchHosts(batchFailedItems.value.map((f) => f.host))
}

const columns: DataTableColumns<CandidateDevice> = [
  {
    title: '选择',
    key: 'select',
    width: 56,
    render: (row) => {
      const existing = findExistingByHost(row.host, row.ssh_port)
      return h(NCheckbox, {
        checked: selectedHosts.value.includes(row.host),
        disabled: Boolean(existing),
        'onUpdate:checked': (v: boolean) => toggleHost(row.host, v),
      })
    },
  },
  { title: 'IP 地址', key: 'host', width: 140 },
  { title: '主机名', key: 'hostname', render: (r) => r.hostname || '-' },
  { title: 'SSH Banner', key: 'ssh_banner', render: (r) => r.ssh_banner || '-' },
  {
    title: '状态',
    key: 'status',
    width: 190,
    render: (row) => {
      const existing = findExistingByHost(row.host, row.ssh_port)
      if (!existing) {
        return h(NTag, { size: 'small', type: 'warning', bordered: false }, () => '待验证候选')
      }
      return h(NSpace, { size: 4, align: 'center' }, () => [
        h(NTag, { size: 'small', type: 'info', bordered: false }, () => `已有：${existing.device.name}`),
        h(
          NButton,
          {
            size: 'tiny',
            quaternary: true,
            onClick: () => {
              emit('update:show', false)
              store.locateExistingDevice(existing.device.host)
            },
          },
          () => '查看',
        ),
      ])
    },
  },
]
</script>

<template>
  <NModal
    :show="show"
    preset="card"
    title="局域网 SSH 设备扫描"
    style="width: 720px; max-width: 95vw"
    @update:show="emit('update:show', $event)"
  >
    <NAlert type="info" :bordered="false" style="margin-bottom: 12px">
      <div>仅扫描您授权管理的网段。TCP/SSH 端口开放仅代表候选主机，平台不会批量尝试任何默认密码。</div>
      <div style="margin-top: 4px; font-size: 12px; opacity: 0.9">
        当前全局默认凭据：{{ activeDefaultsLabel }}
      </div>
    </NAlert>

    <NSpace align="center" style="margin-bottom: 10px" wrap>
      <NInput v-model:value="batchGroupName" size="small" placeholder="导入分组（默认：局域网发现）" style="width: 170px" />
      <NInput v-model:value="sshUserOverride" size="small" placeholder="覆盖 SSH 用户（留空继承默认）" style="width: 210px" />
      <NInputNumber v-model:value="vncPortOverride" size="small" :min="1" :max="65535" placeholder="覆盖 VNC 端口" style="width: 150px" />
    </NSpace>

    <NSpace align="center" style="margin-bottom: 12px" wrap>
      <NSelect
        v-if="subnetOptions.length"
        :options="subnetOptions"
        :value="cidr"
        placeholder="选择本机网段"
        style="width: 270px"
        @update:value="(v: string) => (cidr = v)"
      />
      <NInput v-model:value="cidr" placeholder="CIDR 例如 192.168.110.0/24" style="width: 200px" />
      <NInputNumber v-model:value="sshPort" :min="1" :max="65535" style="width: 100px" />
      <NButton v-if="task?.status !== 'running'" type="primary" @click="startScan">开始扫描</NButton>
      <NButton v-else type="warning" @click="cancelScan">取消扫描</NButton>
    </NSpace>

    <div v-if="task" style="margin-bottom: 12px">
      <NProgress type="line" :percentage="progressPct" :indicator-placement="'inside'" />
      <div style="font-size: 12px; opacity: 0.8; margin-top: 4px">
        状态：{{ task.status }} | 已探测 {{ task.scanned }} / {{ task.total }} | 发现候选 {{ task.candidates.length }} 台
      </div>
    </div>

    <NDataTable
      v-if="task"
      :columns="columns"
      :data="task.candidates"
      size="small"
      :max-height="280"
    />

    <NAlert
      v-if="adding || batchSummary"
      :type="batchSummary?.type || 'info'"
      size="small"
      :bordered="false"
      style="margin-top: 10px"
    >
      <div v-if="adding">
        正在导入：{{ batchProgress.done }} / {{ batchProgress.total }}（已成功 {{ batchProgress.succeeded }} 台）
      </div>
      <template v-else-if="batchSummary">
        <div>{{ batchSummary.text }}</div>
        <ul v-if="batchFailedItems.length > 0" style="margin: 6px 0 0; padding-left: 16px; font-size: 12px">
          <li v-for="item in batchFailedItems" :key="item.host">
            <span class="mono">{{ item.label }}</span>：{{ item.reason }}
          </li>
        </ul>
        <div v-if="batchFailedItems.length > 0" style="margin-top: 6px">
          <NButton size="tiny" type="warning" secondary @click="retryFailedHosts">
            仅重试失败项 ({{ batchFailedItems.length }})
          </NButton>
        </div>
      </template>
    </NAlert>

    <template #footer>
      <NSpace justify="end">
        <NButton @click="emit('update:show', false)">关闭</NButton>
        <NButton
          type="primary"
          :disabled="selectedHosts.length === 0"
          :loading="adding"
          @click="addSelected"
        >
          导入已选 ({{ selectedHosts.length }})
        </NButton>
      </NSpace>
    </template>
  </NModal>
</template>
