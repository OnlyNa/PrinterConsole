<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { NAlert, NButton, NCheckbox, NEmpty, NInputNumber, NModal, NSelect, NSpace, NTag, useMessage } from 'naive-ui'
import { defaults, firmware, type FirmwarePackage, type FirmwareRow, type FirmwareTask } from '../api/firmware'
import FirmwareCredential from './FirmwareCredential.vue'

const props = defineProps<{ mode: 'new' | 'history', ids: string[] }>()
const emit = defineEmits<{ (event: 'close'): void }>()
const message = useMessage()
const settings = ref(defaults())
const selected = ref([...props.ids])
const file = ref<FirmwarePackage>()
const task = ref<FirmwareTask>()
const history = ref<FirmwareTask[]>([])
const creating = ref(props.mode === 'new')
const pending = ref('')
const credentialReady = ref(false)
const logs = ref('')
const drag = ref(false)
const input = ref<HTMLInputElement>()
const rows = computed(() => task.value?.rows ?? [])
const ready = computed(() => rows.value.filter(r => r.state === 'ready'))
const running = (r: FirmwareRow) => ['upload', 'verify', 'install', 'reboot'].includes(r.state)
const cancellable = (r: FirmwareRow) => ['queued', 'upload', 'verify'].includes(r.state)
const ambiguous = (r: FirmwareRow) => ['unknown', 'waiting'].includes(r.state)
const retry = computed(() => rows.value.filter(r => ['failed', 'cancelled', 'interrupted', 'skipped'].includes(r.state)))
const stats = computed(() => {
  const count = (state: string) => rows.value.filter(r => r.state === state).length
  return creating.value
    ? ['升级', '重刷', '降级'].map(op => op + ' ' + ready.value.filter(r => r.action === op).length).concat('跳过 ' + count('skipped'))
    : ['共 ' + rows.value.length + ' 台', '排队 ' + count('queued'), '执行中 ' + rows.value.filter(running).length, '成功 ' + count('done'),
      '失败 ' + count('failed'), '跳过 ' + count('skipped'), '待确认 ' + rows.value.filter(ambiguous).length,
      '已取消 ' + count('cancelled'), '中断 ' + count('interrupted')]
})
const options = computed(() => history.value.map(t => ({
  label: new Date(t.created).toLocaleString('zh-CN', { hour12: false }) + '  ·  ' + t.package.name + '  ·  ' + t.rows.length + ' 台',
  value: t.id,
})))
watch(settings, () => { if (creating.value) task.value = undefined }, { deep: true })

async function execute(label: string, fn: () => Promise<void>) {
  if (pending.value) return
  pending.value = label
  try { await fn() } catch (err: any) { message.error(err.message) }
  finally { pending.value = '' }
}
function upload(f?: File) {
  if (!f || !creating.value) return
  execute('读取固件', async () => {
    task.value = undefined
    file.value = undefined
    file.value = await firmware.upload(f)
  })
}
function check() {
  const pack = file.value
  if (!pack) return
  execute('正在预检', async () => {
    task.value = undefined
    task.value = await firmware.check(pack.id, selected.value, settings.value)
  })
}
function start() {
  const preview = task.value
  if (!preview) return
  execute('正在提交', async () => {
    const t = await firmware.start(preview.id)
    creating.value = false
    history.value.unshift(t)
    task.value = t
  })
}
function retryCheck() {
  if (task.value) {
    const { concurrency, allow_reinstall, allow_downgrade, auto_reboot } = task.value
    settings.value = { concurrency, allow_reinstall, allow_downgrade, auto_reboot }
  }
  selected.value = retry.value.map(r => r.device_id)
  creating.value = true
  task.value = undefined
  logs.value = ''
  check()
}
function action(op: 'cancel' | 'recheck', id?: string) {
  const t = task.value
  if (!t) return
  execute('更新任务', async () => {
    await firmware.action(t.id, op, id)
    await refresh()
  })
}
function progress(event: Event) {
  const { task_id, row } = (event as CustomEvent).detail
  if (creating.value || task_id !== task.value?.id) return
  const current = rows.value.find(r => r.job === row.job)
  if (current) Object.assign(current, row)
}
async function refresh() {
  const id = task.value?.id
  if (!id || creating.value) return
  const next = await firmware.get(id)
  if (id === task.value?.id && !creating.value) task.value = next
}
function openTask(id: string) {
  task.value = history.value.find(t => t.id === id)
  file.value = task.value?.package
  logs.value = ''
  refresh().catch(e => message.error(e.message))
}
let timer: ReturnType<typeof setInterval>
onMounted(() => {
  window.addEventListener('firmware-progress', progress)
  timer = setInterval(() => { if (!creating.value && !pending.value) refresh().catch(() => {}) }, 5000)
  if (!creating.value) execute('读取记录', async () => {
    history.value = await firmware.list()
    if (history.value.length) openTask(history.value[0].id)
  })
})
onUnmounted(() => {
  clearInterval(timer)
  window.removeEventListener('firmware-progress', progress)
})
</script>

<template>
  <NModal :show="true" preset="card" :title="creating ? '批量升级固件' : '固件升级记录'"
    style="width: 1080px; max-width: 96vw" :mask-closable="false" @update:show="emit('close')">
    <div class="firmware">
      <NSelect v-if="!creating && history.length" :options="options" :value="task?.id" @update:value="openTask" />
      <NEmpty v-if="!creating && !pending && !history.length" description="暂无升级记录" />
      <template v-if="creating">
        <input ref="input" hidden type="file" accept=".fibrepack" @change="upload(input?.files?.[0]); input && (input.value = '')">
        <button class="drop" :class="{ drag }" :disabled="!!pending" @click="input?.click()" @dragover.prevent="drag = true"
          @dragleave="drag = false" @drop.prevent="drag = false; upload($event.dataTransfer?.files[0])">
          <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"><path d="M4 15v4h16v-4M12 15V4m-5 5 5-5 5 5"/></svg>
          <strong>{{ file?.name || '选择或拖入本地 .fibrepack 文件' }}</strong>
          <span>{{ file ? '重新选择' : '已选择 ' + selected.length + ' 台设备' }}</span>
        </button>
      </template>
      <div v-if="file" class="metadata">
        <strong>目标版本 {{ file.version }}</strong>
        <span v-if="file.build">构建 {{ file.build }}</span><span>{{ (file.size / 1048576).toFixed(1) }} MiB</span>
        <span>{{ file.models.join(' / ') }}</span><span>主板 ≥ V{{ file.min_hw }}</span>
        <code>SHA256 {{ file.sha256 }}</code>
      </div>
      <template v-if="creating">
        <FirmwareCredential @ready="credentialReady = $event" />
        <NSpace align="center" :size="18">
          <NSpace align="center" size="small">
            <span>并发台数</span>
            <NInputNumber :value="settings.concurrency || null" :min="0" :precision="0" :disabled="!!pending"
              placeholder="全部" clearable style="width:118px" size="small" @update:value="settings.concurrency = $event || 0" />
          </NSpace>
          <NCheckbox v-model:checked="settings.allow_reinstall" :disabled="!!pending">允许同版本重刷</NCheckbox>
          <NCheckbox v-model:checked="settings.allow_downgrade" :disabled="!!pending">允许降级</NCheckbox>
          <NCheckbox v-model:checked="settings.auto_reboot" :disabled="!!pending">成功后自动重启</NCheckbox>
        </NSpace>
      </template>
      <template v-if="task">
        <div class="stats"><b v-for="item in stats" :key="item">{{ item }}</b></div>
        <NAlert v-if="creating && ready.some(r => r.action === '降级')" type="warning" :bordered="false">
          本次包含降级，旧版本可能无法使用当前配置。请确认已备份并核对以下设备。
        </NAlert>
        <div class="scroll">
          <table>
            <thead><tr><th>设备 / 地址</th><th>机型 / 主板</th><th>当前 → 目标</th><th>操作</th><th>状态</th><th v-if="!creating">进度</th><th v-if="!creating">管理</th></tr></thead>
            <tbody>
              <template v-for="row in rows" :key="row.job">
                <tr :class="{ muted: row.state === 'skipped' }">
                  <td>{{ row.name || row.device_id }}<small>{{ row.host }}</small></td>
                  <td>{{ row.model || '—' }}<small v-if="row.hw">V{{ row.hw }}</small></td>
                  <td>{{ row.current || '—' }}<small>→ {{ task.package.version }}</small></td>
                  <td><NTag v-if="row.action" size="small" :bordered="false" :type="row.action === '降级' ? 'warning' : 'default'">{{ row.action }}</NTag></td>
                  <td :class="row.state">{{ row.message }}</td>
                  <td v-if="!creating" style="min-width:100px">
                    <progress :value="row.progress" max="100" /> {{ row.progress }}%
                    <small v-if="row.speed">{{ row.speed.toFixed(1) }} MiB/s</small>
                  </td>
                  <td v-if="!creating">
                    <NSpace :size="6">
                      <NButton text size="tiny" type="primary" @click="logs = logs === row.job ? '' : row.job">日志</NButton>
                      <NButton v-if="cancellable(row)" text size="tiny" @click="action('cancel', row.device_id)">取消</NButton>
                      <NButton v-if="ambiguous(row)" text size="tiny" @click="action('recheck', row.device_id)">复核</NButton>
                    </NSpace>
                  </td>
                </tr>
                <tr v-if="logs === row.job"><td colspan="7"><pre>{{ row.logs?.join('\n') || row.message }}</pre></td></tr>
              </template>
            </tbody>
          </table>
        </div>
      </template>
    </div>
    <template #footer>
      <div class="actions">
        <span>{{ pending || (creating ? '请使用可信来源的固件，安装期间请勿断电。' : '关闭窗口后，任务会在后台继续执行。') }}</span>
        <NSpace>
          <NButton @click="emit('close')">关闭</NButton>
          <template v-if="creating">
            <NButton :type="task ? 'default' : 'primary'" :disabled="!file || !!pending" @click="check">{{ task ? '重新预检' : '预检设备' }}</NButton>
            <NButton v-if="task" type="primary" :disabled="!ready.length || !!pending || !credentialReady" @click="start">确认升级 {{ ready.length }} 台</NButton>
          </template>
          <template v-else>
            <NButton v-if="rows.some(cancellable)" :disabled="!!pending" @click="action('cancel')">取消未安装任务</NButton>
            <NButton v-if="retry.length" :disabled="!!pending" @click="retryCheck">重新预检未完成设备</NButton>
          </template>
        </NSpace>
      </div>
    </template>
  </NModal>
</template>

<style scoped>
.firmware { display:grid; gap:15px; grid-template-columns:minmax(0,1fr); max-height:70vh; overflow:auto; color:var(--pc-text) }
.drop,.actions,.stats,.metadata { display:flex; align-items:center; flex-wrap:wrap; gap:12px }
.drop { padding:18px; cursor:pointer; color:var(--pc-blue); background:var(--pc-surface-alt); border:1px dashed var(--pc-border); border-radius:10px; font:inherit; overflow-wrap:anywhere }
.drop:hover,.drag { border-color:var(--pc-blue) }
.drop span { margin-left:auto }
.metadata,.actions,.stats,small,.muted { color:var(--pc-muted); font-size:12px }
.metadata strong { color:var(--pc-text); font-size:15px }
.metadata code { flex-basis:100%; word-break:break-all }
.stats { padding-top:12px; border-top:1px solid var(--pc-border); font-variant-numeric:tabular-nums }
.stats b:first-child { color:var(--pc-blue) }
.scroll { overflow:auto; min-height:100px; max-height:39vh; border:1px solid var(--pc-border); border-radius:9px }
table { width:100%; border-collapse:collapse; font-size:13px; font-variant-numeric:tabular-nums }
th,td { padding:10px 12px; text-align:left; border-bottom:1px solid var(--pc-border); max-width:245px; overflow-wrap:anywhere }
th { position:sticky; top:0; z-index:1; background:var(--pc-surface-alt); white-space:nowrap; font-weight:500 }
small,progress { display:block }
progress { accent-color:var(--pc-blue); width:100%; height:7px }
pre { margin:0; white-space:pre-wrap; line-height:1.8; font-size:12px }
.done,.ready { color:var(--pc-green) }
.failed { color:var(--pc-red) }
.unknown,.waiting { color:var(--pc-amber) }
.actions { justify-content:space-between }
</style>
