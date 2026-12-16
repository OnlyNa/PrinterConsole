<script setup lang="ts">
import { computed, ref, watch } from 'vue'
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
let pollTimer: number | null = null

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

async function addSelected() {
  if (!task.value || selectedHosts.value.length === 0) return
  adding.value = true
  let created = 0
  try {
    for (const host of selectedHosts.value) {
      const cand = task.value.candidates.find((c) => c.host === host)
      if (!cand) continue
      await store.createDevice({
        name: cand.hostname || `Printer-${cand.host.split('.').pop()}`,
        host: cand.host,
        ssh_port: cand.ssh_port,
        ssh_user: 'anisoprint',
        auth_type: 'key',
        ssh_key_path: '',
        vnc_port: 5900,
        x11_display: ':0',
        xauthority_path: '/home/anisoprint/.Xauthority',
        use_noxdamage: true,
        group_name: '局域网发现',
        notes: cand.ssh_banner || '',
        sort_order: 0,
        ai_mode: 'READ_ONLY',
      })
      created++
    }
    message.success(`已导入 ${created} 台候选设备（默认只读 AI 权限）`)
    emit('update:show', false)
  } catch (err: any) {
    message.error(err?.message || '批量添加设备失败')
  } finally {
    adding.value = false
  }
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
      仅扫描您授权管理的网段。TCP/SSH 端口开放仅代表候选主机，平台不会批量尝试任何默认密码。
    </NAlert>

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
