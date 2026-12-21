<script lang="ts">
export function isWebCodecsH264Supported(): boolean {
  if (typeof window === 'undefined') return false
  return (
    typeof (window as any).VideoDecoder === 'function' &&
    typeof (window as any).EncodedVideoChunk === 'function' &&
    Boolean(window.isSecureContext)
  )
}
</script>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { h264WsUrl } from '../api/client'
import type { ReconnectMeta } from '../types'
import { domKeyToX11Keysym } from '../utils/x11Keysym'

const props = withDefaults(
  defineProps<{
    deviceId: string
    sessionId: string
    active: boolean
    viewOnly?: boolean
    scaleViewport?: boolean
    fps?: number
    bps?: number
    autoReconnect?: boolean
  }>(),
  {
    viewOnly: true,
    scaleViewport: true,
    fps: 30,
    bps: 2_200_000,
    autoReconnect: true,
  },
)

const emit = defineEmits<{
  (e: 'state', val: 'idle' | 'connecting' | 'connected' | 'reconnecting' | 'error', detail?: string): void
  (e: 'dimensions', w: number, h: number): void
  (e: 'first-frame', w: number, h: number): void
  (e: 'reconnect-meta', meta: ReconnectMeta | null): void
  (e: 'zoom-change', percent: number): void
  (e: 'stats', payload: { fps: number }): void
  (e: 'fallback', reason: string): void
}>()

const stageRef = ref<HTMLElement | null>(null)
const canvasRef = ref<HTMLCanvasElement | null>(null)
const frozenFrameUrl = ref<string | null>(null)
const panning = ref(false)
const spacePressed = ref(false)
const canvasCssWidth = ref<number | null>(null)
const canvasCssHeight = ref<number | null>(null)

let ws: WebSocket | null = null
let decoder: VideoDecoder | null = null
let stageResizeObserver: ResizeObserver | null = null
let panCleanup: (() => void) | null = null
let reconnectTimer: number | null = null
let metaTickTimer: number | null = null
let statsTimer: number | null = null
let reconnectAttempt = 0
let disconnectedAt = 0
let nextRetryAt = 0
let lastReason = ''
let retryPaused = false
let manualClosed = false
let fellBack = false
let hasFirstFrame = false
let hasKeyframe = false
let lastW = 0
let lastH = 0
let framesSinceTick = 0
let lastStatsAt = 0
let lastPointerSentAt = 0
let lastPointerMask = 0

const canvasStyle = computed(() => {
  if (!canvasCssWidth.value || !canvasCssHeight.value) {
    return undefined
  }
  return {
    width: `${canvasCssWidth.value}px`,
    height: `${canvasCssHeight.value}px`,
  }
})

function domButtonsToRfbMask(buttons: number): number {
  let mask = 0
  if (buttons & 1) mask |= 1
  if (buttons & 4) mask |= 2
  if (buttons & 2) mask |= 4
  return mask
}

function clearMetaTicker() {
  if (metaTickTimer !== null) {
    clearInterval(metaTickTimer)
    metaTickTimer = null
  }
}

function clearStatsTicker() {
  if (statsTimer !== null) {
    clearInterval(statsTimer)
    statsTimer = null
  }
}

function clearReconnectTimer() {
  if (reconnectTimer !== null) {
    clearTimeout(reconnectTimer)
    reconnectTimer = null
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

function updateCanvasLayout() {
  const stage = stageRef.value
  const canvas = canvasRef.value
  const vw = lastW || canvas?.width || 0
  const vh = lastH || canvas?.height || 0
  if (!stage || vw <= 0 || vh <= 0) return

  if (!props.scaleViewport) {
    canvasCssWidth.value = vw
    canvasCssHeight.value = vh
    emit('zoom-change', 100)
    return
  }

  const stageW = stage.clientWidth
  const stageH = stage.clientHeight
  if (stageW <= 0 || stageH <= 0) return
  const scale = Math.min(stageW / vw, stageH / vh)
  canvasCssWidth.value = Math.max(1, Math.floor(vw * scale))
  canvasCssHeight.value = Math.max(1, Math.floor(vh * scale))
  emit('zoom-change', Math.max(10, Math.round(scale * 100)))
}

function capturePreviewDataUrl(): string | null {
  const canvas = canvasRef.value
  if (!canvas || canvas.width === 0 || canvas.height === 0) return null
  try {
    return canvas.toDataURL('image/jpeg', 0.65)
  } catch {
    return null
  }
}

function capturePngDataUrl(): string | null {
  const canvas = canvasRef.value
  if (!canvas || canvas.width === 0 || canvas.height === 0) return null
  try {
    return canvas.toDataURL('image/png')
  } catch {
    return null
  }
}

function closeDecoder() {
  const dec = decoder
  decoder = null
  hasKeyframe = false
  if (dec) {
    try {
      if (dec.state !== 'closed') {
        dec.close()
      }
    } catch {
      // ignore closed decoder
    }
  }
}

function cleanupSession() {
  clearReconnectTimer()
  clearStatsTicker()
  hasFirstFrame = false
  const oldWs = ws
  ws = null
  if (oldWs) {
    oldWs.onopen = null
    oldWs.onmessage = null
    oldWs.onerror = null
    oldWs.onclose = null
    try {
      oldWs.close()
    } catch {
      // ignore close errors
    }
  }
  closeDecoder()
}

function triggerFallback(reason: string) {
  if (fellBack) return
  fellBack = true
  manualClosed = true
  resetReconnectState()
  cleanupSession()
  emit('stats', { fps: 0 })
  emit('fallback', reason)
}

function configureDecoder(codec: string, socket: WebSocket) {
  closeDecoder()
  try {
    const VideoDec = (window as any).VideoDecoder as typeof VideoDecoder
    const dec = new VideoDec({
      output: (frame: VideoFrame) => {
        try {
          if (ws !== socket) return
          const canvas = canvasRef.value
          if (!canvas) return
          const w = frame.displayWidth || frame.codedWidth
          const h = frame.displayHeight || frame.codedHeight
          if (w <= 0 || h <= 0) return

          if (canvas.width !== w || canvas.height !== h || lastW !== w || lastH !== h) {
            canvas.width = w
            canvas.height = h
            lastW = w
            lastH = h
            emit('dimensions', w, h)
            updateCanvasLayout()
          }

          const ctx = canvas.getContext('2d')
          if (ctx) {
            ctx.drawImage(frame, 0, 0, w, h)
          }

          framesSinceTick += 1
          if (!hasFirstFrame) {
            hasFirstFrame = true
            frozenFrameUrl.value = null
            lastStatsAt = Date.now()
            emit('first-frame', w, h)
          }
        } finally {
          frame.close()
        }
      },
      error: (err: DOMException) => {
        if (ws !== socket) return
        if (!hasFirstFrame) {
          triggerFallback(err?.message || 'WebCodecs VideoDecoder error')
        } else {
          hasKeyframe = false
        }
      },
    })

    dec.configure({
      codec: codec || 'avc1.42e01f',
      hardwareAcceleration: 'prefer-hardware',
      optimizeForLatency: true,
    })
    decoder = dec
  } catch (err: any) {
    triggerFallback(err?.message || 'WebCodecs configure failed')
  }
}

function decodeBinaryFrame(buf: ArrayBuffer, socket: WebSocket) {
  if (ws !== socket || !decoder || decoder.state !== 'configured') return
  if (buf.byteLength <= 5) return

  const view = new DataView(buf)
  const isKey = (view.getUint8(0) & 1) !== 0
  const tsUs = view.getUint32(1, false) * 1000
  const payload = new Uint8Array(buf, 5)

  if (!hasKeyframe) {
    if (!isKey) return
    hasKeyframe = true
  }

  // Drop delta frames if decoder falls behind to preserve low latency.
  if (!isKey && decoder.decodeQueueSize > 3) {
    return
  }

  try {
    const ChunkCtor = (window as any).EncodedVideoChunk as typeof EncodedVideoChunk
    decoder.decode(
      new ChunkCtor({
        type: isKey ? 'key' : 'delta',
        timestamp: tsUs,
        data: payload,
      }),
    )
  } catch {
    if (isKey) {
      hasKeyframe = false
    }
  }
}

function openConnection() {
  if (!props.active || !stageRef.value) return
  if (!isWebCodecsH264Supported()) {
    triggerFallback('浏览器当前环境不支持 WebCodecs 硬解')
    return
  }
  cleanupSession()
  manualClosed = false
  fellBack = false
  emit('state', 'connecting')

  const url = h264WsUrl(props.deviceId, props.sessionId, {
    fps: props.fps,
    bps: props.bps,
  })
  const socket = new WebSocket(url)
  socket.binaryType = 'arraybuffer'
  ws = socket

  lastStatsAt = Date.now()
  framesSinceTick = 0
  statsTimer = window.setInterval(() => {
    const now = Date.now()
    const dt = (now - lastStatsAt) / 1000
    if (dt >= 0.5) {
      emit('stats', { fps: Math.round(framesSinceTick / dt) })
      framesSinceTick = 0
      lastStatsAt = now
    }
  }, 1000)

  socket.onmessage = (ev) => {
    if (ws !== socket) return
    if (ev.data instanceof ArrayBuffer) {
      decodeBinaryFrame(ev.data, socket)
      return
    }
    if (typeof Blob !== 'undefined' && ev.data instanceof Blob) {
      void ev.data.arrayBuffer().then((buf) => {
        if (ws === socket) decodeBinaryFrame(buf, socket)
      })
      return
    }
    if (typeof ev.data !== 'string') return

    let msg: { type?: string; codec?: string; code?: string; message?: string }
    try {
      msg = JSON.parse(ev.data)
    } catch {
      return
    }

    if (msg.type === 'ready') {
      clearReconnectTimer()
      reconnectAttempt = 0
      resetReconnectState()
      configureDecoder(msg.codec || 'avc1.42e01f', socket)
      if (ws === socket && !fellBack) {
        emit('state', 'connected')
      }
      return
    }

    if (msg.type === 'error') {
      if (msg.code === 'h264_unavailable') {
        triggerFallback(msg.message || '远端设备不支持硬编 H.264')
        return
      }
      lastReason = msg.message || 'H.264 流异常'
    }
  }

  socket.onclose = () => {
    if (ws !== socket) return
    if (hasFirstFrame) {
      const snap = capturePreviewDataUrl()
      if (snap) frozenFrameUrl.value = snap
    }
    clearStatsTicker()
    emit('stats', { fps: 0 })
    closeDecoder()
    hasFirstFrame = false
    ws = null

    if (fellBack) return
    if (manualClosed || !props.active) {
      resetReconnectState()
      frozenFrameUrl.value = null
      emit('state', 'idle')
      return
    }

    const reason = lastReason || 'H.264 画面连接已断开'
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
        if (props.active && !retryPaused && !manualClosed) openConnection()
      }, delay)
    } else {
      emitReconnectMeta()
      emit('state', 'error', reason)
    }
  }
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
  manualClosed = true
  reconnectAttempt = 0
  resetReconnectState()
  frozenFrameUrl.value = null
  cleanupSession()
  emit('stats', { fps: 0 })
  emit('state', 'idle')
}

function sendInputJson(payload: Record<string, unknown>) {
  if (!ws || ws.readyState !== WebSocket.OPEN || props.viewOnly) return
  try {
    ws.send(JSON.stringify(payload))
  } catch {
    // ignore send error
  }
}

function mapClientToRemote(ev: { clientX: number; clientY: number }): { x: number; y: number } | null {
  const canvas = canvasRef.value
  if (!canvas || canvas.width <= 0 || canvas.height <= 0) return null
  const rect = canvas.getBoundingClientRect()
  if (rect.width <= 0 || rect.height <= 0) return null
  const rx = Math.round(((ev.clientX - rect.left) / rect.width) * canvas.width)
  const ry = Math.round(((ev.clientY - rect.top) / rect.height) * canvas.height)
  return {
    x: Math.max(0, Math.min(canvas.width - 1, rx)),
    y: Math.max(0, Math.min(canvas.height - 1, ry)),
  }
}

function sendPointerFromEvent(ev: PointerEvent, isMove = false) {
  if (props.viewOnly) return
  const pos = mapClientToRemote(ev)
  if (!pos) return
  const mask = domButtonsToRfbMask(ev.buttons)
  const now = performance.now()
  if (isMove && mask === lastPointerMask && now - lastPointerSentAt < 16) {
    return
  }
  lastPointerMask = mask
  lastPointerSentAt = now
  sendInputJson({ type: 'pointer', x: pos.x, y: pos.y, mask })
}

function onStagePointerDown(ev: PointerEvent) {
  const stage = stageRef.value
  if (!stage) return

  if (!props.scaleViewport) {
    const canPan = props.viewOnly ? ev.button === 0 : ev.button === 1 || (ev.button === 0 && spacePressed.value)
    if (canPan) {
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
      return
    }
  }

  if (props.viewOnly) return
  canvasRef.value?.focus({ preventScroll: true })
  sendPointerFromEvent(ev, false)
}

function onCanvasPointerMove(ev: PointerEvent) {
  if (panning.value || props.viewOnly) return
  sendPointerFromEvent(ev, true)
}

function onCanvasPointerUp(ev: PointerEvent) {
  if (panning.value || props.viewOnly) return
  sendPointerFromEvent(ev, false)
}

function onCanvasWheel(ev: WheelEvent) {
  if (props.viewOnly) return
  ev.preventDefault()
  const pos = mapClientToRemote(ev)
  if (!pos) return
  sendInputJson({
    type: 'wheel',
    x: pos.x,
    y: pos.y,
    deltaY: ev.deltaY,
    mask: domButtonsToRfbMask(ev.buttons),
  })
}

function onCanvasKeyDown(ev: KeyboardEvent) {
  if (props.viewOnly) return
  const keysym = domKeyToX11Keysym(ev)
  if (keysym === null) return
  ev.preventDefault()
  sendInputJson({ type: 'key', keysym, down: true })
}

function onCanvasKeyUp(ev: KeyboardEvent) {
  if (props.viewOnly) return
  const keysym = domKeyToX11Keysym(ev)
  if (keysym === null) return
  ev.preventDefault()
  sendInputJson({ type: 'key', keysym, down: false })
}

function onWindowKeyDown(ev: KeyboardEvent) {
  if (ev.code === 'Space') spacePressed.value = true
}

function onWindowKeyUp(ev: KeyboardEvent) {
  if (ev.code === 'Space') spacePressed.value = false
}

function blurInput() {
  canvasRef.value?.blur()
}

function resetPan() {
  if (stageRef.value) {
    stageRef.value.scrollLeft = 0
    stageRef.value.scrollTop = 0
  }
}

defineExpose({ connectNow, stopRetry, disconnect, capturePngDataUrl, blurInput, resetPan })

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
  () => [props.deviceId, props.fps, props.bps],
  () => {
    if (props.active) {
      connectNow()
    }
  },
)

watch(
  () => props.scaleViewport,
  (val) => {
    if (val) resetPan()
    updateCanvasLayout()
  },
)

watch(
  () => props.viewOnly,
  (val) => {
    if (val) blurInput()
  },
)

onMounted(() => {
  window.addEventListener('keydown', onWindowKeyDown)
  window.addEventListener('keyup', onWindowKeyUp)
  if (typeof ResizeObserver !== 'undefined' && stageRef.value) {
    stageResizeObserver = new ResizeObserver(() => updateCanvasLayout())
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
  window.removeEventListener('keydown', onWindowKeyDown)
  window.removeEventListener('keyup', onWindowKeyUp)
  disconnect()
})
</script>

<template>
  <div
    ref="stageRef"
    class="h264-stage"
    :class="{ interactive: !viewOnly, 'is-original-scale': !scaleViewport, 'is-panning': panning }"
    @pointerdown="onStagePointerDown"
  >
    <canvas
      ref="canvasRef"
      class="h264-canvas"
      :style="canvasStyle"
      :tabindex="viewOnly ? -1 : 0"
      @pointermove="onCanvasPointerMove"
      @pointerup="onCanvasPointerUp"
      @wheel="onCanvasWheel"
      @keydown="onCanvasKeyDown"
      @keyup="onCanvasKeyUp"
      @contextmenu.prevent
    />
    <img v-if="frozenFrameUrl" :src="frozenFrameUrl" class="h264-frozen-frame" alt="上一帧画面" />
  </div>
</template>

<style scoped>
.h264-stage {
  width: 100%;
  height: 100%;
  background: #0b0e14;
  display: flex;
  align-items: center;
  justify-content: center;
  overflow: hidden;
  position: relative;
}
.h264-canvas {
  display: block;
  outline: none;
  max-width: 100%;
  max-height: 100%;
}
.h264-stage.interactive .h264-canvas {
  cursor: crosshair;
}
.h264-stage.is-original-scale {
  overflow: auto;
  align-items: flex-start;
  justify-content: flex-start;
  cursor: grab;
}
.h264-stage.is-original-scale .h264-canvas {
  max-width: none;
  max-height: none;
}
.h264-stage.is-original-scale.interactive .h264-canvas {
  cursor: crosshair;
}
.h264-stage.is-original-scale.is-panning {
  cursor: grabbing;
  user-select: none;
}
.h264-frozen-frame {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  object-fit: contain;
  pointer-events: none;
  z-index: 1;
}
</style>
