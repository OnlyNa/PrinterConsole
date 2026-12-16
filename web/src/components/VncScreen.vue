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
}>()

const stageRef = ref<HTMLElement | null>(null)
let rfb: RFB | null = null
let reconnectTimer: number | null = null
let reconnectAttempt = 0

function clearReconnectTimer() {
  if (reconnectTimer !== null) {
    clearTimeout(reconnectTimer)
    reconnectTimer = null
  }
}

function cleanupRfb() {
  clearReconnectTimer()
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
    const canvas = stageRef.value?.querySelector('canvas')
    if (canvas && canvas.width > 0 && canvas.height > 0) {
      emit('dimensions', canvas.width, canvas.height)
    }
  })

  instance.addEventListener('desktopname', (e: CustomEvent<{ name: string }>) => {
    if (rfb !== instance) return
    if (e.detail?.name) emit('desktop-name', e.detail.name)
  })

  instance.addEventListener('disconnect', (e: CustomEvent<{ clean: boolean; reason?: string }>) => {
    if (rfb !== instance) return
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

defineExpose({ connectNow, disconnect, capturePngDataUrl, blurInput })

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
