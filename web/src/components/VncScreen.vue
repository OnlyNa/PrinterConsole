<script lang="ts">
export const RECONNECT_TIER_BRIEF_SEC = 3
export const RECONNECT_TIER_MEDIUM_SEC = 15
export const RECONNECT_TIER_LONG_SEC = 60
</script>

<script setup lang="ts">
import { getCurrentInstance, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import RFB from '@novnc/novnc'
import { vncWsUrl } from '../api/client'
import type { ReconnectMeta } from '../types'

const props = withDefaults(
  defineProps<{
    deviceId: string
    sessionId: string
    active: boolean
    viewOnly?: boolean
    scaleViewport?: boolean
    qualityLevel?: number
    compressionLevel?: number
    showDotCursor?: boolean
    autoReconnect?: boolean
  }>(),
  {
    viewOnly: true,
    scaleViewport: true,
    qualityLevel: 2,
    compressionLevel: 6,
    showDotCursor: true,
    autoReconnect: true,
  },
)

const emit = defineEmits<{
  (e: 'state', val: 'idle' | 'connecting' | 'connected' | 'reconnecting' | 'error', detail?: string): void
  (e: 'desktop-name', name: string): void
  (e: 'dimensions', w: number, h: number): void
  (e: 'first-frame', w: number, h: number): void
  (e: 'reconnect-meta', meta: ReconnectMeta | null): void
  (e: 'zoom-change', percent: number): void
}>()

const stageRef = ref<HTMLElement | null>(null)
const frozenFrameUrl = ref<string | null>(null)
const panning = ref(false)
const spacePressed = ref(false)
let rfb: RFB | null = null
let stageResizeObserver: ResizeObserver | null = null
let panCleanup: (() => void) | null = null
let keyListenersAttached = false
const tracksZoom = Boolean(getCurrentInstance()?.vnode.props?.onZoomChange)
let reconnectTimer: number | null = null
let metaTickTimer: number | null = null
let reconnectAttempt = 0
let disconnectedAt = 0
let nextRetryAt = 0
let lastReason = ''
let retryPaused = false
let frameCheckTimer: number | null = null
let stageObserver: MutationObserver | null = null
let hasFirstFrame = false
let lastReportedW = 0
let lastReportedH = 0
let connectCount = 0
let connectStartMs = 0
let lastFirstFrameMs = 0

function clearMetaTicker() {
  if (metaTickTimer !== null) {
    clearInterval(metaTickTimer)
    metaTickTimer = null
  }
}

function emitReconnectMeta() {
  if (!disconnectedAt) {
    emit('reconnect-meta', null)
    return
  }
  const now = Date.now()
  emit('reconnect-meta', {
    disconnectedAt,
    elapsedSec: Math.max(0, Math.floor((now - disconnectedAt) / 1000)),
    attempt: reconnectAttempt,
    nextRetryInSec: retryPaused ? 0 : Math.max(0, Math.ceil((nextRetryAt - now) / 1000)),
    reason: lastReason,
    paused: retryPaused,
  })
}

function resetReconnectState() {
  clearMetaTicker()
  disconnectedAt = 0
  nextRetryAt = 0
  lastReason = ''
  retryPaused = false
  emit('reconnect-meta', null)
}

function clearFrameWatchers() {
  if (frameCheckTimer !== null) {
    clearTimeout(frameCheckTimer)
    frameCheckTimer = null
  }
  if (stageObserver) {
    stageObserver.disconnect()
    stageObserver = null
  }
}

function observeCanvasResize(instance: RFB, canvas: HTMLCanvasElement) {
  if (typeof MutationObserver === 'undefined') return
  stageObserver?.disconnect()
  stageObserver = new MutationObserver(() => inspectCanvasFrame(instance))
  stageObserver.observe(canvas, {
    attributes: true,
    attributeFilter: ['width', 'height'],
  })
}

function inspectCanvasFrame(instance: RFB) {
  if (rfb !== instance) return
  const canvas = stageRef.value?.querySelector('canvas')
  if (!canvas || canvas.width <= 0 || canvas.height <= 0) return
  if (canvas.width !== lastReportedW || canvas.height !== lastReportedH) {
    lastReportedW = canvas.width
    lastReportedH = canvas.height
    emit('dimensions', canvas.width, canvas.height)
  }
  if (!hasFirstFrame) {
    hasFirstFrame = true
    frozenFrameUrl.value = null
    if (connectStartMs > 0) {
      lastFirstFrameMs = Math.max(1, Date.now() - connectStartMs)
    }
    observeCanvasResize(instance, canvas)
    emit('first-frame', canvas.width, canvas.height)
  }
}

function startFrameWatchers(instance: RFB) {
  clearFrameWatchers()
  hasFirstFrame = false
  lastReportedW = 0
  lastReportedH = 0
  inspectCanvasFrame(instance)
  if (stageRef.value && typeof MutationObserver !== 'undefined') {
    stageObserver = new MutationObserver(() => inspectCanvasFrame(instance))
    stageObserver.observe(stageRef.value, {
      childList: true,
      subtree: true,
      attributes: true,
      attributeFilter: ['width', 'height'],
    })
  }
  const pollOnce = () => {
    if (rfb !== instance) return
    inspectCanvasFrame(instance)
    if (!hasFirstFrame) {
      frameCheckTimer = window.setTimeout(pollOnce, 50)
    }
  }
  if (!hasFirstFrame) {
    frameCheckTimer = window.setTimeout(pollOnce, 20)
  }
}

function clearReconnectTimer() {
  if (reconnectTimer !== null) {
    clearTimeout(reconnectTimer)
    reconnectTimer = null
  }
}

function cleanupRfb() {
  clearReconnectTimer()
  clearFrameWatchers()
  hasFirstFrame = false
  const old = rfb
  rfb = null
  if (old) {
    try {
      old.disconnect()
    } catch {
      // Ignore already disconnected instance
    }
  }
}

function openConnection() {
  if (!props.active || !stageRef.value) return
  cleanupRfb()
  connectCount += 1
  connectStartMs = Date.now()
  emit('state', 'connecting')

  const url = vncWsUrl(props.deviceId, props.sessionId)
  const instance = new RFB(stageRef.value, url, {
    wsProtocols: ['binary'],
  })
  rfb = instance
  instance.viewOnly = props.viewOnly
  instance.scaleViewport = props.scaleViewport
  instance.clipViewport = false
  instance.resizeSession = false
  instance.qualityLevel = props.qualityLevel
  instance.compressionLevel = props.compressionLevel
  instance.showDotCursor = props.showDotCursor
  instance.focusOnClick = !props.viewOnly

  instance.addEventListener('connect', () => {
    if (rfb !== instance) return
    clearReconnectTimer()
    reconnectAttempt = 0
    resetReconnectState()
    emit('state', 'connected')
    startFrameWatchers(instance)
  })

  instance.addEventListener('desktopname', (e: CustomEvent<{ name: string }>) => {
    if (rfb !== instance) return
    if (e.detail?.name) emit('desktop-name', e.detail.name)
    inspectCanvasFrame(instance)
  })

  instance.addEventListener('disconnect', (e: CustomEvent<{ clean: boolean; reason?: string }>) => {
    if (rfb !== instance) return
    if (hasFirstFrame) {
      const snap = capturePreviewDataUrl()
      if (snap) frozenFrameUrl.value = snap
    }
    clearFrameWatchers()
    hasFirstFrame = false
    rfb = null
    if (!props.active) {
      resetReconnectState()
      frozenFrameUrl.value = null
      emit('state', 'idle')
      return
    }
    const reason = e.detail?.reason || '连接已断开'
    lastReason = reason
    if (!disconnectedAt) {
      disconnectedAt = Date.now()
    }
    if (props.autoReconnect && props.active && !retryPaused) {
      reconnectAttempt += 1
      const base = Math.min(15000, 1000 * Math.pow(2, Math.min(reconnectAttempt, 4)))
      const jitter = Math.floor(Math.random() * 500)
      const delay = base + jitter
      nextRetryAt = Date.now() + delay
      emitReconnectMeta()
      clearMetaTicker()
      metaTickTimer = window.setInterval(emitReconnectMeta, 1000)
      emit('state', 'reconnecting', `${reason}，${Math.round(delay / 1000)}s 后重连`)
      clearReconnectTimer()
      reconnectTimer = window.setTimeout(() => {
        if (props.active && !retryPaused) openConnection()
      }, delay)
    } else {
      emitReconnectMeta()
      emit('state', 'error', reason)
    }
  })
}

function connectNow() {
  retryPaused = false
  reconnectAttempt = 0
  clearReconnectTimer()
  openConnection()
}

function stopRetry() {
  retryPaused = true
  clearReconnectTimer()
  clearMetaTicker()
  if (!disconnectedAt) disconnectedAt = Date.now()
  emitReconnectMeta()
  emit('state', 'error', lastReason ? `${lastReason}（已停止自动重试）` : '已停止自动重试')
}

function disconnect() {
  reconnectAttempt = 0
  resetReconnectState()
  frozenFrameUrl.value = null
  cleanupRfb()
  emit('state', 'idle')
}

function capturePreviewDataUrl(): string | null {
  const canvas = stageRef.value?.querySelector('canvas') as HTMLCanvasElement | null
  if (!canvas || canvas.width === 0 || canvas.height === 0) return null
  try {
    return canvas.toDataURL('image/jpeg', 0.65)
  } catch {
    return null
  }
}

function capturePngDataUrl(): string | null {
  const canvas = stageRef.value?.querySelector('canvas') as HTMLCanvasElement | null
  if (!canvas || canvas.width === 0 || canvas.height === 0) return null
  try {
    return canvas.toDataURL('image/png')
  } catch {
    return null
  }
}

function blurInput() {
  rfb?.blur()
}

function getMetrics() {
  return { connectCount, lastFirstFrameMs }
}

function updateZoomPercent() {
  if (!props.scaleViewport) {
    emit('zoom-change', 100)
    return
  }
  const stage = stageRef.value
  const canvas = stage?.querySelector('canvas') as HTMLCanvasElement | null
  if (!stage || !canvas || canvas.width <= 0) return
  const rect = canvas.getBoundingClientRect()
  const renderedWidth = rect.width > 0 ? rect.width : stage.clientWidth
  if (renderedWidth > 0) {
    emit('zoom-change', Math.max(10, Math.round((renderedWidth / canvas.width) * 100)))
  }
}

function resetPan() {
  if (stageRef.value) {
    stageRef.value.scrollLeft = 0
    stageRef.value.scrollTop = 0
  }
}

function onStagePointerDown(ev: PointerEvent) {
  const stage = stageRef.value
  if (!stage || props.scaleViewport) return
  const canPan = props.viewOnly ? ev.button === 0 : ev.button === 1 || (ev.button === 0 && spacePressed.value)
  if (!canPan) return
  ev.preventDefault()
  ev.stopPropagation()

  panning.value = true
  const startX = ev.clientX
  const startY = ev.clientY
  const startLeft = stage.scrollLeft
  const startTop = stage.scrollTop

  function onMove(moveEv: PointerEvent) {
    if (!stageRef.value) return
    stageRef.value.scrollLeft = startLeft - (moveEv.clientX - startX)
    stageRef.value.scrollTop = startTop - (moveEv.clientY - startY)
  }

  function onUp() {
    panning.value = false
    panCleanup = null
    window.removeEventListener('pointermove', onMove)
    window.removeEventListener('pointerup', onUp)
    window.removeEventListener('pointercancel', onUp)
  }

  panCleanup?.()
  panCleanup = onUp
  window.addEventListener('pointermove', onMove)
  window.addEventListener('pointerup', onUp)
  window.addEventListener('pointercancel', onUp)
}

function onKeyDown(ev: KeyboardEvent) {
  if (ev.code === 'Space') spacePressed.value = true
}

function onKeyUp(ev: KeyboardEvent) {
  if (ev.code === 'Space') spacePressed.value = false
}

function syncPanKeyListeners(enable: boolean) {
  if (enable && !keyListenersAttached) {
    window.addEventListener('keydown', onKeyDown)
    window.addEventListener('keyup', onKeyUp)
    keyListenersAttached = true
  } else if (!enable && keyListenersAttached) {
    window.removeEventListener('keydown', onKeyDown)
    window.removeEventListener('keyup', onKeyUp)
    keyListenersAttached = false
    spacePressed.value = false
  }
}

defineExpose({ connectNow, stopRetry, disconnect, capturePngDataUrl, blurInput, getMetrics, resetPan })

watch(
  () => props.active,
  (isActive) => {
    if (isActive) {
      connectNow()
    } else {
      disconnect()
    }
  },
)

watch(
  () => props.deviceId,
  () => {
    if (props.active) {
      connectNow()
    }
  },
)

watch(
  () => props.viewOnly,
  (val) => {
    if (rfb) {
      rfb.viewOnly = val
      rfb.focusOnClick = !val
      if (val) rfb.blur()
    }
  },
)

watch(
  () => props.scaleViewport,
  (val) => {
    if (rfb) rfb.scaleViewport = val
    syncPanKeyListeners(!val)
    if (val) resetPan()
    if (tracksZoom) {
      window.setTimeout(updateZoomPercent, 20)
    }
  },
)

watch(
  () => [props.qualityLevel, props.compressionLevel],
  ([q, c]) => {
    if (rfb) {
      rfb.qualityLevel = q
      rfb.compressionLevel = c
    }
  },
)

onMounted(() => {
  syncPanKeyListeners(!props.scaleViewport)
  if (tracksZoom && typeof ResizeObserver !== 'undefined' && stageRef.value) {
    stageResizeObserver = new ResizeObserver(() => updateZoomPercent())
    stageResizeObserver.observe(stageRef.value)
  }
  if (props.active) {
    connectNow()
  }
})

onBeforeUnmount(() => {
  panCleanup?.()
  stageResizeObserver?.disconnect()
  stageResizeObserver = null
  syncPanKeyListeners(false)
  disconnect()
})
</script>

<template>
  <div
    ref="stageRef"
    class="vnc-stage"
    :class="{ interactive: !viewOnly, 'is-original-scale': !scaleViewport, 'is-panning': panning }"
    @pointerdown="onStagePointerDown"
  >
    <img v-if="frozenFrameUrl" :src="frozenFrameUrl" class="vnc-frozen-frame" alt="上一帧画面" />
  </div>
</template>

<style scoped>
.vnc-stage {
  width: 100%;
  height: 100%;
  background: #0b0e14;
  display: flex;
  align-items: center;
  justify-content: center;
  overflow: hidden;
  position: relative;
}
.vnc-stage :deep(> div) {
  width: 100% !important;
  height: 100% !important;
  display: flex !important;
  align-items: center;
  justify-content: center;
  background: transparent !important;
}
.vnc-stage :deep(canvas) {
  max-width: 100%;
  max-height: 100%;
  object-fit: contain;
}
.vnc-stage:not(.interactive):not(.is-original-scale) :deep(canvas) {
  pointer-events: none;
}
.vnc-stage.interactive {
  cursor: crosshair;
}
.vnc-stage.is-original-scale {
  overflow: auto;
  align-items: flex-start;
  justify-content: flex-start;
  cursor: grab;
}
.vnc-stage.is-original-scale.interactive {
  cursor: crosshair;
}
.vnc-stage.is-original-scale.is-panning {
  cursor: grabbing;
  user-select: none;
}
.vnc-stage.is-original-scale :deep(> div) {
  width: auto !important;
  height: auto !important;
  min-width: 100%;
  min-height: 100%;
  align-items: flex-start;
  justify-content: flex-start;
}
.vnc-stage.is-original-scale :deep(canvas) {
  max-width: none;
  max-height: none;
  width: auto !important;
  height: auto !important;
  object-fit: none;
}
.vnc-frozen-frame {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  object-fit: contain;
  pointer-events: none;
  z-index: 1;
}
</style>
