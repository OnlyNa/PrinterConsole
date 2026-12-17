<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { terminalWsUrl } from '../api/client'
import { useConsoleStore } from '../stores/console'
import type { DeviceView, HostKeyChallenge, TerminalPreset, TerminalServerEvent } from '../types'

interface TerminalOutputLine {
  id: number
  stream: 'stdout' | 'stderr' | 'meta'
  text: string
}

interface TerminalEntry {
  id: string
  command: string
  cwd: string
  lines: TerminalOutputLine[]
  status: 'running' | 'done' | 'error'
  exitCode?: number
  durationMs?: number
  cancelled?: boolean
  errorText?: string
}

const MAX_LINES = 5000
const MAX_HISTORY = 100
const HISTORY_ENABLED_KEY = 'pc-term-history-enabled'

const SENSITIVE_PATTERNS: RegExp[] = [
  /\b(password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key)\s*[:=]/i,
  /\bauthorization\s*:\s*bearer\b/i,
  /\bbearer\s+[a-z0-9._-]{6,}/i,
  /\bsshpass\b/i,
  /\bsudo\s+-[a-z]*S\b/i,
  /\|\s*sudo\b/i,
  /\bcurl\b[^\n]*\s(-u|--user)\s+/i,
  /\bexport\s+[A-Z0-9_]*(PASS|TOKEN|SECRET|KEY)[A-Z0-9_]*=/i,
]

function isSensitiveCommand(cmd: string): boolean {
  return SENSITIVE_PATTERNS.some((re) => re.test(cmd))
}

const PRESETS: TerminalPreset[] = [
  { label: '服务状态', command: 'systemctl status klipper moonraker --no-pager' },
  { label: '系统日志', command: 'journalctl -n 50 --no-pager' },
  { label: '磁盘空间', command: 'df -h' },
  { label: '进程占用', command: 'ps aux --sort=-%cpu | head -n 20' },
  { label: '网络接口', command: 'ip -br a' },
]

const props = defineProps<{
  devView: DeviceView
  sessionId: string
  showModeTabs?: boolean
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'switch-mode', mode: 'gcode'): void
}>()

const store = useConsoleStore()

const connState = ref<'connecting' | 'ready' | 'error' | 'closed'>('connecting')
const connError = ref('')
const cwd = ref('~')
const remoteUser = ref('')
const remoteHost = ref('')
const commandInput = ref('')
const entries = ref<TerminalEntry[]>([])
const runningId = ref<string | null>(null)
const followScroll = ref(true)

const history = ref<string[]>([])
const historyIndex = ref(-1)
const draftBeforeHistory = ref('')
const historyEnabled = ref(localStorage.getItem(HISTORY_ENABLED_KEY) !== 'false')
const historyNotice = ref('')
let historyNoticeTimer: number | null = null

const outputRef = ref<HTMLElement | null>(null)
const inputRef = ref<HTMLInputElement | null>(null)

let ws: WebSocket | null = null
let seq = 0
let lineSeq = 0
let closedByUser = false

const isRunning = computed(() => runningId.value !== null)

const shortCwd = computed(() => {
  const val = cwd.value || '~'
  const user = remoteUser.value || props.devView.device.ssh_user
  const homePrefix = user ? `/home/${user}` : ''
  if (homePrefix && val === homePrefix) return '~'
  if (homePrefix && val.startsWith(homePrefix + '/')) return '~' + val.slice(homePrefix.length)
  return val
})

const statusLabel = computed(() => {
  if (connState.value === 'connecting') return '连接中'
  if (connState.value === 'error') return '连接异常'
  if (connState.value === 'closed') return '已断开'
  return isRunning.value ? '执行中' : '已连接'
})

function historyStorageKey(deviceId: string): string {
  return `pc-term-history:${deviceId}`
}

function loadHistory(deviceId: string) {
  try {
    const raw = localStorage.getItem(historyStorageKey(deviceId))
    const parsed = raw ? JSON.parse(raw) : []
    history.value = Array.isArray(parsed) ? parsed.filter((x) => typeof x === 'string') : []
  } catch {
    history.value = []
  }
  historyIndex.value = -1
  draftBeforeHistory.value = ''
}

function setHistoryNotice(msg: string) {
  historyNotice.value = msg
  if (historyNoticeTimer !== null) {
    clearTimeout(historyNoticeTimer)
    historyNoticeTimer = null
  }
  if (msg) {
    historyNoticeTimer = window.setTimeout(() => {
      historyNotice.value = ''
      historyNoticeTimer = null
    }, 4000)
  }
}

function toggleHistoryEnabled() {
  historyEnabled.value = !historyEnabled.value
  try {
    localStorage.setItem(HISTORY_ENABLED_KEY, historyEnabled.value ? 'true' : 'false')
  } catch {
    // ignore
  }
  setHistoryNotice(historyEnabled.value ? '已开启命令历史记录' : '已关闭命令历史记录（新命令不写入本地）')
}

function clearHistory() {
  history.value = []
  historyIndex.value = -1
  draftBeforeHistory.value = ''
  try {
    localStorage.removeItem(historyStorageKey(props.devView.device.id))
  } catch {
    // ignore
  }
  setHistoryNotice('已清空当前设备命令历史')
}

function pushHistory(cmd: string) {
  const trimmed = cmd.trim()
  if (!trimmed) return
  if (!historyEnabled.value) return
  if (isSensitiveCommand(trimmed)) {
    setHistoryNotice('检测到敏感参数，该命令未写入本地历史')
    return
  }
  const deduped = [trimmed, ...history.value.filter((item) => item !== trimmed)].slice(0, MAX_HISTORY)
  history.value = deduped
  historyIndex.value = -1
  draftBeforeHistory.value = ''
  try {
    localStorage.setItem(historyStorageKey(props.devView.device.id), JSON.stringify(deduped))
  } catch {
    // Ignore storage quota errors.
  }
}

function trimTotalLines() {
  let total = entries.value.reduce((sum, e) => sum + e.lines.length, 0)
  while (total > MAX_LINES && entries.value.length > 0) {
    const first = entries.value[0]
    if (first.lines.length > 0 && entries.value.length === 1) {
      const overflow = total - MAX_LINES
      first.lines.splice(0, overflow)
      total -= overflow
    } else {
      total -= first.lines.length
      entries.value.shift()
    }
  }
}

function scrollToBottom(force = false) {
  if (!force && !followScroll.value) return
  nextTick(() => {
    const el = outputRef.value
    if (el) {
      el.scrollTop = el.scrollHeight
    }
  })
}

function handleOutputScroll() {
  const el = outputRef.value
  if (!el) return
  const distanceFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight
  followScroll.value = distanceFromBottom < 36
}

function handleHostKeyDetails(code: string | undefined, details: unknown) {
  if (code !== 'host_key_untrusted' && code !== 'host_key_mismatch') return
  const d = (details ?? {}) as Record<string, any>
  const challenge: HostKeyChallenge | null = props.devView.status.host_key_challenge ?? (
    d.host_port
      ? {
          host_port: String(d.host_port),
          key_type: String(d.key_type || ''),
          fingerprint_sha256: String(d.fingerprint_sha256 || d.actual_fingerprint || ''),
          expected_fingerprint: d.expected_fingerprint ? String(d.expected_fingerprint) : undefined,
          public_key_base64: String(d.public_key_base64 || d.actual_public_key_base64 || ''),
          mismatch: code === 'host_key_mismatch',
        }
      : null
  )
  if (challenge) {
    store.enqueueHostKeyPrompt(
      {
        deviceId: props.devView.device.id,
        deviceName: props.devView.device.name,
        challenge,
      },
      true,
    )
  }
}

function disconnectSocket() {
  closedByUser = true
  if (ws) {
    try {
      ws.close()
    } catch {
      // Ignore close error.
    }
    ws = null
  }
  runningId.value = null
}

function connectSocket() {
  disconnectSocket()
  closedByUser = false
  connState.value = 'connecting'
  connError.value = ''

  const socket = new WebSocket(terminalWsUrl(props.devView.device.id, props.sessionId))
  ws = socket

  socket.onmessage = (ev) => {
    if (ws !== socket) return
    let msg: TerminalServerEvent
    try {
      msg = JSON.parse(ev.data)
    } catch {
      return
    }

    switch (msg.type) {
      case 'init': {
        connState.value = 'ready'
        connError.value = ''
        cwd.value = msg.cwd || '~'
        remoteUser.value = msg.ssh_user || props.devView.device.ssh_user
        remoteHost.value = msg.host || props.devView.device.host
        nextTick(() => inputRef.value?.focus())
        break
      }

      case 'start': {
        const id = msg.id || `cmd-${++seq}`
        runningId.value = id
        entries.value.push({
          id,
          command: msg.command || '',
          cwd: msg.cwd || cwd.value,
          lines: [],
          status: 'running',
        })
        followScroll.value = true
        scrollToBottom(true)
        break
      }

      case 'output': {
        const entry = entries.value.find((e) => e.id === msg.id) ?? entries.value[entries.value.length - 1]
        if (entry) {
          entry.lines.push({
            id: ++lineSeq,
            stream: msg.stream === 'stderr' ? 'stderr' : 'stdout',
            text: msg.line ?? '',
          })
          trimTotalLines()
          scrollToBottom()
        }
        break
      }

      case 'exit': {
        if (msg.cwd) {
          cwd.value = msg.cwd
        }
        const entry = entries.value.find((e) => e.id === msg.id)
        if (entry) {
          entry.status = msg.error && !msg.cancelled && (msg.exit_code ?? -1) < 0 ? 'error' : 'done'
          entry.exitCode = msg.exit_code
          entry.durationMs = msg.duration_ms
          entry.cancelled = !!msg.cancelled
          entry.errorText = msg.error || undefined
        }
        if (runningId.value === msg.id) {
          runningId.value = null
        }
        if (msg.code === 'host_key_untrusted' || msg.code === 'host_key_mismatch') {
          handleHostKeyDetails(msg.code, msg.details)
        }
        scrollToBottom()
        break
      }

      case 'error': {
        const text = msg.message || '终端执行出错'
        if (connState.value === 'connecting') {
          connState.value = 'error'
          connError.value = text
          handleHostKeyDetails(msg.code, msg.details)
        } else {
          const target = msg.id ? entries.value.find((e) => e.id === msg.id) : null
          if (target) {
            target.lines.push({ id: ++lineSeq, stream: 'meta', text })
            target.status = 'error'
            target.errorText = text
          } else {
            entries.value.push({
              id: `err-${++seq}`,
              command: '',
              cwd: cwd.value,
              lines: [{ id: ++lineSeq, stream: 'meta', text }],
              status: 'error',
              errorText: text,
            })
          }
          scrollToBottom(true)
        }
        break
      }
    }
  }

  socket.onerror = () => {
    if (ws !== socket) return
    if (connState.value === 'connecting') {
      connState.value = 'error'
      connError.value = '无法建立终端 WebSocket 连接'
    }
  }

  socket.onclose = () => {
    if (ws !== socket) return
    ws = null
    if (runningId.value) {
      const active = entries.value.find((e) => e.id === runningId.value)
      if (active && active.status === 'running') {
        active.status = 'error'
        active.errorText = '连接已断开'
      }
      runningId.value = null
    }
    if (!closedByUser && connState.value !== 'error') {
      connState.value = 'closed'
    }
  }
}

function sendExec(rawCommand?: string) {
  const cmd = (rawCommand ?? commandInput.value).trim()
  if (!cmd) return
  if (connState.value !== 'ready' || !ws || ws.readyState !== WebSocket.OPEN) {
    connError.value = '终端未连接，请点击重连'
    return
  }
  if (isRunning.value) return

  pushHistory(cmd)
  if (rawCommand === undefined) {
    commandInput.value = ''
  }
  const id = `cmd-${++seq}-${Date.now().toString(36)}`
  ws.send(JSON.stringify({ type: 'exec', id, command: cmd }))
}

function cancelRunning() {
  if (!ws || ws.readyState !== WebSocket.OPEN || !isRunning.value) return
  ws.send(JSON.stringify({ type: 'cancel' }))
}

function handlePresetClick(preset: TerminalPreset, ev: MouseEvent) {
  if (ev.shiftKey || isRunning.value || connState.value !== 'ready') {
    commandInput.value = preset.command
    nextTick(() => inputRef.value?.focus())
    return
  }
  sendExec(preset.command)
}

function clearOutput() {
  entries.value = []
}

function handleInputKeydown(ev: KeyboardEvent) {
  if (ev.key === 'Enter') {
    ev.preventDefault()
    if (!isRunning.value) {
      sendExec()
    }
    return
  }
  if (ev.ctrlKey && (ev.key === 'l' || ev.key === 'L')) {
    ev.preventDefault()
    clearOutput()
    return
  }
  if (ev.ctrlKey && (ev.key === 'c' || ev.key === 'C')) {
    if (isRunning.value) {
      ev.preventDefault()
      cancelRunning()
    }
    return
  }
  if (ev.key === 'ArrowUp') {
    if (history.value.length === 0) return
    ev.preventDefault()
    if (historyIndex.value === -1) {
      draftBeforeHistory.value = commandInput.value
    }
    const nextIdx = Math.min(history.value.length - 1, historyIndex.value + 1)
    historyIndex.value = nextIdx
    commandInput.value = history.value[nextIdx]
    return
  }
  if (ev.key === 'ArrowDown') {
    if (historyIndex.value === -1) return
    ev.preventDefault()
    const nextIdx = historyIndex.value - 1
    historyIndex.value = nextIdx
    commandInput.value = nextIdx >= 0 ? history.value[nextIdx] : draftBeforeHistory.value
  }
}

watch(
  () => props.devView.device.id,
  (id) => {
    entries.value = []
    commandInput.value = ''
    cwd.value = '~'
    remoteUser.value = ''
    remoteHost.value = ''
    followScroll.value = true
    historyNotice.value = ''
    loadHistory(id)
    connectSocket()
  },
)

onMounted(() => {
  loadHistory(props.devView.device.id)
  connectSocket()
})

onBeforeUnmount(() => {
  if (historyNoticeTimer !== null) {
    clearTimeout(historyNoticeTimer)
    historyNoticeTimer = null
  }
  disconnectSocket()
})
</script>

<template>
  <aside class="term-panel" aria-label="命令行调试面板">
    <div class="term-head">
      <div class="term-head-left">
        <span class="term-dot" :class="[connState, { running: isRunning }]" />
        <div v-if="showModeTabs" class="pane-tabs" role="tablist" aria-label="右侧调试面板切换">
          <button type="button" role="tab" aria-selected="false" class="pane-tab" @click="emit('switch-mode', 'gcode')">
            G-code
          </button>
          <button type="button" role="tab" aria-selected="true" class="pane-tab active">SSH 终端</button>
        </div>
        <span v-else class="term-title" :title="devView.device.name">{{ devView.device.name }}</span>
        <span class="term-host mono truncate">
          {{ remoteUser || devView.device.ssh_user }}@{{ remoteHost || devView.device.host }}
        </span>
      </div>
      <div class="term-head-actions">
        <span class="term-state-badge">{{ statusLabel }}</span>
        <button
          type="button"
          class="term-icon-btn"
          :class="{ active: historyEnabled }"
          title="切换是否在本地保存命令历史"
          @click="toggleHistoryEnabled"
        >
          {{ historyEnabled ? '历史:开' : '历史:关' }}
        </button>
        <button type="button" class="term-icon-btn" title="清空已保存的本地命令历史" @click="clearHistory">
          清空历史
        </button>
        <button type="button" class="term-icon-btn" title="清屏 (Ctrl+L)" @click="clearOutput">清屏</button>
        <button type="button" class="term-icon-btn" title="重新连接 SSH 终端" @click="connectSocket">重连</button>
        <button type="button" class="term-icon-btn" title="收起命令行面板" @click="emit('close')">关闭</button>
      </div>
    </div>

    <div v-if="historyNotice" class="term-notice-bar">{{ historyNotice }}</div>

    <div class="term-presets">
      <button
        v-for="preset in PRESETS"
        :key="preset.label"
        type="button"
        class="preset-chip"
        :title="`${preset.command}\n点击立即执行 · Shift+点击仅填入`"
        @click="handlePresetClick(preset, $event)"
      >
        {{ preset.label }}
      </button>
    </div>

    <div v-if="connError" class="term-banner-err">
      <span>{{ connError }}</span>
      <button type="button" class="term-retry-btn" @click="connectSocket">重试</button>
    </div>

    <div ref="outputRef" class="term-output mono" @scroll="handleOutputScroll">
      <div v-if="entries.length === 0" class="term-empty">
        <div>已就绪，输入 Shell 命令后按 Enter 执行（非 PTY 模式，适合查看日志、进程与服务状态）。</div>
        <div class="term-empty-sub">支持 cd 记忆目录、↑/↓ 历史命令、tail -f 实时输出与点击“停止”或 Ctrl+C 中断。</div>
      </div>

      <div v-for="entry in entries" :key="entry.id" class="term-entry">
        <div v-if="entry.command" class="term-cmd-row">
          <span class="term-prompt-sign">$</span>
          <span class="term-cmd-text">{{ entry.command }}</span>
          <span class="term-cmd-cwd">{{ entry.cwd }}</span>
        </div>

        <div v-for="line in entry.lines" :key="line.id" class="term-line" :class="line.stream">
          {{ line.text }}
        </div>

        <div class="term-entry-foot">
          <span v-if="entry.status === 'running'" class="foot-tag running">运行中...</span>
          <span v-else-if="entry.cancelled" class="foot-tag warn">
            已中断 · {{ entry.durationMs ?? 0 }}ms
          </span>
          <span v-else-if="entry.status === 'error'" class="foot-tag err">
            {{ entry.errorText || '执行失败' }}
          </span>
          <span v-else class="foot-tag" :class="entry.exitCode === 0 ? 'ok' : 'err'">
            exit {{ entry.exitCode ?? 0 }} · {{ entry.durationMs ?? 0 }}ms
          </span>
        </div>
      </div>
    </div>

    <button
      v-if="!followScroll && entries.length > 0"
      type="button"
      class="scroll-bottom-pill"
      @click="followScroll = true; scrollToBottom(true)"
    >
      回到底部 ↓
    </button>

    <div class="term-input-bar">
      <span class="term-cwd-prompt mono" :title="cwd">{{ shortCwd }} $</span>
      <input
        ref="inputRef"
        v-model="commandInput"
        type="text"
        class="term-input mono"
        :disabled="connState !== 'ready'"
        :placeholder="connState === 'ready' ? '输入命令 (Enter 执行, ↑/↓ 历史)' : '等待终端连接...'"
        autocomplete="off"
        spellcheck="false"
        @keydown="handleInputKeydown"
      />
      <button
        v-if="isRunning"
        type="button"
        class="term-action-btn stop"
        title="中断当前运行命令 (Ctrl+C)"
        @click="cancelRunning"
      >
        停止
      </button>
      <button
        v-else
        type="button"
        class="term-action-btn run"
        :disabled="connState !== 'ready' || !commandInput.trim()"
        @click="sendExec()"
      >
        运行
      </button>
    </div>
  </aside>
</template>

<style scoped>
.term-panel {
  position: relative;
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
  min-width: 0;
  border: 1px solid var(--pc-border);
  border-radius: 10px;
  background: var(--pc-surface);
  overflow: hidden;
}

.term-head {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 10px;
  border-bottom: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
}

.term-head-left {
  display: flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
}

.term-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  flex-shrink: 0;
  background: var(--pc-muted);
}
.term-dot.ready {
  background: var(--pc-green);
}
.term-dot.connecting,
.term-dot.running {
  background: var(--pc-amber);
}
.term-dot.error {
  background: var(--pc-red);
}

.term-title {
  font-size: 12px;
  font-weight: 600;
  color: var(--pc-text);
  max-width: 140px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.pane-tabs {
  display: inline-flex;
  align-items: center;
  padding: 2px;
  border-radius: 6px;
  border: 1px solid var(--pc-border);
  background: var(--pc-bg);
  gap: 2px;
  flex-shrink: 0;
}
.pane-tab {
  height: 20px;
  padding: 0 8px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: var(--pc-muted);
  font-size: 11px;
  font-weight: 600;
  cursor: pointer;
}
.pane-tab.active {
  background: var(--pc-surface);
  color: var(--pc-text);
}

.term-host {
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
}

.truncate {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.term-head-actions {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

.term-state-badge {
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
  margin-right: 4px;
}

.term-icon-btn {
  height: 22px;
  padding: 0 7px;
  border-radius: 5px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  color: var(--pc-muted);
  font-size: var(--pc-fs-meta);
  cursor: pointer;
}
.term-icon-btn:hover {
  color: var(--pc-text);
  border-color: var(--pc-border-strong);
  background: var(--pc-hover);
}
.term-icon-btn.active {
  color: var(--pc-green);
  border-color: rgba(52, 211, 153, 0.35);
}

.term-notice-bar {
  flex-shrink: 0;
  padding: 4px 10px;
  font-size: 12px;
  color: var(--pc-amber);
  background: rgba(245, 158, 11, 0.12);
  border-bottom: 1px solid rgba(245, 158, 11, 0.25);
}

.term-presets {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 6px 10px;
  border-bottom: 1px solid var(--pc-border);
  overflow-x: auto;
}

.preset-chip {
  flex-shrink: 0;
  height: 22px;
  padding: 0 8px;
  border-radius: 999px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  color: var(--pc-muted);
  font-size: var(--pc-fs-meta);
  cursor: pointer;
  transition: color 0.15s ease, border-color 0.15s ease, background 0.15s ease;
}
.preset-chip:hover {
  color: var(--pc-text);
  border-color: var(--pc-border-strong);
  background: var(--pc-hover);
}

.term-banner-err {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 10px;
  background: rgba(248, 113, 113, 0.12);
  border-bottom: 1px solid rgba(248, 113, 113, 0.3);
  color: var(--pc-red);
  font-size: 12px;
}

.term-retry-btn {
  flex-shrink: 0;
  height: 22px;
  padding: 0 8px;
  border-radius: 5px;
  border: 1px solid rgba(248, 113, 113, 0.45);
  background: transparent;
  color: var(--pc-red);
  font-size: var(--pc-fs-meta);
  cursor: pointer;
}

.term-output {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 10px 12px;
  background: #090b10;
  color: #e4e7ec;
  font-size: 12px;
  line-height: 1.5;
}

.term-empty {
  color: #8e94a0;
  font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, 'PingFang SC', 'Microsoft YaHei', sans-serif;
  font-size: 12px;
  line-height: 1.6;
}
.term-empty-sub {
  margin-top: 4px;
  font-size: var(--pc-fs-meta);
  opacity: 0.85;
}

.term-entry {
  margin-bottom: 12px;
  padding-bottom: 8px;
  border-bottom: 1px dashed rgba(255, 255, 255, 0.08);
}
.term-entry:last-child {
  margin-bottom: 0;
  border-bottom: none;
}

.term-cmd-row {
  display: flex;
  align-items: baseline;
  gap: 6px;
  margin-bottom: 4px;
  color: #f4f4f5;
  font-weight: 600;
  word-break: break-all;
}
.term-prompt-sign {
  color: #34d399;
  flex-shrink: 0;
}
.term-cmd-text {
  flex: 1;
}
.term-cmd-cwd {
  font-size: var(--pc-fs-meta);
  font-weight: 400;
  color: #717887;
  flex-shrink: 0;
}

.term-line {
  white-space: pre-wrap;
  word-break: break-word;
}
.term-line.stdout {
  color: #e4e7ec;
}
.term-line.stderr {
  color: #fca5a5;
}
.term-line.meta {
  color: #fbbf24;
}

.term-entry-foot {
  margin-top: 4px;
}
.foot-tag {
  display: inline-block;
  font-size: var(--pc-fs-meta);
  padding: 1px 6px;
  border-radius: 4px;
  background: rgba(255, 255, 255, 0.06);
  color: #9ca3af;
}
.foot-tag.ok {
  color: #34d399;
  background: rgba(52, 211, 153, 0.12);
}
.foot-tag.warn,
.foot-tag.running {
  color: #fbbf24;
  background: rgba(245, 158, 11, 0.14);
}
.foot-tag.err {
  color: #f87171;
  background: rgba(248, 113, 113, 0.14);
}

.scroll-bottom-pill {
  position: absolute;
  right: 14px;
  bottom: 52px;
  height: 24px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid rgba(255, 255, 255, 0.2);
  background: rgba(19, 22, 28, 0.92);
  color: #f4f4f5;
  font-size: var(--pc-fs-meta);
  cursor: pointer;
}

.term-input-bar {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 8px 10px;
  border-top: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
}

.term-cwd-prompt {
  max-width: 130px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: var(--pc-fs-meta);
  color: var(--pc-green);
  flex-shrink: 0;
}

.term-input {
  flex: 1;
  min-width: 0;
  height: 28px;
  padding: 0 8px;
  border-radius: 6px;
  border: 1px solid var(--pc-border);
  background: var(--pc-bg);
  color: var(--pc-text);
  font-size: 12px;
  outline: none;
}
.term-input:focus {
  border-color: var(--pc-border-strong);
}

.term-action-btn {
  flex-shrink: 0;
  height: 28px;
  padding: 0 11px;
  border-radius: 6px;
  border: none;
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
}
.term-action-btn.run {
  background: var(--pc-accent);
  color: var(--pc-accent-fg);
}
.term-action-btn.run:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}
.term-action-btn.stop {
  background: rgba(248, 113, 113, 0.18);
  border: 1px solid rgba(248, 113, 113, 0.45);
  color: var(--pc-red);
}
</style>
