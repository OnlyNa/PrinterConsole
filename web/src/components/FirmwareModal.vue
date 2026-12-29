<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { NAlert, NButton, NCheckbox, NEmpty, NInputNumber, NModal, NSelect, NSpace, NTag, useMessage } from 'naive-ui'
import { defaults, firmware, type FirmwarePackage, type FirmwareRow, type FirmwareTask } from '../api/firmware'
import { useConsoleStore } from '../stores/console'
import FirmwareCredential from './FirmwareCredential.vue'

type FilterKey = 'all' | 'running' | 'queued' | 'done' | 'waiting' | 'failed' | 'skipped' | 'cancelled' | 'interrupted'

const store = useConsoleStore()
const props = defineProps<{ mode: 'new' | 'history'; ids: string[]; taskId?: string }>()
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
const selectedJob = ref('')
const logOpen = ref(true)
const autoScroll = ref(true)
const filterKey = ref<FilterKey>('all')
const drag = ref(false)
const input = ref<HTMLInputElement>()
const logStreamRef = ref<HTMLElement | null>(null)

const rows = computed(() => task.value?.rows ?? [])
const ready = computed(() => rows.value.filter((r) => r.state === 'ready'))
const running = (r: FirmwareRow) => ['upload', 'verify', 'install', 'reboot'].includes(r.state)
const cancellable = (r: FirmwareRow) => ['queued', 'upload', 'verify'].includes(r.state)
const ambiguous = (r: FirmwareRow) => ['unknown', 'waiting'].includes(r.state)
const retry = computed(() => rows.value.filter((r) => ['failed', 'cancelled', 'interrupted', 'skipped'].includes(r.state)))

const stateTone = (r: FirmwareRow) => {
  if (running(r)) return 'running'
  if (r.state === 'done' || r.state === 'ready') return 'done'
  if (r.state === 'failed') return 'failed'
  if (ambiguous(r)) return 'waiting'
  return 'muted'
}

const createStats = computed(() => {
  const countSkipped = rows.value.filter((r) => r.state === 'skipped').length
  return ['升级', '重刷', '降级']
    .map((op) => ({ label: op, count: ready.value.filter((r) => r.action === op).length }))
    .concat({ label: '跳过', count: countSkipped })
})

const filterChips = computed(() => {
  const list = rows.value
  const count = (state: string) => list.filter((r) => r.state === state).length
  const base: Array<{ key: FilterKey; label: string; count: number; dot: string }> = [
    { key: 'all', label: '全部', count: list.length, dot: '' },
    { key: 'running', label: '执行中', count: list.filter(running).length, dot: 'dot-blue' },
    { key: 'queued', label: '排队', count: count('queued'), dot: 'dot-muted' },
    { key: 'done', label: '成功', count: count('done'), dot: 'dot-green' },
    { key: 'waiting', label: '待确认', count: list.filter(ambiguous).length, dot: 'dot-amber' },
    { key: 'failed', label: '失败', count: count('failed'), dot: 'dot-red' },
  ]
  const extra: Array<{ key: FilterKey; label: string; count: number; dot: string }> = [
    { key: 'skipped', label: '跳过', count: count('skipped'), dot: 'dot-muted' },
    { key: 'cancelled', label: '已取消', count: count('cancelled'), dot: 'dot-muted' },
    { key: 'interrupted', label: '中断', count: count('interrupted'), dot: 'dot-amber' },
  ]
  for (const item of extra) {
    if (item.count > 0 || filterKey.value === item.key) base.push(item)
  }
  return base
})

const visibleRows = computed(() => {
  if (creating.value || filterKey.value === 'all') return rows.value
  return rows.value.filter((r) => {
    if (filterKey.value === 'running') return running(r)
    if (filterKey.value === 'waiting') return ambiguous(r)
    return r.state === filterKey.value
  })
})

const activeLogRow = computed(() => {
  if (creating.value || !rows.value.length) return null
  return rows.value.find((r) => r.job === selectedJob.value) ?? visibleRows.value[0] ?? rows.value[0] ?? null
})

const parsedLogLines = computed(() => {
  const row = activeLogRow.value
  if (!row) return []
  const raw = row.logs?.length ? row.logs : row.message ? [row.message] : []
  return raw.map((line) => {
    const m = /^(\d{2}:\d{2}:\d{2})\s+(.*)$/.exec(line)
    const ts = m ? m[1] : ''
    const msg = m ? m[2] : line
    const isErr = /ERROR|失败|不足|拒绝|异常|中止/i.test(msg)
    return { ts, msg, isErr }
  })
})

const stepperStages = computed(() => {
  const row = activeLogRow.value
  const stages = [
    { name: '上传', idx: 0 },
    { name: '校验解压', idx: 1 },
    { name: '安装组件', idx: 2 },
    { name: '重启验证', idx: 3 },
  ]
  if (!row) return []
  const map: Record<string, number> = {
    queued: -1,
    upload: 0,
    verify: 1,
    install: 2,
    waiting: 3,
    reboot: 3,
    done: 4,
  }
  const cur =
    row.state === 'failed' || row.state === 'cancelled' || row.state === 'interrupted'
      ? row.progress < 30
        ? 0
        : row.progress < 40
          ? 1
          : row.progress < 95
            ? 2
            : 3
      : (map[row.state] ?? 2)
  return stages.map((st) => {
    let status: '' | 'done' | 'current' | 'error' = ''
    let icon = String(st.idx + 1)
    if ((row.state === 'failed' || row.state === 'interrupted') && st.idx === cur) {
      status = 'error'
      icon = '!'
    } else if (st.idx < cur || row.state === 'done') {
      status = 'done'
      icon = '✓'
    } else if (st.idx === cur) {
      status = 'current'
    }
    return { ...st, status, icon }
  })
})

const options = computed(() =>
  history.value.map((t) => ({
    label: new Date(t.created).toLocaleString('zh-CN', { hour12: false }) + '  ·  ' + t.package.name + '  ·  ' + t.rows.length + ' 台',
    value: t.id,
  })),
)

const shortSha = computed(() => {
  const sha = file.value?.sha256 || ''
  return sha.length > 16 ? `${sha.slice(0, 8)}…${sha.slice(-6)}` : sha
})

watch(settings, () => {
  if (creating.value) task.value = undefined
}, { deep: true })

function scrollLogsToBottom() {
  if (!autoScroll.value || !logOpen.value) return
  void nextTick(() => {
    const el = logStreamRef.value
    if (el) el.scrollTop = el.scrollHeight
  })
}

watch(
  () => [activeLogRow.value?.job, parsedLogLines.value.length, logOpen.value],
  () => scrollLogsToBottom(),
)

function selectRow(row: FirmwareRow, ensureLogOpen = true) {
  selectedJob.value = row.job
  if (ensureLogOpen) logOpen.value = true
}

function toggleAutoScroll() {
  autoScroll.value = !autoScroll.value
  if (autoScroll.value) scrollLogsToBottom()
}

async function copyText(text: string, okMsg: string) {
  try {
    await navigator.clipboard.writeText(text)
    message.success(okMsg)
  } catch {
    message.warning('复制失败，请手动选择复制')
  }
}

function copyCurrentLogs() {
  const row = activeLogRow.value
  if (!row) return
  const text = row.logs?.length ? row.logs.join('\n') : row.message
  void copyText(text, `已复制 ${row.name || row.device_id} 的升级日志`)
}

async function execute(label: string, fn: () => Promise<void>) {
  if (pending.value) return
  pending.value = label
  try {
    await fn()
  } catch (err: any) {
    message.error(err.message)
  } finally {
    pending.value = ''
  }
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
    filterKey.value = 'all'
    history.value.unshift(t)
    task.value = t
    selectedJob.value = t.rows[0]?.job ?? ''
    logOpen.value = true
    store.upsertFirmwareTask(t)
  })
}

function retryCheck() {
  if (task.value) {
    const { concurrency, allow_reinstall, allow_downgrade, auto_reboot } = task.value
    settings.value = { concurrency, allow_reinstall, allow_downgrade, auto_reboot }
  }
  selected.value = retry.value.map((r) => r.device_id)
  creating.value = true
  task.value = undefined
  selectedJob.value = ''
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
  const current = rows.value.find((r) => r.job === row.job)
  if (current) Object.assign(current, row)
}

async function refresh() {
  const id = task.value?.id
  if (!id || creating.value) return
  const next = await firmware.get(id)
  if (id === task.value?.id && !creating.value) {
    task.value = next
    if (!next.rows.some((r) => r.job === selectedJob.value)) {
      selectedJob.value = next.rows.find(running)?.job ?? next.rows[0]?.job ?? ''
    }
    store.upsertFirmwareTask(next)
  }
}

function openTask(id: string) {
  const found = history.value.find((t) => t.id === id)
  task.value = found
  file.value = found?.package
  filterKey.value = 'all'
  selectedJob.value = found?.rows.find(running)?.job ?? found?.rows[0]?.job ?? ''
  logOpen.value = true
  refresh().catch((e) => message.error(e.message))
}

const hasActiveRows = computed(() =>
  rows.value.some((r) => ['queued', 'upload', 'verify', 'install', 'reboot'].includes(r.state)),
)

let timer: ReturnType<typeof setInterval>
onMounted(() => {
  window.addEventListener('firmware-progress', progress)
  timer = setInterval(() => {
    if (!creating.value && !pending.value && hasActiveRows.value && !document.hidden) {
      refresh().catch(() => {})
    }
  }, 5000)
  if (!creating.value) {
    execute('读取记录', async () => {
      history.value = await firmware.list()
      if (history.value.length) {
        const target = props.taskId && history.value.some((t) => t.id === props.taskId) ? props.taskId : history.value[0].id
        openTask(target)
      }
    })
  }
})

onUnmounted(() => {
  clearInterval(timer)
  window.removeEventListener('firmware-progress', progress)
})
</script>

<template>
  <NModal
    :show="true"
    preset="card"
    style="width: 1160px; max-width: 96vw"
    :content-style="{ padding: 0, display: 'flex', flexDirection: 'column', overflow: 'hidden' }"
    :mask-closable="false"
    @update:show="emit('close')"
  >
    <template #header>
      <div class="modal-head-inner">
        <span class="modal-title">{{ creating ? '批量升级固件' : '固件升级记录' }}</span>
        <NSelect
          v-if="!creating && history.length"
          size="small"
          class="task-select"
          :options="options"
          :value="task?.id"
          @update:value="openTask"
        />
      </div>
    </template>

    <div class="firmware" :class="{ 'is-history': !creating && !!task }">
      <div v-if="!creating && !pending && !history.length" class="empty-wrap">
        <NEmpty description="暂无升级记录" />
      </div>

      <!-- Create / Precheck Mode -->
      <div v-if="creating" class="create-panel">
        <input
          ref="input"
          hidden
          type="file"
          accept=".fibrepack"
          @change="upload(input?.files?.[0]); input && (input.value = '')"
        />
        <button
          type="button"
          class="drop"
          :class="{ drag }"
          :disabled="!!pending"
          @click="input?.click()"
          @dragover.prevent="drag = true"
          @dragleave="drag = false"
          @drop.prevent="drag = false; upload($event.dataTransfer?.files[0])"
        >
          <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">
            <path d="M4 15v4h16v-4M12 15V4m-5 5 5-5 5 5" />
          </svg>
          <strong>{{ file?.name || '选择或拖入本地 .fibrepack 文件' }}</strong>
          <span>{{ file ? '重新选择' : '已选择 ' + selected.length + ' 台设备' }}</span>
        </button>

        <div v-if="file" class="meta-row meta-box">
          <span class="meta-ver">目标版本 {{ file.version }}</span>
          <span v-if="file.build" class="meta-pill">构建 {{ file.build }}</span>
          <span class="meta-pill">{{ (file.size / 1048576).toFixed(1) }} MiB</span>
          <span class="meta-pill">{{ file.models.join(' / ') }}</span>
          <span class="meta-pill">主板 ≥ V{{ file.min_hw }}</span>
          <button type="button" class="sha-btn" :title="file.sha256" @click="copyText(file.sha256, '已复制 SHA256')">
            <span>SHA256 {{ shortSha }}</span>
            <span>复制</span>
          </button>
        </div>

        <FirmwareCredential @ready="credentialReady = $event" />

        <NSpace align="center" :size="18">
          <NSpace align="center" size="small">
            <span>并发台数</span>
            <NInputNumber
              :value="settings.concurrency || null"
              :min="0"
              :precision="0"
              :disabled="!!pending"
              placeholder="全部"
              clearable
              style="width: 118px"
              size="small"
              @update:value="settings.concurrency = $event || 0"
            />
          </NSpace>
          <NCheckbox v-model:checked="settings.allow_reinstall" :disabled="!!pending">允许同版本重刷</NCheckbox>
          <NCheckbox v-model:checked="settings.allow_downgrade" :disabled="!!pending">允许降级</NCheckbox>
          <NCheckbox v-model:checked="settings.auto_reboot" :disabled="!!pending">成功后自动重启</NCheckbox>
        </NSpace>

        <template v-if="task">
          <div class="create-stats">
            <span v-for="item in createStats" :key="item.label" class="chip-static">
              {{ item.label }} <strong>{{ item.count }}</strong>
            </span>
          </div>
          <NAlert v-if="ready.some((r) => r.action === '降级')" type="warning" :bordered="false">
            本次包含降级，旧版本可能无法使用当前配置。请确认已备份并核对以下设备。
          </NAlert>
          <div class="device-list create-list">
            <div v-for="row in rows" :key="row.job" class="dev-card" :class="{ 'muted-card': row.state === 'skipped' }">
              <div class="dev-top">
                <div class="dev-ident">
                  <span class="state-dot" :class="stateTone(row)" />
                  <span class="dev-name">{{ row.name || row.device_id }}</span>
                  <span class="dev-ip">{{ row.host }}</span>
                  <NTag v-if="row.action" size="tiny" :bordered="false" :type="row.action === '降级' ? 'warning' : 'default'">
                    {{ row.action }}
                  </NTag>
                </div>
                <span class="dev-status-text" :class="stateTone(row)">{{ row.message }}</span>
              </div>
              <div class="dev-mid">
                <div class="dev-hw">
                  <span>{{ row.model || '—' }}<template v-if="row.hw"> · V{{ row.hw }}</template></span>
                  <span>{{ row.current || '—' }} → {{ task.package.version }}</span>
                </div>
              </div>
            </div>
          </div>
        </template>
      </div>

      <!-- History / Active Upgrade Master-Detail Mode -->
      <template v-else-if="task">
        <div class="summary-strip">
          <div v-if="file" class="meta-row">
            <span class="meta-ver">目标版本 {{ file.version }}</span>
            <span v-if="file.build" class="meta-pill">构建 {{ file.build }}</span>
            <span class="meta-pill">{{ (file.size / 1048576).toFixed(1) }} MiB</span>
            <span class="meta-pill">{{ file.models.join(' / ') }}</span>
            <span class="meta-pill">主板 ≥ V{{ file.min_hw }}</span>
            <button type="button" class="sha-btn" :title="file.sha256" @click="copyText(file.sha256, '已复制 SHA256')">
              <span>SHA256 {{ shortSha }}</span>
              <span>复制</span>
            </button>
          </div>
          <div class="filter-row">
            <div class="chips">
              <button
                v-for="chip in filterChips"
                :key="chip.key"
                type="button"
                class="chip"
                :class="{ active: filterKey === chip.key, zero: chip.count === 0 && chip.key !== 'all' }"
                @click="filterKey = chip.key"
              >
                <span v-if="chip.dot" class="chip-dot" :class="chip.dot" />
                <span>{{ chip.label }}</span>
                <strong>{{ chip.count }}</strong>
              </button>
            </div>
            <span class="layout-hint">点击左侧设备可切换右侧实时日志</span>
          </div>
        </div>

        <div class="workspace">
          <section class="device-pane" :class="{ full: !logOpen || !activeLogRow }">
            <div class="pane-head">
              <span>设备列表 · 显示 {{ visibleRows.length }} / {{ rows.length }} 台</span>
              <button type="button" class="link-btn muted" @click="logOpen = !logOpen">
                {{ logOpen ? '隐藏日志栏' : '展开日志栏' }}
              </button>
            </div>
            <div class="device-list">
              <div
                v-for="row in visibleRows"
                :key="row.job"
                class="dev-card"
                :class="{ selected: activeLogRow?.job === row.job && logOpen, 'muted-card': row.state === 'skipped' }"
                @click="selectRow(row, true)"
              >
                <div class="dev-top">
                  <div class="dev-ident">
                    <span class="state-dot" :class="stateTone(row)" />
                    <span class="dev-name">{{ row.name || row.device_id }}</span>
                    <span class="dev-ip">{{ row.host }}</span>
                    <span v-if="row.action" class="op-badge" :class="{ downgrade: row.action === '降级' }">{{ row.action }}</span>
                  </div>
                  <div class="dev-pct-wrap">
                    <span v-if="row.speed" class="dev-speed">{{ row.speed.toFixed(1) }} MiB/s</span>
                    <span class="dev-pct">{{ row.progress }}%</span>
                  </div>
                </div>
                <div class="dev-mid">
                  <div class="dev-hw">
                    <span>{{ row.model || '—' }}<template v-if="row.hw"> · V{{ row.hw }}</template></span>
                    <span>{{ row.current || '—' }} → {{ task.package.version }}</span>
                  </div>
                  <span class="dev-status-text" :class="stateTone(row)" :title="row.message">{{ row.message }}</span>
                </div>
                <div class="dev-bot">
                  <div class="bar-track">
                    <div class="bar-fill" :class="stateTone(row)" :style="{ width: row.progress + '%' }" />
                  </div>
                  <div class="card-actions" @click.stop>
                    <button v-if="cancellable(row)" type="button" class="pc-btn pc-btn-xs pc-btn-danger-soft" @click="action('cancel', row.device_id)">
                      取消
                    </button>
                    <button v-if="ambiguous(row)" type="button" class="pc-btn pc-btn-xs pc-btn-secondary" @click="action('recheck', row.device_id)">
                      复核
                    </button>
                    <button type="button" class="pc-btn pc-btn-xs pc-btn-ghost" @click="selectRow(row, true)">日志</button>
                  </div>
                </div>
              </div>
              <div v-if="!visibleRows.length" class="empty-filter">当前筛选条件下暂无设备</div>
            </div>
          </section>

          <aside v-if="logOpen && activeLogRow" class="log-pane">
            <div class="log-head">
              <div class="log-head-top">
                <div class="log-device-title">
                  <span class="state-dot" :class="stateTone(activeLogRow)" />
                  <strong>{{ activeLogRow.name || activeLogRow.device_id }}</strong>
                  <span>{{ activeLogRow.host }}</span>
                </div>
                <div class="log-tools">
                  <button type="button" class="pc-btn pc-btn-xs pc-btn-ghost" :aria-pressed="autoScroll" @click="toggleAutoScroll">
                    自动滚底
                  </button>
                  <button type="button" class="pc-btn pc-btn-xs pc-btn-ghost" @click="copyCurrentLogs">复制日志</button>
                  <button type="button" class="pc-btn pc-btn-xs pc-btn-ghost pc-btn-icon" aria-label="收起日志" title="收起日志" @click="logOpen = false">✕</button>
                </div>
              </div>
              <div class="stepper">
                <div v-for="st in stepperStages" :key="st.idx" class="step" :class="st.status">
                  <span class="step-num">{{ st.icon }}</span>
                  <span>{{ st.name }}</span>
                </div>
              </div>
            </div>
            <div ref="logStreamRef" class="log-stream">
              <div
                v-for="(line, idx) in parsedLogLines"
                :key="idx"
                class="log-line"
                :class="{ 'err-line': line.isErr, latest: !line.isErr && idx === parsedLogLines.length - 1 }"
              >
                <span v-if="line.ts" class="log-ts">{{ line.ts }}</span>
                <span class="log-msg">{{ line.msg }}</span>
              </div>
            </div>
          </aside>
        </div>
      </template>
    </div>

    <template #footer>
      <div class="actions">
        <span>{{ pending || (creating ? '请使用可信来源的固件，安装期间请勿断电。' : '关闭窗口后，任务会在后台继续执行，可通过顶栏状态胶囊随时返回。') }}</span>
        <NSpace>
          <NButton @click="emit('close')">关闭</NButton>
          <template v-if="creating">
            <NButton :type="task ? 'default' : 'primary'" :disabled="!file || !!pending" @click="check">
              {{ task ? '重新预检' : '预检设备' }}
            </NButton>
            <NButton v-if="task" type="primary" :disabled="!ready.length || !!pending || !credentialReady" @click="start">
              确认升级 {{ ready.length }} 台
            </NButton>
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
.modal-head-inner {
  display: flex;
  align-items: center;
  gap: 12px;
  min-width: 0;
  padding-right: 12px;
}
.modal-title {
  font-size: 16px;
  font-weight: 600;
  white-space: nowrap;
}
.task-select {
  max-width: 480px;
  min-width: 240px;
}

.firmware {
  display: flex;
  flex-direction: column;
  max-height: 76vh;
  overflow: hidden;
  color: var(--pc-text);
}
.firmware.is-history {
  height: min(640px, 74vh);
}
.empty-wrap {
  padding: 48px 20px;
}

/* Create / Precheck Panel */
.create-panel {
  display: flex;
  flex-direction: column;
  gap: 14px;
  padding: 16px 20px;
  overflow-y: auto;
  overscroll-behavior: contain;
}
.drop {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 12px;
  padding: 16px 18px;
  cursor: pointer;
  color: var(--pc-blue);
  background: var(--pc-surface-alt);
  border: 1px dashed var(--pc-border);
  border-radius: 10px;
  font: inherit;
  overflow-wrap: anywhere;
}
.drop:hover,
.drag {
  border-color: var(--pc-blue);
}
.drop span {
  margin-left: auto;
  color: var(--pc-muted);
  font-size: 12px;
}
.meta-box {
  padding: 10px 12px;
  border-radius: 9px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
}
.create-stats {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  padding-top: 10px;
  border-top: 1px solid var(--pc-border);
}
.chip-static {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 24px;
  padding: 0 10px;
  border-radius: 999px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
  font-size: 12px;
  color: var(--pc-muted);
}
.chip-static strong {
  color: var(--pc-text);
}
.create-list {
  max-height: 260px;
  padding: 0;
}

/* Summary Strip */
.summary-strip {
  padding: 12px 20px;
  border-bottom: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  display: flex;
  flex-direction: column;
  gap: 10px;
  flex-shrink: 0;
}
.meta-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 10px;
  font-size: 12px;
  color: var(--pc-muted);
}
.meta-ver {
  font-size: 14px;
  font-weight: 600;
  color: var(--pc-text);
}
.meta-pill {
  padding: 2px 8px;
  border-radius: 6px;
  background: var(--pc-surface);
  border: 1px solid var(--pc-border);
  font-size: 11.5px;
  color: var(--pc-muted);
}
.sha-btn {
  margin-left: auto;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 2px 8px;
  border-radius: 6px;
  border: 1px solid transparent;
  background: transparent;
  color: var(--pc-muted);
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 11.5px;
  cursor: pointer;
}
.sha-btn:hover {
  background: var(--pc-surface);
  border-color: var(--pc-border);
  color: var(--pc-text);
}

.filter-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  flex-wrap: wrap;
}
.chips {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.chip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 26px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  color: var(--pc-muted);
  font-size: 12px;
  cursor: pointer;
  transition: all 0.15s;
  font-variant-numeric: tabular-nums;
}
.chip:hover {
  border-color: var(--pc-border-strong);
  color: var(--pc-text);
}
.chip.active {
  border-color: var(--pc-blue);
  background: rgba(56, 189, 248, 0.12);
  color: var(--pc-text);
  font-weight: 500;
}
.chip.zero {
  opacity: 0.45;
}
.chip-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
}
.dot-blue { background: var(--pc-blue); }
.dot-green { background: var(--pc-green); }
.dot-red { background: var(--pc-red); }
.dot-amber { background: var(--pc-amber); }
.dot-muted { background: var(--pc-muted); }
.layout-hint {
  font-size: 12px;
  color: var(--pc-muted);
}

/* Master-Detail Workspace */
.workspace {
  flex: 1;
  min-height: 0;
  display: flex;
  overflow: hidden;
}
.device-pane {
  flex: 1 1 54%;
  min-width: 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
  border-right: 1px solid var(--pc-border);
}
.device-pane.full {
  flex-basis: 100%;
  border-right: none;
}
.pane-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 9px 16px;
  border-bottom: 1px solid var(--pc-border);
  font-size: 12px;
  color: var(--pc-muted);
  flex-shrink: 0;
}
.device-list {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  overscroll-behavior: contain;
  padding: 10px 12px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.dev-card {
  flex-shrink: 0;
  padding: 11px 14px;
  border-radius: 10px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  cursor: pointer;
  transition: border-color 0.15s, background-color 0.15s;
  display: flex;
  flex-direction: column;
  gap: 7px;
}
.dev-card:hover {
  border-color: var(--pc-border-strong);
  background: var(--pc-hover);
}
.dev-card.selected {
  border-color: rgba(56, 189, 248, 0.55);
  background: rgba(56, 189, 248, 0.08);
  box-shadow: inset 3px 0 0 var(--pc-blue);
}
.dev-card.muted-card {
  opacity: 0.65;
}
.dev-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
.dev-ident {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}
.state-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  flex-shrink: 0;
}
.state-dot.running {
  background: var(--pc-blue);
  box-shadow: 0 0 0 0 rgba(56, 189, 248, 0.6);
  animation: fw-card-pulse 1.6s infinite;
}
.state-dot.done { background: var(--pc-green); }
.state-dot.failed { background: var(--pc-red); }
.state-dot.waiting { background: var(--pc-amber); }
.state-dot.muted { background: var(--pc-muted); }

@keyframes fw-card-pulse {
  0% { box-shadow: 0 0 0 0 rgba(56, 189, 248, 0.55); }
  70% { box-shadow: 0 0 0 6px rgba(56, 189, 248, 0); }
  100% { box-shadow: 0 0 0 0 rgba(56, 189, 248, 0); }
}

.dev-name {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--pc-text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.dev-ip {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 12px;
  color: var(--pc-muted);
}
.op-badge {
  padding: 1px 7px;
  border-radius: 5px;
  font-size: 11px;
  background: rgba(148, 163, 184, 0.14);
  color: var(--pc-text);
  flex-shrink: 0;
}
.op-badge.downgrade {
  background: rgba(251, 191, 36, 0.16);
  color: var(--pc-amber);
}
.dev-pct-wrap {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}
.dev-speed {
  font-size: 11.5px;
  color: var(--pc-muted);
  font-variant-numeric: tabular-nums;
}
.dev-pct {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 13px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  color: var(--pc-text);
}
.dev-mid {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  font-size: 12px;
  color: var(--pc-muted);
}
.dev-hw {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
.dev-status-text {
  text-align: right;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  max-width: 240px;
}
.dev-status-text.running { color: var(--pc-blue); }
.dev-status-text.done { color: var(--pc-green); }
.dev-status-text.failed { color: var(--pc-red); }
.dev-status-text.waiting { color: var(--pc-amber); }

.dev-bot {
  display: flex;
  align-items: center;
  gap: 10px;
}
.bar-track {
  flex: 1;
  height: 5px;
  border-radius: 999px;
  background: rgba(148, 163, 184, 0.16);
  overflow: hidden;
}
.bar-fill {
  height: 100%;
  border-radius: 999px;
  background: var(--pc-blue);
  transition: width 0.25s ease;
}
.bar-fill.done { background: var(--pc-green); }
.bar-fill.failed { background: var(--pc-red); }
.bar-fill.waiting { background: var(--pc-amber); }
.bar-fill.muted { background: var(--pc-muted); }

.card-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}
.link-btn {
  border: none;
  background: transparent;
  color: var(--pc-blue);
  font-size: 12px;
  cursor: pointer;
  padding: 2px 5px;
  border-radius: 4px;
}
.link-btn:hover { background: rgba(56, 189, 248, 0.12); }
.link-btn.danger { color: var(--pc-red); }
.link-btn.danger:hover { background: rgba(248, 113, 113, 0.12); }
.link-btn.muted { color: var(--pc-muted); }
.link-btn.muted:hover { background: var(--pc-hover); color: var(--pc-text); }
.empty-filter {
  padding: 36px 12px;
  text-align: center;
  color: var(--pc-muted);
  font-size: 12.5px;
}

/* Right Log Inspector Pane */
.log-pane {
  flex: 1 1 46%;
  min-width: 340px;
  min-height: 0;
  display: flex;
  flex-direction: column;
  background: var(--pc-surface-alt);
}
.log-head {
  padding: 11px 16px;
  border-bottom: 1px solid var(--pc-border);
  display: flex;
  flex-direction: column;
  gap: 9px;
  flex-shrink: 0;
  background: var(--pc-surface);
}
.log-head-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.log-device-title {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}
.log-device-title strong {
  font-size: 13.5px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.log-device-title span:last-child {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 12px;
  color: var(--pc-muted);
}
.log-tools {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}
.mini-btn {
  height: 25px;
  padding: 0 9px;
  border-radius: 6px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  color: var(--pc-muted);
  font-size: 11.5px;
  cursor: pointer;
}
.mini-btn:hover {
  border-color: var(--pc-border-strong);
  color: var(--pc-text);
}
.mini-btn.active {
  border-color: rgba(56, 189, 248, 0.5);
  color: var(--pc-blue);
  background: rgba(56, 189, 248, 0.1);
}

.stepper {
  display: grid;
  grid-template-columns: repeat(4, 1fr);
  gap: 6px;
}
.step {
  display: flex;
  align-items: center;
  gap: 5px;
  padding: 4px 7px;
  border-radius: 6px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
  font-size: 11.5px;
  color: var(--pc-muted);
}
.step.done {
  border-color: rgba(52, 211, 153, 0.35);
  color: var(--pc-green);
}
.step.current {
  border-color: rgba(56, 189, 248, 0.5);
  background: rgba(56, 189, 248, 0.08);
  color: var(--pc-blue);
  font-weight: 500;
}
.step.error {
  border-color: rgba(248, 113, 113, 0.45);
  color: var(--pc-red);
}
.step-num {
  width: 15px;
  height: 15px;
  border-radius: 50%;
  display: grid;
  place-items: center;
  font-size: 10px;
  background: rgba(148, 163, 184, 0.14);
  flex-shrink: 0;
}
.step.done .step-num { background: rgba(52, 211, 153, 0.2); }
.step.current .step-num { background: rgba(56, 189, 248, 0.2); }
.step.error .step-num { background: rgba(248, 113, 113, 0.2); }

.log-stream {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  overscroll-behavior: contain;
  padding: 10px 12px;
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 12px;
  line-height: 1.75;
}
.log-line {
  display: flex;
  gap: 10px;
  padding: 2px 6px;
  border-radius: 5px;
}
.log-line:hover {
  background: rgba(148, 163, 184, 0.07);
}
.log-line.latest {
  background: rgba(56, 189, 248, 0.08);
  color: var(--pc-text);
}
.log-line.err-line {
  background: rgba(248, 113, 113, 0.1);
  color: var(--pc-red);
}
.log-ts {
  color: var(--pc-muted);
  opacity: 0.8;
  flex-shrink: 0;
  user-select: none;
}
.log-msg {
  word-break: break-word;
}

.actions {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 12px;
  color: var(--pc-muted);
  font-size: 12px;
}

/* Custom sleek scrollbars (no native Windows arrows) */
.create-panel::-webkit-scrollbar,
.device-list::-webkit-scrollbar,
.log-stream::-webkit-scrollbar {
  width: 6px;
  height: 6px;
}
.create-panel::-webkit-scrollbar-button,
.device-list::-webkit-scrollbar-button,
.log-stream::-webkit-scrollbar-button {
  display: none;
  width: 0;
  height: 0;
}
.create-panel::-webkit-scrollbar-track,
.device-list::-webkit-scrollbar-track,
.log-stream::-webkit-scrollbar-track {
  background: transparent;
}
.create-panel::-webkit-scrollbar-thumb,
.device-list::-webkit-scrollbar-thumb,
.log-stream::-webkit-scrollbar-thumb {
  background: rgba(132, 144, 163, 0.36);
  border-radius: 999px;
}
.create-panel::-webkit-scrollbar-thumb:hover,
.device-list::-webkit-scrollbar-thumb:hover,
.log-stream::-webkit-scrollbar-thumb:hover {
  background: rgba(132, 144, 163, 0.62);
}
.create-panel::-webkit-scrollbar-corner,
.device-list::-webkit-scrollbar-corner,
.log-stream::-webkit-scrollbar-corner {
  background: transparent;
}

@media (max-width: 860px) {
  .workspace {
    flex-direction: column;
  }
  .device-pane {
    flex: 0 0 44%;
    border-right: none;
    border-bottom: 1px solid var(--pc-border);
  }
  .log-pane {
    flex: 1 1 56%;
    min-width: 0;
  }
  .stepper {
    grid-template-columns: repeat(2, 1fr);
  }
}
</style>
