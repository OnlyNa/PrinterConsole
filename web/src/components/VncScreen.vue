<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import RFB from '@novnc/novnc'
import { vncWsUrl } from '../api/client'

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
}>()

const stageRef = ref<HTMLElement | null>(null)
let rfb: RFB | null = null
let reconnectTimer: number | null = null
let reconnectAttempt = 0
let frameCheckTimer: number | null = null
let stageObserver: MutationObserver | null = null
let hasFirstFrame = false
let lastReportedW = 0
let lastReportedH = 0
let connectCount = 0
let connectStartMs = 0
let lastFirstFrameMs = 0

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
    if (connectStartMs > 0) {
      lastFirstFrameMs = Math.max(1, Date.now() - connectStartMs)
    }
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
    clearFrameWatchers()
    hasFirstFrame = false
    rfb = null
    if (!props.active) {
      emit('state', 'idle')
      return
    }
    const reason = e.detail?.reason || '连接已断开'
    if (props.autoReconnect && props.active) {
      reconnectAttempt += 1
      const base = Math.min(15000, 1000 * Math.pow(2, Math.min(reconnectAttempt, 4)))
      const jitter = Math.floor(Math.random() * 500)
      emit('state', 'reconnecting', `${reason}，${Math.round((base + jitter) / 1000)}s 后重连`)
      clearReconnectTimer()
      reconnectTimer = window.setTimeout(() => {
        if (props.active) openConnection()
      }, base + jitter)
    } else {
      emit('state', 'error', reason)
    }
  })
}

function connectNow() {
  reconnectAttempt = 0
  openConnection()
}

function disconnect() {
  reconnectAttempt = 0
  cleanupRfb()
  emit('state', 'idle')
}

function capturePngDataUrl(): string | null {
  const canvas = stageRef.value?.querySelector('canvas') as HTMLCanvasElement | null
  if (!canvas) return null
  return canvas.toDataURL('image/png')
}

function blurInput() {
  rfb?.blur()
}

function getMetrics() {
  return { connectCount, lastFirstFrameMs }
}

defineExpose({ connectNow, disconnect, capturePngDataUrl, blurInput, getMetrics })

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
  if (props.active) {
    connectNow()
  }
})

onBeforeUnmount(() => {
  disconnect()
})
</script>

<template>
  <div ref="stageRef" class="vnc-stage" :class="{ interactive: !viewOnly }" />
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
.vnc-stage.interactive {
  cursor: crosshair;
}
</style>
