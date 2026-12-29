<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { FitAddon } from '@xterm/addon-fit'
import { Terminal, type ITheme } from '@xterm/xterm'
import '@xterm/xterm/css/xterm.css'
import { terminalWsUrl } from '../api/client'
import { useConsoleStore } from '../stores/console'
import type { DeviceView, HostKeyChallenge, TerminalPreset, TerminalServerEvent } from '../types'

const PRESETS: TerminalPreset[] = [
  { label: '服务状态', command: 'systemctl status klipper moonraker --no-pager' },
  { label: '系统日志', command: 'journalctl -n 50 --no-pager' },
  { label: '磁盘空间', command: 'df -h' },
  { label: '进程占用', command: 'ps aux --sort=-%cpu | head -n 20' },
  { label: '网络接口', command: 'ip -br a' },
]

function getTermTheme(mode: 'dark' | 'light'): ITheme {
  if (mode === 'light') {
    return {
      background: '#f8fafc',
      foreground: '#111827',
      cursor: '#10b981',
      cursorAccent: '#f8fafc',
      selectionBackground: 'rgba(37, 99, 235, 0.22)',
      black: '#1f2937',
      red: '#dc2626',
      green: '#059669',
      yellow: '#d97706',
      blue: '#2563eb',
      magenta: '#9333ea',
      cyan: '#0891b2',
      white: '#4b5563',
      brightBlack: '#6b7280',
      brightRed: '#ef4444',
      brightGreen: '#10b981',
      brightYellow: '#f59e0b',
      brightBlue: '#3b82f6',
      brightMagenta: '#a855f7',
      brightCyan: '#06b6d4',
      brightWhite: '#111827',
    }
  }
  return {
    background: '#090b10',
    foreground: '#e4e7ec',
    cursor: '#34d399',
    cursorAccent: '#090b10',
    selectionBackground: 'rgba(59, 130, 246, 0.35)',
    black: '#1e2430',
    red: '#f87171',
    green: '#34d399',
    yellow: '#fbbf24',
    blue: '#60a5fa',
    magenta: '#c084fc',
    cyan: '#22d3ee',
    white: '#e4e7ec',
    brightBlack: '#64748b',
    brightRed: '#fca5a5',
    brightGreen: '#6ee7b7',
    brightYellow: '#fde68a',
    brightBlue: '#93c5fd',
    brightMagenta: '#d8b4fe',
    brightCyan: '#67e8f9',
    brightWhite: '#f8fafc',
  }
}

const props = defineProps<{
  devView: DeviceView
  sessionId: string
  showModeTabs?: boolean
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'switch-mode', mode: 'gcode' | 'camera'): void
}>()

const store = useConsoleStore()

const connState = ref<'connecting' | 'ready' | 'error' | 'closed'>('connecting')
const connError = ref('')
const remoteUser = ref('')
const remoteHost = ref('')
const termHostRef = ref<HTMLElement | null>(null)

let term: Terminal | null = null
let fitAddon: FitAddon | null = null
let resizeObserver: ResizeObserver | null = null
let rafFitId: number | null = null
let ws: WebSocket | null = null
let closedByUser = false
let lastCols = 0
let lastRows = 0

const statusLabel = computed(() => {
  if (connState.value === 'connecting') return '连接中'
  if (connState.value === 'error') return '连接异常'
  if (connState.value === 'closed') return '已断开'
  return '已连接'
})

function sendClientMessage(payload: Record<string, unknown>): boolean {
  if (!ws || ws.readyState !== WebSocket.OPEN) return false
  try {
    ws.send(JSON.stringify(payload))
    return true
  } catch {
    return false
  }
}

function sendInput(data: string) {
  if (!data || connState.value !== 'ready') return
  sendClientMessage({ type: 'input', data })
}

function syncTerminalSize(force = false) {
  if (!term || !fitAddon) return
  try {
    fitAddon.fit()
  } catch {
    return
  }
  const cols = term.cols || 80
  const rows = term.rows || 24
  if (!force && cols === lastCols && rows === lastRows) return
  lastCols = cols
  lastRows = rows
  if (connState.value === 'ready') {
    sendClientMessage({ type: 'resize', cols, rows })
  }
}

function scheduleFit() {
  if (rafFitId !== null) {
    cancelAnimationFrame(rafFitId)
  }
  if (typeof requestAnimationFrame === 'function') {
    rafFitId = requestAnimationFrame(() => {
      rafFitId = null
      syncTerminalSize()
    })
  } else {
    syncTerminalSize()
  }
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
}

function connectSocket() {
  disconnectSocket()
  closedByUser = false
  connState.value = 'connecting'
  connError.value = ''

  try {
    fitAddon?.fit()
  } catch {
    // Ignore fit before layout settles.
  }
  const initCols = term?.cols && term.cols > 0 ? term.cols : 80
  const initRows = term?.rows && term.rows > 0 ? term.rows : 24
  lastCols = initCols
  lastRows = initRows

  const socket = new WebSocket(terminalWsUrl(props.devView.device.id, props.sessionId, initCols, initRows))
  socket.binaryType = 'arraybuffer'
  ws = socket

  socket.onmessage = (ev) => {
    if (ws !== socket) return

    if (ev.data instanceof ArrayBuffer) {
      term?.write(new Uint8Array(ev.data))
      return
    }
    if (typeof Blob !== 'undefined' && ev.data instanceof Blob) {
      ev.data.arrayBuffer().then((buf) => {
        if (ws === socket) {
          term?.write(new Uint8Array(buf))
        }
      })
      return
    }
    if (typeof ev.data !== 'string') return

    let msg: TerminalServerEvent
    try {
      msg = JSON.parse(ev.data)
    } catch {
      return
    }

    switch (msg.type) {
      case 'ready': {
        connState.value = 'ready'
        connError.value = ''
        remoteUser.value = msg.ssh_user || props.devView.device.ssh_user
        remoteHost.value = msg.host || props.devView.device.host
        syncTerminalSize(true)
        nextTick(() => term?.focus())
        break
      }

      case 'exit': {
        const code = msg.exit_code ?? 0
        connState.value = 'closed'
        const suffix = msg.message ? ` · ${msg.message}` : ''
        term?.write(`\r\n\x1b[90m[会话已结束，exit ${code}${suffix} — 点击“重连”开启新会话]\x1b[0m\r\n`)
        break
      }

      case 'error': {
        const text = msg.message || '终端连接或运行出错'
        if (connState.value === 'connecting') {
          connState.value = 'error'
          connError.value = text
          handleHostKeyDetails(msg.code, msg.details)
        } else {
          term?.write(`\r\n\x1b[31m[错误] ${text}\x1b[0m\r\n`)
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
    if (!closedByUser && connState.value !== 'error' && connState.value !== 'closed') {
      connState.value = 'closed'
      term?.write('\r\n\x1b[90m[终端连接已断开 — 点击“重连”恢复会话]\x1b[0m\r\n')
    }
  }
}

function handlePresetClick(preset: TerminalPreset, ev: MouseEvent) {
  if (connState.value !== 'ready') return
  const payload = ev.shiftKey ? preset.command : `${preset.command}\r`
  sendInput(payload)
  term?.focus()
}

function clearOutput() {
  term?.clear()
  term?.focus()
}

function initTerminal() {
  if (!termHostRef.value) return

  const instance = new Terminal({
    cursorBlink: true,
    fontSize: 13,
    lineHeight: 1.35,
    fontFamily: "ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, 'Liberation Mono', monospace",
    scrollback: 5000,
    convertEol: false,
    theme: getTermTheme(store.theme),
  })
  const addon = new FitAddon()
  instance.loadAddon(addon)
  instance.open(termHostRef.value)

  instance.attachCustomKeyEventHandler((ev: KeyboardEvent) => {
    if (ev.type !== 'keydown') return true
    const key = ev.key.toLowerCase()
    if (ev.ctrlKey && !ev.altKey && !ev.metaKey) {
      if (key === 'c' && !ev.shiftKey) {
        if (instance.hasSelection()) {
          const text = instance.getSelection()
          if (text && typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
            void navigator.clipboard.writeText(text).catch(() => {})
          }
          instance.clearSelection()
          return false
        }
        return true
      }
      if (key === 'c' && ev.shiftKey) {
        const text = instance.getSelection()
        if (text && typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
          void navigator.clipboard.writeText(text).catch(() => {})
        }
        return false
      }
      if (key === 'v' && ev.shiftKey) {
        if (typeof navigator !== 'undefined' && navigator.clipboard?.readText) {
          void navigator.clipboard.readText().then((txt) => {
            if (txt) sendInput(txt)
          }).catch(() => {})
        }
        return false
      }
    }
    return true
  })

  instance.onData((data: string) => {
    sendInput(data)
  })

  term = instance
  fitAddon = addon

  if (typeof ResizeObserver !== 'undefined') {
    resizeObserver = new ResizeObserver(() => {
      scheduleFit()
    })
    resizeObserver.observe(termHostRef.value)
  }
}

watch(
  () => store.theme,
  (mode) => {
    if (term) {
      term.options.theme = getTermTheme(mode)
    }
  },
)

watch(
  () => props.devView.device.id,
  () => {
    remoteUser.value = ''
    remoteHost.value = ''
    connError.value = ''
    term?.reset()
    connectSocket()
  },
)

onMounted(() => {
  initTerminal()
  connectSocket()
})

onBeforeUnmount(() => {
  if (rafFitId !== null) {
    cancelAnimationFrame(rafFitId)
    rafFitId = null
  }
  resizeObserver?.disconnect()
  resizeObserver = null
  disconnectSocket()
  term?.dispose()
  term = null
  fitAddon = null
})
</script>

<template>
  <aside class="term-panel" aria-label="命令行调试面板">
    <div class="term-head">
      <div class="term-head-left">
        <span class="term-dot" :class="[connState]" />
        <div v-if="showModeTabs" class="pane-tabs" role="tablist" aria-label="右侧调试面板切换">
          <button type="button" role="tab" aria-selected="false" class="pane-tab" @click="emit('switch-mode', 'gcode')">
            G-code
          </button>
          <button type="button" role="tab" aria-selected="true" class="pane-tab active">SSH 终端</button>
          <button type="button" role="tab" aria-selected="false" class="pane-tab" @click="emit('switch-mode', 'camera')">
            摄像头
          </button>
        </div>
        <span v-else class="term-title">SSH 终端</span>
        <span class="term-host mono truncate">
          {{ remoteUser || devView.device.ssh_user }}@{{ remoteHost || devView.device.host }}
        </span>
      </div>
      <div class="term-head-actions">
        <span class="pc-status-pill compact" :class="connState === 'ready' ? 'green' : connState === 'connecting' ? 'amber' : connState === 'error' ? 'red' : ''">
          {{ statusLabel }}
        </span>
        <button type="button" class="pc-btn pc-btn-xs pc-btn-ghost" title="清屏" @click="clearOutput">清屏</button>
        <button type="button" class="pc-btn pc-btn-xs pc-btn-ghost" title="重新连接 SSH 终端" @click="connectSocket">重连</button>
        <button type="button" class="pc-btn pc-btn-xs pc-btn-ghost pc-btn-icon" aria-label="收起面板" title="收起面板" @click="emit('close')">✕</button>
      </div>
    </div>

    <div class="term-presets">
      <button
        v-for="preset in PRESETS"
        :key="preset.label"
        type="button"
        class="pc-btn pc-btn-xs pc-btn-secondary preset-chip"
        :disabled="connState !== 'ready'"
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

    <div class="term-stage" :class="store.theme" @click="term?.focus()">
      <div ref="termHostRef" class="xterm-host" />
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
  height: 38px;
  padding: 0 10px;
  border-bottom: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
}

.term-head-left {
  container-type: inline-size;
  flex: 1 1 180px;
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
.term-dot.connecting {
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
  font-size: var(--pc-fs-meta);
  font-weight: 600;
  cursor: pointer;
}
.pane-tab.active {
  background: var(--pc-surface);
  color: var(--pc-text);
}

@container (max-width: 225px) {
  .term-host {
    display: none;
  }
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
  margin-left: auto;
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

:is(.term-presets) {
  scrollbar-width: thin;
  scrollbar-color: rgba(132, 144, 163, 0.5) transparent;
}

.term-presets {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 6px 10px;
  border-bottom: 1px solid var(--pc-border);
  flex-wrap: wrap;
  max-height: 91px;
  overflow: hidden auto;
}

.preset-chip {
  max-width: 100%;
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
.preset-chip:hover:not(:disabled) {
  color: var(--pc-text);
  border-color: var(--pc-border-strong);
  background: var(--pc-hover);
}
.preset-chip:disabled {
  opacity: 0.45;
  cursor: not-allowed;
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

.term-stage {
  flex: 1;
  min-height: 0;
  min-width: 0;
  padding: 8px 10px;
  background: #090b10;
  overflow: hidden;
  display: flex;
}
.term-stage.light {
  background: #f8fafc;
}

.xterm-host {
  flex: 1;
  width: 100%;
  height: 100%;
  min-height: 0;
  min-width: 0;
}

.xterm-host :deep(.xterm) {
  height: 100%;
}

.xterm-host :deep(.xterm-viewport) {
  background-color: transparent;
  scrollbar-width: thin;
  scrollbar-color: rgba(132, 144, 163, 0.5) transparent;
}

.xterm-host :deep(.scrollbar.vertical > .slider) {
  border-inline: 3px solid transparent;
  background-clip: padding-box;
  border-radius: 8px;
}
</style>
