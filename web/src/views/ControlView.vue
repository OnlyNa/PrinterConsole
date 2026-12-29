<script setup lang="ts">
import { computed, defineAsyncComponent, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { NButton, NPopover, NSelect, NSlider, useMessage } from 'naive-ui'
import { api, downloadFileWithProgress } from '../api/client'
import DevicePowerMenu from '../components/DevicePowerMenu.vue'
import VncScreen from '../components/VncScreen.vue'
import { useConsoleStore } from '../stores/console'
import { formatPrintJobSummary } from '../utils/statusMeta'
import type { ReconnectMeta } from '../types'

const DeviceCameraPanel = defineAsyncComponent(() => import('../components/DeviceCameraPanel.vue'))
const DeviceGcodePanel = defineAsyncComponent(() => import('../components/DeviceGcodePanel.vue'))
const DeviceTerminalPanel = defineAsyncComponent(() => import('../components/DeviceTerminalPanel.vue'))

const store = useConsoleStore()
const message = useMessage()

const containerRef = ref<HTMLElement | null>(null)
const vncRef = ref<InstanceType<typeof VncScreen> | null>(null)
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
const rightPaneMode = ref<'terminal' | 'gcode' | 'camera' | null>(null)
const savedWidth = Number(localStorage.getItem('pc-terminal-width'))
const terminalWidth = ref(savedWidth >= 320 && savedWidth <= 680 ? savedWidth : 440)
const resizingTerminal = ref(false)

function toggleRightPane(mode: 'terminal' | 'gcode' | 'camera') {
  rightPaneMode.value = rightPaneMode.value === mode ? null : mode
}

const devView = computed(() => store.activeControlDevice)
const printJobMeta = computed(() => formatPrintJobSummary(devView.value?.status.print_job))

const deviceSwitchOptions = computed(() =>
  store.groupDevices.map((v) => ({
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

async function handleOpsAction(key: string) {
  const active = devView.value
  if (!active) return
  const id = active.device.id
  switch (key) {
    case 'reconnect':
      vncRef.value?.connectNow()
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
        vncRef.value?.connectNow()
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
      message.info('已断开实时画面流')
      break
  }
}

const returnLabel = computed(() => {
  switch (store.controlReturnContext?.fromNav) {
    case 'devices':
      return '返回设备与日志'
    case 'audit':
      return '返回操作审计'
    case 'settings':
      return '返回系统与 AI 设置'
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
  const dataUrl = vncRef.value?.capturePngDataUrl()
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
    <header class="control-toolbar" role="toolbar" aria-label="单设备控制工具栏">
      <!-- Zone 1: Object & Control Lease -->
      <div class="ctrl-left" role="group" aria-label="设备与控制权">
        <NButton size="small" secondary @click="handleBackToList">
          <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <polyline points="15 18 9 12 15 6" />
          </svg>
          <span>{{ returnLabel }}</span>
        </NButton>

        <div class="ctrl-identity">
          <NSelect
            size="small"
            :value="devView.device.id"
            :options="deviceSwitchOptions"
            class="ctrl-device-select"
            @update:value="(v: string) => handleSwitchDevice(v)"
          />
        </div>

        <span class="pc-sep" role="separator" aria-orientation="vertical" />

        <template v-if="hasMyControl">
          <span class="pc-status-pill green">
            <span class="lease-dot" />
            你正在控制
          </span>
          <NButton size="small" secondary @click="handleReleaseControl">切回只读</NButton>
        </template>
        <span v-else-if="acquiring" class="pc-status-pill amber">
          <span class="lease-dot" />
          正在申请控制...
        </span>
        <template v-else-if="isAIControlling">
          <span class="pc-status-pill amber">
            <span class="lease-dot" />
            AI 控制中 ({{ devView.status.control_lease?.client_id }})
          </span>
          <NButton size="small" secondary @click="handleStopAI">停止 AI</NButton>
          <NButton size="small" type="error" secondary @click="handleTakeover">人工接管</NButton>
        </template>
        <template v-else-if="isOtherWebControlling">
          <span class="pc-status-pill info">
            <span class="lease-dot" />
            其他窗口控制中
          </span>
          <NButton size="small" type="error" secondary @click="handleTakeover">人工接管</NButton>
        </template>
        <template v-else>
          <span class="pc-status-pill">
            <span class="lease-dot" />
            只读观察
          </span>
          <NButton size="small" type="primary" @click="handleRequestControl">申请控制</NButton>
        </template>
      </div>

      <div class="ctrl-right">
        <!-- Zone 2: VNC Display Group -->
        <div class="pc-toolbar-group" role="group" aria-label="画面显示控制">
          <NButton
            size="small"
            :type="scaleViewport ? 'primary' : undefined"
            :secondary="scaleViewport"
            :quaternary="!scaleViewport"
            :aria-pressed="scaleViewport"
            @click="scaleViewport = !scaleViewport"
          >
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <path d="M15 3h6v6M9 21H3v-6M21 3l-7 7M3 21l7-7" />
            </svg>
            <span>{{ scaleViewport ? '适应窗口' : '1:1 原尺寸' }}</span>
          </NButton>

          <NPopover trigger="click" placement="bottom">
            <template #trigger>
              <NButton size="small" quaternary title="VNC 画质设置">
                <span>{{ `画质 ${qualityLevel} ▾` }}</span>
              </NButton>
            </template>
            <div style="width: 240px; padding: 6px 4px">
              <div class="quality-presets">
                <NButton
                  v-for="p in VNC_QUALITY_PRESETS"
                  :key="p.label"
                  size="tiny"
                  :type="qualityLevel === p.quality && compressionLevel === p.compression ? 'primary' : undefined"
                  secondary
                  :aria-pressed="qualityLevel === p.quality && compressionLevel === p.compression"
                  @click="applyVncPreset(p.quality, p.compression)"
                >
                  {{ p.label }}
                </NButton>
              </div>
              <div style="font-size: 12px; margin-bottom: 4px">画质等级 (0-9): {{ qualityLevel }}</div>
              <NSlider v-model:value="qualityLevel" :min="0" :max="9" :step="1" />
              <div style="font-size: 12px; margin: 10px 0 4px">压缩等级 (0-9): {{ compressionLevel }}</div>
              <NSlider v-model:value="compressionLevel" :min="0" :max="9" :step="1" />
            </div>
          </NPopover>

          <NButton size="small" quaternary title="保存当前 VNC 屏幕截图" @click="handleSaveScreenshot">
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <path d="M23 19a2 2 0 0 1-2 2H3a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h4l2-3h6l2 3h4a2 2 0 0 1 2 2z" />
              <circle cx="12" cy="13" r="4" />
            </svg>
            <span>截屏</span>
          </NButton>

          <NButton
            size="small"
            class="pc-icon-btn"
            :type="isFullscreen ? 'primary' : undefined"
            :secondary="isFullscreen"
            :quaternary="!isFullscreen"
            :aria-pressed="isFullscreen"
            :aria-label="isFullscreen ? '退出全屏' : '全屏'"
            :title="isFullscreen ? '退出全屏' : '全屏'"
            @click="toggleFullscreen"
          >
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <polyline points="15 3 21 3 21 9" />
              <polyline points="9 21 3 21 3 15" />
              <line x1="21" y1="3" x2="14" y2="10" />
              <line x1="3" y1="21" x2="10" y2="14" />
            </svg>
          </NButton>
        </div>

        <span class="pc-sep" role="separator" aria-orientation="vertical" />

        <!-- Zone 3: Single-source Auxiliary Side Panels -->
        <div class="pc-toolbar-group" role="group" aria-label="右侧调试面板">
          <NButton
            size="small"
            :type="rightPaneMode === 'gcode' ? 'primary' : undefined"
            :secondary="rightPaneMode === 'gcode'"
            :quaternary="rightPaneMode !== 'gcode'"
            data-pane-btn="gcode"
            :aria-pressed="rightPaneMode === 'gcode'"
            @click="toggleRightPane('gcode')"
          >
            G-code
          </NButton>
          <NButton
            size="small"
            :type="rightPaneMode === 'terminal' ? 'primary' : undefined"
            :secondary="rightPaneMode === 'terminal'"
            :quaternary="rightPaneMode !== 'terminal'"
            data-pane-btn="terminal"
            :aria-pressed="rightPaneMode === 'terminal'"
            @click="toggleRightPane('terminal')"
          >
            SSH 终端
          </NButton>
          <NButton
            size="small"
            :type="rightPaneMode === 'camera' ? 'primary' : undefined"
            :secondary="rightPaneMode === 'camera'"
            :quaternary="rightPaneMode !== 'camera'"
            data-pane-btn="camera"
            :aria-pressed="rightPaneMode === 'camera'"
            @click="toggleRightPane('camera')"
          >
            摄像头
          </NButton>
          <NButton size="small" quaternary @click="store.logDrawerDeviceId = devView.device.id">
            日志
          </NButton>
        </div>

        <span class="pc-sep" role="separator" aria-orientation="vertical" />

        <!-- Zone 4: Merged Power/Ops Menu + Isolated Emergency Stop -->
        <div class="pc-toolbar-group" role="group" aria-label="电源与运维">
          <DevicePowerMenu
            :dev-view="devView"
            :stream-active="!!store.desiredStreams[devView.device.id]"
            @ops-action="handleOpsAction"
          />
        </div>
      </div>
    </header>

    <div class="ctrl-substrip">
      <div class="ctrl-substrip-left mono">
        <span v-if="devView.device.name.trim() !== devView.device.host.trim()">IP: {{ devView.device.host }}</span>
        <span v-if="dims">画面: {{ dims.w }}×{{ dims.h }} · {{ scaleViewport ? `${zoomPercent}% 适应` : '100% 原尺寸' }}</span>
      </div>
      <span class="ctrl-job-chip mono" :class="`tone-${printJobMeta.tone}`" title="Moonraker 打印任务状态（独立于连屏状态）">
        Moonraker: {{ printJobMeta.label }}
      </span>
    </div>

    <div class="control-body" :class="{ 'is-resizing': resizingTerminal }">
      <div class="control-stage" @pointerdown="handleStageInteractInReadOnly">
        <VncScreen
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
          <NButton
            v-if="!isAIControlling && !isOtherWebControlling"
            size="tiny"
            type="primary"
            @click.stop="handleRequestControl"
          >
            申请控制
          </NButton>
          <NButton v-else size="tiny" type="error" secondary @click.stop="handleTakeover">人工接管</NButton>
          <NButton size="tiny" quaternary @click.stop="showReadOnlyHint = false">知道了</NButton>
        </div>
        <div v-if="streamState !== 'connected'" class="stage-banner">
          <span>
            {{
              streamState === 'connecting'
                ? '正在建立 SSH VNC 画面通道...'
                : reconnectMeta
                  ? `${reconnectMeta.reason || '连接中断'} · 已等待 ${reconnectMeta.elapsedSec}s${reconnectMeta.paused ? '（已停止重试）' : ` · ${reconnectMeta.nextRetryInSec}s 后重连`}`
                  : streamDetail || streamState
            }}
          </span>
          <NButton
            v-if="streamState === 'reconnecting' || streamState === 'error'"
            size="tiny"
            type="primary"
            @click="vncRef?.connectNow()"
          >
            立即重连
          </NButton>
          <NButton
            v-if="streamState === 'reconnecting' && reconnectMeta && !reconnectMeta.paused"
            size="tiny"
            quaternary
            @click="vncRef?.stopRetry()"
          >
            停止重试
          </NButton>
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
          <DeviceCameraPanel
            v-else-if="rightPaneMode === 'camera'"
            :key="`camera-${devView.device.id}`"
            :dev-view="devView"
            @close="rightPaneMode = null"
            @switch-mode="(m) => (rightPaneMode = m)"
          />
          <DeviceTerminalPanel
            v-else
            :key="`term-${devView.device.id}`"
            :dev-view="devView"
            :session-id="store.tabSessionId"
            :show-mode-tabs="false"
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
  height: 28px;
  padding: 0 11px;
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
  background: color-mix(in srgb, var(--pc-info) 12%, transparent);
  border-color: color-mix(in srgb, var(--pc-info) 35%, transparent);
  color: var(--pc-info);
}
.lease-pill.muted {
  background: var(--pc-surface-alt);
  color: var(--pc-muted);
}

.takeover-pill {
  height: 28px;
  padding: 0 11px;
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
  height: 28px;
  padding: 0 11px;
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
  height: 28px;
  padding: 0 11px;
  border-radius: 999px;
  border: 1px solid rgba(52, 211, 153, 0.35);
  background: rgba(52, 211, 153, 0.14);
  color: var(--pc-green);
  font-size: var(--pc-fs-meta);
  font-weight: 500;
  cursor: pointer;
}
.ctrl-substrip {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px 14px;
  padding: 4px 12px;
  border-radius: 8px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
}
.ctrl-substrip-left {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
}
.ctrl-job-chip.tone-green {
  color: var(--pc-green);
  font-weight: 500;
}
.ctrl-job-chip.tone-amber {
  color: var(--pc-amber);
}
.ctrl-job-chip.tone-red {
  color: var(--pc-red);
}
.ctrl-job-chip.tone-blue {
  color: var(--pc-blue);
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
