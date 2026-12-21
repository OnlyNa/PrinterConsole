<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { NDropdown, NPopover, NSelect, NSlider, useMessage } from 'naive-ui'
import type { DropdownOption } from 'naive-ui'
import { api, downloadFileWithProgress } from '../api/client'
import DeviceGcodePanel from '../components/DeviceGcodePanel.vue'
import DeviceTerminalPanel from '../components/DeviceTerminalPanel.vue'
import H264Screen, { isWebCodecsH264Supported } from '../components/H264Screen.vue'
import VncScreen from '../components/VncScreen.vue'
import { useConsoleStore } from '../stores/console'
import { formatPrintJobSummary } from '../utils/statusMeta'
import type { ReconnectMeta } from '../types'

const store = useConsoleStore()
const message = useMessage()

const containerRef = ref<HTMLElement | null>(null)
const vncRef = ref<InstanceType<typeof VncScreen> | null>(null)
const h264Ref = ref<InstanceType<typeof H264Screen> | null>(null)
const webCodecsSupported = isWebCodecsH264Supported()
const savedStreamMode = localStorage.getItem('pc-stream-mode')
const streamMode = ref<'h264' | 'vnc'>(
  savedStreamMode === 'vnc' || !webCodecsSupported ? 'vnc' : 'h264',
)
const h264UnavailableIds = ref<Record<string, boolean>>({})
const liveFps = ref(0)

watch(streamMode, (m) => {
  localStorage.setItem('pc-stream-mode', m)
})

const useH264 = computed(() => {
  const id = devView.value?.device.id
  if (!id || !webCodecsSupported) return false
  return streamMode.value === 'h264' && !h264UnavailableIds.value[id]
})

const h264StreamParams = computed(() => {
  if (qualityLevel.value <= 2) return { fps: 24, bps: 1_200_000 }
  if (qualityLevel.value <= 5) return { fps: 30, bps: 2_200_000 }
  return { fps: 30, bps: 4_000_000 }
})

function activeScreenRef() {
  return useH264.value ? h264Ref.value : vncRef.value
}

function toggleStreamMode() {
  if (!webCodecsSupported) {
    message.info('当前浏览器环境不支持 WebCodecs 硬解（需 localhost 或 HTTPS 环境）')
    return
  }
  const id = devView.value?.device.id
  if (streamMode.value === 'vnc') {
    if (id) delete h264UnavailableIds.value[id]
    streamMode.value = 'h264'
  } else {
    streamMode.value = 'vnc'
  }
  liveFps.value = 0
}

function handleH264Fallback(_reason: string) {
  const id = devView.value?.device.id
  if (!id) return
  h264UnavailableIds.value = { ...h264UnavailableIds.value, [id]: true }
  liveFps.value = 0
  message.info('当前设备不支持硬编 H.264，已自动切换为 VNC 通道')
}
function loadVncLevel(key: string, fallback: number): number {
  const raw = localStorage.getItem(key)
  if (raw === null) return fallback
  const n = Number(raw)
  if (!Number.isInteger(n) || n < 0 || n > 9) return fallback
  return n
}

const VNC_QUALITY_PRESETS = [
  { label: '极速', quality: 2, compression: 6 },
  { label: '均衡', quality: 4, compression: 4 },
  { label: '高清', quality: 7, compression: 2 },
] as const

const scaleViewport = ref(true)
const qualityLevel = ref(loadVncLevel('pc-vnc-quality', 4))
const compressionLevel = ref(loadVncLevel('pc-vnc-compression', 4))

function applyVncPreset(quality: number, compression: number) {
  qualityLevel.value = quality
  compressionLevel.value = compression
}

watch(qualityLevel, (v) => {
  localStorage.setItem('pc-vnc-quality', String(v))
})

watch(compressionLevel, (v) => {
  localStorage.setItem('pc-vnc-compression', String(v))
})
const streamState = ref<'idle' | 'connecting' | 'connected' | 'reconnecting' | 'error'>('idle')
const streamDetail = ref('')
const reconnectMeta = ref<ReconnectMeta | null>(null)
const dims = ref<{ w: number; h: number } | null>(null)
const zoomPercent = ref<number>(100)
const acquiring = ref(false)
const showReadOnlyHint = ref(false)
let readOnlyHintTimer: number | null = null
const isFullscreen = ref(false)
const rightPaneMode = ref<'terminal' | 'gcode' | null>(null)
const savedWidth = Number(localStorage.getItem('pc-terminal-width'))
const terminalWidth = ref(savedWidth >= 320 && savedWidth <= 680 ? savedWidth : 440)
const resizingTerminal = ref(false)

function toggleRightPane(mode: 'terminal' | 'gcode') {
  rightPaneMode.value = rightPaneMode.value === mode ? null : mode
}

const devView = computed(() => store.activeControlDevice)
const printJobMeta = computed(() => formatPrintJobSummary(devView.value?.status.print_job))

const deviceSwitchOptions = computed(() =>
  store.devices.map((v) => ({
    label: v.device.name.trim() === v.device.host.trim() ? v.device.name : `${v.device.name} (${v.device.host})`,
    value: v.device.id,
  })),
)

const CONTROL_RENEW_INTERVAL_MS = 45_000
let leaseRenewTimer: number | null = null
let renewingLease = false
let intentionalRelease = false

function handleSwitchDevice(nextId: string) {
  if (!nextId || nextId === devView.value?.device.id) return
  intentionalRelease = true
  store.openDeviceControl(nextId, { requestControl: hasMyControl.value })
}

async function handleBackToList() {
  intentionalRelease = true
  await store.closeDeviceControl()
}

const opsMenuOptions = computed<DropdownOption[]>(() => {
  const active = devView.value
  const streamOn = active ? !!store.desiredStreams[active.device.id] : false
  return [
    { label: '重连画面通道', key: 'reconnect' },
    { label: '测试 SSH/VNC 连接', key: 'test' },
    { label: '重启远端画面服务', key: 'restart_vnc' },
    { label: '安装 / 修复 x11vnc 服务', key: 'install_vnc' },
    { type: 'divider', key: 'div-stream' },
    streamOn
      ? { label: '断开预览连接', key: 'disconnect' }
      : { label: '建立远程连接', key: 'connect' },
  ]
})

async function handleOpsAction(key: string) {
  const active = devView.value
  if (!active) return
  const id = active.device.id
  switch (key) {
    case 'reconnect':
      activeScreenRef()?.connectNow()
      message.info('正在重新建立画面连接')
      break
    case 'test':
      try {
        const res = await store.testDevice(id)
        if (res.ok) {
          message.success(`诊断通过 (${res.status.summary_status})`)
        } else {
          message.warning(res.error || res.status.last_error || '远端不可达')
        }
      } catch (err: any) {
        message.error(err?.message || '诊断失败')
      }
      break
    case 'restart_vnc':
      try {
        const res = await api.restartVnc(id)
        store.applyStatus(res.status)
        activeScreenRef()?.connectNow()
        message.success('已重启远端画面服务并重连')
      } catch (err: any) {
        message.error(err?.message || '重启远端画面服务失败')
      }
      break
    case 'install_vnc':
      try {
        await store.startInstallVnc(id, '')
        message.info('已启动远端 VNC 安装与修复任务')
      } catch (err: any) {
        message.error(err?.message || '启动 VNC 安装失败（请检查凭据或 sudo 密码）')
      }
      break
    case 'connect':
      await store.connectStream(id).catch((err: any) => message.error(err?.message || '连接失败'))
      break
    case 'disconnect':
      await store.disconnectDevices([id], { persistManualDisconnect: false }).catch(() => {})
      message.info('已断开本窗画面流')
      break
  }
}

const returnLabel = computed(() => {
  switch (store.controlReturnContext?.fromNav) {
    case 'devices':
      return '返回设备与日志'
    case 'audit':
      return '返回操作日志'
    case 'settings':
      return '返回系统设置'
    default:
      return '返回设备总览'
  }
})

const hasMyControl = computed(() => store.isMyControl(devView.value?.status))

const isAIControlling = computed(() => devView.value?.status.control_mode === 'AI_CONTROL')
const isOtherWebControlling = computed(
  () => devView.value?.status.control_mode === 'WEB_CONTROL' && !hasMyControl.value,
)

async function maybeAcquireRequestedControl() {
  if (!store.controlAutoAcquire || !devView.value || acquiring.value) return
  store.controlAutoAcquire = false
  if (hasMyControl.value || isAIControlling.value || isOtherWebControlling.value) return
  acquiring.value = true
  try {
    await store.acquireControl(devView.value.device.id, false)
  } catch {
    // Conflict (occupied by AI or another tab) surfaces via status badge + takeover button.
  } finally {
    acquiring.value = false
  }
}

async function handleRequestControl() {
  if (!devView.value || acquiring.value) return
  acquiring.value = true
  try {
    await store.acquireControl(devView.value.device.id, false)
    if (hasMyControl.value) {
      showReadOnlyHint.value = false
      message.success('已获取屏幕控制权')
    } else {
      message.warning('未能确认控制租约，仍保持只读观察')
    }
  } catch (err: any) {
    message.error(`申请控制失败（保持只读）：${err?.message || '未知错误'}`)
  } finally {
    acquiring.value = false
  }
}

function stopLeaseHeartbeat() {
  if (leaseRenewTimer !== null) {
    window.clearInterval(leaseRenewTimer)
    leaseRenewTimer = null
  }
}

async function triggerLeaseRenew() {
  const id = devView.value?.device.id
  if (!id || !hasMyControl.value || renewingLease) return
  renewingLease = true
  try {
    await store.renewControl(id)
  } catch {
    // Store clears local lease on 403/lease_invalid; transient errors will retry next tick.
  } finally {
    renewingLease = false
  }
}

function startLeaseHeartbeat() {
  stopLeaseHeartbeat()
  leaseRenewTimer = window.setInterval(() => {
    void triggerLeaseRenew()
  }, CONTROL_RENEW_INTERVAL_MS)
}

function handleVisibilityChange() {
  if (!document.hidden && hasMyControl.value && devView.value) {
    void triggerLeaseRenew()
  }
}

async function handleReleaseControl() {
  if (!devView.value) return
  intentionalRelease = true
  try {
    await store.releaseControl(devView.value.device.id)
    message.info('已切回只读观察模式')
  } catch (err: any) {
    message.error(err?.message || '释放控制权失败')
  } finally {
    intentionalRelease = false
  }
}

function handleStageInteractInReadOnly() {
  if (hasMyControl.value || streamState.value !== 'connected') return
  showReadOnlyHint.value = true
  if (readOnlyHintTimer !== null) {
    window.clearTimeout(readOnlyHintTimer)
  }
  readOnlyHintTimer = window.setTimeout(() => {
    showReadOnlyHint.value = false
    readOnlyHintTimer = null
  }, 4500)
}

function handleStreamState(
  s: 'idle' | 'connecting' | 'connected' | 'reconnecting' | 'error',
  d?: string,
) {
  streamState.value = s
  streamDetail.value = d || ''
  if (s === 'connected') {
    maybeAcquireRequestedControl()
  }
}

async function handleTakeover() {
  if (!devView.value) return
  acquiring.value = true
  try {
    await store.takeoverControl(devView.value.device.id)
    if (hasMyControl.value) {
      message.success('服务端已确认接管，你正在控制')
    } else {
      message.warning('未能确认当前窗口控制租约，仍保持只读观察')
    }
  } catch (err: any) {
    message.error(`人工接管失败（保留只读观察）：${err?.message || '未知错误'}`)
  } finally {
    acquiring.value = false
  }
}

async function handleStopAI() {
  if (!devView.value) return
  try {
    await store.stopAIControl(devView.value.device.id)
    message.info('已停止 AI 控制，当前为只读观察')
  } catch (err: any) {
    message.error(err?.message || '停止 AI 控制失败')
  }
}

async function handleSaveScreenshot() {
  if (!devView.value) return
  const dataUrl = activeScreenRef()?.capturePngDataUrl()
  if (dataUrl) {
    const a = document.createElement('a')
    a.href = dataUrl
    a.download = `${devView.value.device.name}-${Date.now()}.png`
    a.click()
    return
  }
  try {
    await downloadFileWithProgress(
      `/api/v1/devices/${encodeURIComponent(devView.value.device.id)}/screen/screenshot?download=1`,
      `${devView.value.device.name}.png`,
    )
    message.success('已保存屏幕截图')
  } catch (err: any) {
    message.error(err?.message || '保存截图失败')
  }
}

function toggleFullscreen() {
  if (!containerRef.value) return
  if (document.fullscreenElement) {
    document.exitFullscreen().catch(() => {})
  } else {
    containerRef.value.requestFullscreen().catch(() => {})
  }
}

function syncFullscreen() {
  isFullscreen.value = document.fullscreenElement === containerRef.value
}

function startResizeTerminal(ev: PointerEvent) {
  ev.preventDefault()
  resizingTerminal.value = true
  const startX = ev.clientX
  const startWidth = terminalWidth.value
  let pendingWidth = startWidth
  let rafId: number | null = null

  function computeWidth(clientX: number) {
    const delta = startX - clientX
    const maxAllowed = Math.min(680, Math.max(360, window.innerWidth - 360))
    return Math.max(320, Math.min(maxAllowed, startWidth + delta))
  }

  function onMove(moveEv: PointerEvent) {
    pendingWidth = computeWidth(moveEv.clientX)
    if (rafId === null) {
      rafId = window.requestAnimationFrame(() => {
        rafId = null
        terminalWidth.value = pendingWidth
      })
    }
  }

  function onUp(upEv: PointerEvent) {
    if (rafId !== null) {
      window.cancelAnimationFrame(rafId)
      rafId = null
    }
    terminalWidth.value = computeWidth(upEv.clientX)
    resizingTerminal.value = false
    localStorage.setItem('pc-terminal-width', String(terminalWidth.value))
    window.removeEventListener('pointermove', onMove)
    window.removeEventListener('pointerup', onUp)
  }

  window.addEventListener('pointermove', onMove)
  window.addEventListener('pointerup', onUp)
}

function handleBeforeUnload() {
  if (devView.value && hasMyControl.value) {
    navigator.sendBeacon(
      `/api/v1/devices/${encodeURIComponent(devView.value.device.id)}/control/release`,
      new Blob(
        [JSON.stringify({ session_id: store.tabSessionId, lease_id: store.heldLeases[devView.value.device.id] || '' })],
        { type: 'application/json' },
      ),
    )
  }
}

watch(
  () => devView.value?.device.id,
  () => {
    showReadOnlyHint.value = false
    intentionalRelease = false
    maybeAcquireRequestedControl()
  },
)

watch(
  [hasMyControl, () => devView.value?.device.id],
  ([val, id], [prevVal, prevId]) => {
    if (val && id) {
      showReadOnlyHint.value = false
      startLeaseHeartbeat()
      return
    }
    stopLeaseHeartbeat()
    if (prevVal && !val && prevId && prevId === id && !intentionalRelease) {
      if (isOtherWebControlling.value) {
        message.warning('控制权已被其他窗口接管，当前为只读观察')
      } else if (isAIControlling.value) {
        message.warning('当前设备已切换为 AI 控制，已切回只读观察')
      } else {
        message.warning('控制连接已失效，已切回只读观察模式，可点击“申请控制”重新接管')
      }
    }
  },
  { immediate: true },
)

onMounted(() => {
  window.addEventListener('beforeunload', handleBeforeUnload)
  document.addEventListener('fullscreenchange', syncFullscreen)
  document.addEventListener('visibilitychange', handleVisibilityChange)
  maybeAcquireRequestedControl()
})

onBeforeUnmount(() => {
  intentionalRelease = true
  stopLeaseHeartbeat()
  if (readOnlyHintTimer !== null) {
    window.clearTimeout(readOnlyHintTimer)
    readOnlyHintTimer = null
  }
  window.removeEventListener('beforeunload', handleBeforeUnload)
  document.removeEventListener('fullscreenchange', syncFullscreen)
  document.removeEventListener('visibilitychange', handleVisibilityChange)
  if (devView.value && hasMyControl.value) {
    store.releaseControl(devView.value.device.id).catch(() => {})
  }
})
</script>

<template>
  <div v-if="devView" ref="containerRef" class="control-view">
    <header class="control-toolbar">
      <div class="ctrl-left">
        <button type="button" class="back-pill" @click="handleBackToList">
          <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round">
            <polyline points="15 18 9 12 15 6" />
          </svg>
          <span>{{ returnLabel }}</span>
        </button>

        <div class="ctrl-identity">
          <NSelect
            size="tiny"
            :value="devView.device.id"
            :options="deviceSwitchOptions"
            class="ctrl-device-select"
            @update:value="(v: string) => handleSwitchDevice(v)"
          />
          <span v-if="devView.device.name.trim() !== devView.device.host.trim()" class="ctrl-meta mono">{{ devView.device.host }}</span>
          <span v-if="dims" class="ctrl-dims mono">
            {{ dims.w }}×{{ dims.h }} · {{ scaleViewport ? `${zoomPercent}% 适应` : '100% 原尺寸' }}
          </span>
          <span class="lease-pill muted mono" title="Moonraker 打印任务状态（独立于连屏状态）">
            {{ printJobMeta.label }}
          </span>
        </div>

        <template v-if="hasMyControl">
          <span class="lease-pill active">
            <span class="lease-dot" />
            你正在控制
          </span>
          <button type="button" class="dock-btn-inline" @click="handleReleaseControl">切回只读</button>
        </template>
        <span v-else-if="acquiring" class="lease-pill pending">
          <span class="lease-dot" />
          正在申请控制...
        </span>
        <template v-else-if="isAIControlling">
          <span class="lease-pill warn">
            <span class="lease-dot" />
            AI 控制中 ({{ devView.status.control_lease?.client_id }})
          </span>
          <button type="button" class="dock-btn-inline" @click="handleStopAI">停止 AI 控制</button>
          <button type="button" class="takeover-pill" @click="handleTakeover">人工接管</button>
        </template>
        <template v-else-if="isOtherWebControlling">
          <span class="lease-pill info">
            <span class="lease-dot" />
            其他窗口控制中
          </span>
          <button type="button" class="takeover-pill" @click="handleTakeover">人工接管</button>
        </template>
        <template v-else>
          <span class="lease-pill muted">
            <span class="lease-dot" />
            只读观察
          </span>
          <button type="button" class="enable-ctrl-pill" @click="handleRequestControl">申请控制</button>
        </template>
      </div>

      <div class="ctrl-right">
        <div class="ctrl-dock">
          <button
            type="button"
            class="dock-item"
            :class="{ 'is-active': scaleViewport }"
            @click="scaleViewport = !scaleViewport"
          >
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <path d="M15 3h6v6M9 21H3v-6M21 3l-7 7M3 21l7-7" />
            </svg>
            <span>{{ scaleViewport ? '适应窗口' : '1:1 原尺寸' }}</span>
          </button>

          <span class="dock-sep" />

          <button
            type="button"
            class="dock-item"
            :class="{ 'is-active': rightPaneMode === 'gcode' }"
            @click="toggleRightPane('gcode')"
          >
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <path d="M12 2L2 7l10 5 10-5-10-5z" />
              <path d="M2 17l10 5 10-5" />
              <path d="M2 12l10 5 10-5" />
            </svg>
            <span>G-code</span>
          </button>

          <span class="dock-sep" />

          <button
            type="button"
            class="dock-item"
            :class="{ 'is-active': rightPaneMode === 'terminal' }"
            @click="toggleRightPane('terminal')"
          >
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <polyline points="4 17 10 11 4 5" />
              <line x1="12" y1="19" x2="20" y2="19" />
            </svg>
            <span>命令行</span>
          </button>

          <span class="dock-sep" />

          <button type="button" class="dock-item" @click="store.logDrawerDeviceId = devView.device.id">
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" />
              <polyline points="14 2 14 8 20 8" />
              <line x1="16" y1="13" x2="8" y2="13" />
              <line x1="16" y1="17" x2="8" y2="17" />
            </svg>
            <span>日志</span>
          </button>

          <span class="dock-sep" />

          <button type="button" class="dock-item" @click="handleSaveScreenshot">
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <path d="M23 19a2 2 0 0 1-2 2H3a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h4l2-3h6l2 3h4a2 2 0 0 1 2 2z" />
              <circle cx="12" cy="13" r="4" />
            </svg>
            <span>截图</span>
          </button>
        </div>

        <div class="ctrl-dock">
          <NPopover trigger="click" placement="bottom">
            <template #trigger>
              <button type="button" class="dock-item" title="传输通道与画质设置">
                <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                  <line x1="4" y1="21" x2="4" y2="14" />
                  <line x1="4" y1="10" x2="4" y2="3" />
                  <line x1="12" y1="21" x2="12" y2="12" />
                  <line x1="12" y1="8" x2="12" y2="3" />
                  <line x1="20" y1="21" x2="20" y2="16" />
                  <line x1="20" y1="12" x2="20" y2="3" />
                  <line x1="1" y1="14" x2="7" y2="14" />
                  <line x1="9" y1="8" x2="15" y2="8" />
                  <line x1="17" y1="16" x2="23" y2="16" />
                </svg>
                <span>{{ useH264 ? (liveFps > 0 ? `H.264 ${liveFps}fps` : 'H.264') : `VNC · 画质 ${qualityLevel}` }}</span>
              </button>
            </template>
            <div style="width: 240px; padding: 6px 4px">
              <div style="display: flex; align-items: center; justify-content: space-between; margin-bottom: 10px">
                <span style="font-size: 12px; color: var(--pc-muted)">画面传输通道</span>
                <button
                  type="button"
                  class="quality-preset-btn"
                  :class="{ active: useH264 }"
                  style="padding: 0 10px"
                  :title="
                    webCodecsSupported
                      ? useH264
                        ? '当前为 SSH 硬编 H.264 + WebCodecs 硬解模式，点击切换回 VNC'
                        : '当前为 VNC 模式，点击尝试切换为 H.264 硬编极速流'
                      : '当前浏览器环境不支持 WebCodecs（需 localhost 或 HTTPS），仅支持 VNC'
                  "
                  @click="toggleStreamMode"
                >
                  {{ useH264 ? '切回 VNC' : '切至 H.264' }}
                </button>
              </div>
              <div class="quality-presets">
                <button
                  v-for="p in VNC_QUALITY_PRESETS"
                  :key="p.label"
                  type="button"
                  class="quality-preset-btn"
                  :class="{ active: qualityLevel === p.quality && compressionLevel === p.compression }"
                  @click="applyVncPreset(p.quality, p.compression)"
                >
                  {{ p.label }}
                </button>
              </div>
              <div style="font-size: 12px; margin-bottom: 4px">画质等级 (0-9): {{ qualityLevel }}</div>
              <NSlider v-model:value="qualityLevel" :min="0" :max="9" :step="1" />
              <div style="font-size: 12px; margin: 10px 0 4px">压缩等级 (0-9): {{ compressionLevel }}</div>
              <NSlider v-model:value="compressionLevel" :min="0" :max="9" :step="1" />
            </div>
          </NPopover>

          <span class="dock-sep" />

          <button type="button" class="dock-item" :class="{ 'is-active': isFullscreen }" @click="toggleFullscreen">
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <polyline points="15 3 21 3 21 9" />
              <polyline points="9 21 3 21 3 15" />
              <line x1="21" y1="3" x2="14" y2="10" />
              <line x1="3" y1="21" x2="10" y2="14" />
            </svg>
            <span>{{ isFullscreen ? '退出' : '全屏' }}</span>
          </button>

          <span class="dock-sep" />

          <NDropdown trigger="click" :options="opsMenuOptions" @select="(k) => handleOpsAction(String(k))">
            <button type="button" class="dock-item ops-trigger">
              <span>运维 ▾</span>
            </button>
          </NDropdown>
        </div>
      </div>
    </header>

    <div class="control-body" :class="{ 'is-resizing': resizingTerminal }">
      <div class="control-stage" @pointerdown="handleStageInteractInReadOnly">
        <H264Screen
          v-if="useH264"
          :key="`h264-${devView.device.id}`"
          ref="h264Ref"
          :device-id="devView.device.id"
          :session-id="store.tabSessionId"
          :active="true"
          :view-only="!hasMyControl"
          :scale-viewport="scaleViewport"
          :fps="h264StreamParams.fps"
          :bps="h264StreamParams.bps"
          @state="handleStreamState"
          @dimensions="(w, h) => (dims = { w, h })"
          @zoom-change="(pct) => (zoomPercent = pct)"
          @reconnect-meta="(m) => (reconnectMeta = m)"
          @stats="(s) => (liveFps = s.fps)"
          @fallback="handleH264Fallback"
        />
        <VncScreen
          v-else
          :key="`vnc-${devView.device.id}`"
          ref="vncRef"
          :device-id="devView.device.id"
          :session-id="store.tabSessionId"
          :active="true"
          :view-only="!hasMyControl"
          :scale-viewport="scaleViewport"
          :quality-level="qualityLevel"
          :compression-level="compressionLevel"
          @state="handleStreamState"
          @dimensions="(w, h) => (dims = { w, h })"
          @zoom-change="(pct) => (zoomPercent = pct)"
          @reconnect-meta="(m) => (reconnectMeta = m)"
        />
        <div v-if="showReadOnlyHint && !hasMyControl && streamState === 'connected'" class="stage-banner">
          <span>当前为只读观看模式，点击“申请控制”后即可操控屏幕</span>
          <button
            v-if="!isAIControlling && !isOtherWebControlling"
            type="button"
            class="banner-action-btn"
            @click.stop="handleRequestControl"
          >
            申请控制
          </button>
          <button v-else type="button" class="banner-action-btn" @click.stop="handleTakeover">人工接管</button>
          <button type="button" class="banner-action-btn" @click.stop="showReadOnlyHint = false">知道了</button>
        </div>
        <div v-if="streamState !== 'connected'" class="stage-banner">
          <span>
            {{
              streamState === 'connecting'
                ? useH264
                  ? '正在建立硬编 H.264 画面通道...'
                  : '正在建立 SSH VNC 画面通道...'
                : reconnectMeta
                  ? `${reconnectMeta.reason || '连接中断'} · 已等待 ${reconnectMeta.elapsedSec}s${reconnectMeta.paused ? '（已停止重试）' : ` · ${reconnectMeta.nextRetryInSec}s 后重连`}`
                  : streamDetail || streamState
            }}
          </span>
          <button
            v-if="streamState === 'reconnecting' || streamState === 'error'"
            type="button"
            class="banner-action-btn"
            @click="activeScreenRef()?.connectNow()"
          >
            立即重连
          </button>
          <button
            v-if="streamState === 'reconnecting' && reconnectMeta && !reconnectMeta.paused"
            type="button"
            class="banner-action-btn"
            @click="activeScreenRef()?.stopRetry()"
          >
            停止重试
          </button>
        </div>
      </div>

      <template v-if="rightPaneMode">
        <div
          class="split-handle"
          role="separator"
          aria-orientation="vertical"
          title="拖拽调整右侧面板宽度"
          @pointerdown="startResizeTerminal"
        />
        <div class="terminal-pane" :style="{ '--term-width': `${terminalWidth}px` }">
          <DeviceGcodePanel
            v-if="rightPaneMode === 'gcode'"
            :key="`gcode-${devView.device.id}`"
            :dev-view="devView"
            @close="rightPaneMode = null"
            @switch-mode="(m) => (rightPaneMode = m)"
          />
          <DeviceTerminalPanel
            v-else
            :key="`term-${devView.device.id}`"
            :dev-view="devView"
            :session-id="store.tabSessionId"
            :show-mode-tabs="true"
            @close="rightPaneMode = null"
            @switch-mode="(m) => (rightPaneMode = m)"
          />
        </div>
      </template>
    </div>
  </div>
</template>

<style scoped>
.control-view {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
  overflow: hidden;
  gap: 10px;
  background: var(--pc-bg);
}

.control-toolbar {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  flex-wrap: wrap;
  padding: 8px 12px;
  border: 1px solid var(--pc-border);
  border-radius: 10px;
  background: var(--pc-surface);
}

.ctrl-left,
.ctrl-right {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.back-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 28px;
  padding: 0 10px;
  border-radius: 7px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  color: var(--pc-text);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: background 0.15s ease, border-color 0.15s ease;
}
.back-pill:hover {
  background: var(--pc-hover);
  border-color: var(--pc-border-strong);
}

.ctrl-identity {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 0 2px;
  min-width: 0;
}
.ctrl-device-select {
  width: 210px;
  max-width: 34vw;
}
.ctrl-meta,
.ctrl-dims {
  font-size: 12px;
  color: var(--pc-muted);
  white-space: nowrap;
}

.lease-pill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 24px;
  padding: 0 10px;
  border-radius: 999px;
  font-size: var(--pc-fs-meta);
  font-weight: 500;
  border: 1px solid var(--pc-border);
}
.lease-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: currentColor;
}
.lease-pill.active {
  background: rgba(16, 185, 129, 0.12);
  border-color: rgba(16, 185, 129, 0.3);
  color: var(--pc-green);
}
.lease-pill.pending,
.lease-pill.warn {
  background: rgba(245, 158, 11, 0.12);
  border-color: rgba(245, 158, 11, 0.3);
  color: var(--pc-amber);
}
.lease-pill.info {
  background: rgba(56, 189, 248, 0.12);
  border-color: rgba(56, 189, 248, 0.3);
  color: #38bdf8;
}
.lease-pill.muted {
  background: var(--pc-surface-alt);
  color: var(--pc-muted);
}

.takeover-pill {
  height: 24px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid rgba(248, 113, 113, 0.4);
  background: rgba(248, 113, 113, 0.16);
  color: var(--pc-red);
  font-size: var(--pc-fs-meta);
  font-weight: 600;
  cursor: pointer;
}
.takeover-pill:hover {
  background: rgba(248, 113, 113, 0.24);
}
.dock-btn-inline {
  height: 24px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid var(--pc-border-strong);
  background: var(--pc-surface-alt);
  color: var(--pc-text);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
}
.dock-btn-inline:hover {
  background: var(--pc-hover);
}

.enable-ctrl-pill {
  height: 24px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid rgba(52, 211, 153, 0.35);
  background: rgba(52, 211, 153, 0.14);
  color: var(--pc-green);
  font-size: var(--pc-fs-meta);
  font-weight: 500;
  cursor: pointer;
}

.ctrl-dock {
  display: inline-flex;
  align-items: center;
  padding: 3px;
  border-radius: 8px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  gap: 2px;
}

.dock-item {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 24px;
  padding: 0 9px;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--pc-muted);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: background 0.15s ease, color 0.15s ease;
}
.dock-item:hover {
  background: var(--pc-hover);
  color: var(--pc-text);
}
.dock-item.is-active {
  background: var(--pc-surface);
  color: var(--pc-green);
}

.dock-sep {
  width: 1px;
  height: 13px;
  background: var(--pc-border);
}

.control-body {
  display: flex;
  flex: 1;
  min-height: 0;
  min-width: 0;
  gap: 0;
}
.control-body.is-resizing {
  user-select: none;
}
.control-body.is-resizing .control-stage {
  pointer-events: none;
}

.control-stage {
  position: relative;
  flex: 1;
  min-width: 0;
  min-height: 0;
  overflow: hidden;
  border-radius: 10px;
  border: 1px solid var(--pc-border);
  background: #0a0c10;
}

.split-handle {
  flex-shrink: 0;
  width: 10px;
  cursor: col-resize;
  position: relative;
  display: flex;
  align-items: center;
  justify-content: center;
}
.split-handle::after {
  content: '';
  width: 3px;
  height: 36px;
  border-radius: 999px;
  background: var(--pc-border);
  transition: background 0.15s ease;
}
.split-handle:hover::after,
.control-body.is-resizing .split-handle::after {
  background: var(--pc-border-strong);
}

.terminal-pane {
  flex-shrink: 0;
  width: var(--term-width, 440px);
  min-width: 300px;
  max-width: 680px;
  min-height: 0;
  height: 100%;
}

@media (max-width: 960px) {
  .control-toolbar {
    padding: 6px 10px;
    gap: 8px;
  }
  .ctrl-left,
  .ctrl-right {
    width: 100%;
    justify-content: space-between;
  }
  .ctrl-dims {
    display: none;
  }
}

@media (max-width: 900px) {
  .control-body {
    flex-direction: column;
    gap: 8px;
  }
  .split-handle {
    display: none;
  }
  .terminal-pane {
    width: 100%;
    max-width: none;
    height: 45%;
    min-height: 240px;
  }
}

.stage-banner {
  position: absolute;
  top: 12px;
  left: 50%;
  transform: translateX(-50%);
  z-index: 4;
  display: inline-flex;
  align-items: center;
  gap: 8px;
  padding: 6px 14px;
  border-radius: 999px;
  background: var(--pc-surface);
  border: 1px solid var(--pc-border-strong);
  color: var(--pc-text);
  font-size: 12px;
}
.banner-action-btn {
  padding: 2px 8px;
  border-radius: 999px;
  border: 1px solid var(--pc-border-strong);
  background: var(--pc-surface-alt);
  color: var(--pc-text);
  font-size: 12px;
  cursor: pointer;
}
.banner-action-btn:hover {
  background: var(--pc-hover);
}
.quality-presets {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 6px;
  margin-bottom: 10px;
}
.quality-preset-btn {
  height: 24px;
  border-radius: 6px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  color: var(--pc-muted);
  font-size: 12px;
  cursor: pointer;
}
.quality-preset-btn:hover {
  color: var(--pc-text);
  border-color: var(--pc-border-strong);
}
.quality-preset-btn.active {
  border-color: rgba(52, 211, 153, 0.45);
  background: rgba(52, 211, 153, 0.14);
  color: var(--pc-green);
  font-weight: 600;
}
</style>
