<script lang="ts">
// Module-level guards ensure at most one camera probe and one camera media
// connection are active at any time across device switches and remounts,
// preventing a failing/hanging device from saturating the browser's HTTP/1.1
// per-origin connection pool.
let globalProbeAbort: AbortController | null = null
let globalMediaStop: (() => void) | null = null
</script>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { NButton, NSelect, useMessage } from 'naive-ui'
import { api, cameraSnapshotUrl, cameraStreamUrl, downloadFileWithProgress } from '../api/client'
import { startMjpegStream } from '../utils/mjpegStream'
import type { DeviceCamera, DeviceCamerasState, DeviceView } from '../types'

const CAMERA_PROBE_TIMEOUT_MS = 8_000
const STREAM_CONNECT_TIMEOUT_MS = 10_000
const STREAM_IDLE_TIMEOUT_MS = 15_000
const SNAPSHOT_FETCH_TIMEOUT_MS = 6_000
const SNAPSHOT_POLL_INTERVAL_MS = 1_000

const props = withDefaults(
  defineProps<{
    devView: DeviceView
    showModeTabs?: boolean
  }>(),
  { showModeTabs: false },
)

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'switch-mode', mode: 'gcode' | 'terminal'): void
}>()

const message = useMessage()

const loading = ref(false)
const cameraState = ref<DeviceCamerasState | null>(null)
const selectedCameraId = ref<string>('')
const viewMode = ref<'stream' | 'snapshot'>('stream')
const paused = ref(false)
const frameObjectUrl = ref('')
const imgLoaded = ref(false)
const imgError = ref(false)
const imgErrorText = ref('')
const naturalDims = ref<{ w: number; h: number } | null>(null)
const downloadingSnapshot = ref(false)

let unmounted = false
let probeSeq = 0
let localProbeAbort: AbortController | null = null
let localMediaStop: (() => void) | null = null
let pendingRevokeUrl: string | null = null
let decodingFrame = false
let pendingBlob: Blob | null = null
let pausedByVisibility = false

const cameras = computed<DeviceCamera[]>(() => cameraState.value?.cameras ?? [])

const cameraOptions = computed(() =>
  cameras.value.map((cam) => ({
    label: cam.enabled ? cam.name : `${cam.name} (已禁用)`,
    value: cam.id,
  })),
)

const activeCamera = computed<DeviceCamera | null>(() => {
  if (cameras.value.length === 0) return null
  return (
    cameras.value.find((c) => c.id === selectedCameraId.value) ??
    cameras.value.find((c) => c.enabled) ??
    cameras.value[0] ??
    null
  )
})

const statusBadge = computed(() => {
  if (loading.value && !cameraState.value) {
    return { label: '探测中', cls: 'connecting' }
  }
  if (!cameraState.value) {
    return { label: '未就绪', cls: 'muted' }
  }
  if (cameraState.value.auth_required) {
    return { label: '需认证', cls: 'error' }
  }
  if (!cameraState.value.reachable) {
    return { label: '不可达', cls: 'error' }
  }
  if (!activeCamera.value) {
    return { label: '无摄像头', cls: 'muted' }
  }
  if (!activeCamera.value.enabled) {
    return { label: '已禁用', cls: 'muted' }
  }
  if (paused.value) {
    return { label: '已暂停', cls: 'muted' }
  }
  if (imgError.value) {
    return { label: '连接异常', cls: 'error' }
  }
  if (imgLoaded.value) {
    return { label: viewMode.value === 'stream' ? '实时流' : '抓拍中', cls: 'ready' }
  }
  return { label: '加载中', cls: 'connecting' }
})

const activeMediaUrl = computed(() => {
  const cam = activeCamera.value
  if (!cam || paused.value) return ''
  const deviceId = props.devView.device.id
  if (viewMode.value === 'stream' && cam.has_stream) {
    return cameraStreamUrl(deviceId, cam.id)
  }
  if (cam.has_snapshot) {
    return cameraSnapshotUrl(deviceId, cam.id)
  }
  if (cam.has_stream) {
    return cameraStreamUrl(deviceId, cam.id)
  }
  return ''
})

const effectiveMediaMode = computed<'stream' | 'snapshot' | null>(() => {
  const cam = activeCamera.value
  if (!cam || paused.value) return null
  if (viewMode.value === 'stream' && cam.has_stream) return 'stream'
  if (cam.has_snapshot) return 'snapshot'
  if (cam.has_stream) return 'stream'
  return null
})

const imgTransformStyle = computed(() => {
  const cam = activeCamera.value
  if (!cam) return {}
  const transforms: string[] = []
  if (cam.flip_horizontal) transforms.push('scaleX(-1)')
  if (cam.flip_vertical) transforms.push('scaleY(-1)')
  if (cam.rotation) transforms.push(`rotate(${cam.rotation}deg)`)
  if (transforms.length === 0) return {}
  return { transform: transforms.join(' ') }
})

function revokePendingUrl() {
  if (pendingRevokeUrl) {
    URL.revokeObjectURL(pendingRevokeUrl)
    pendingRevokeUrl = null
  }
}

function clearFrameUrl() {
  decodingFrame = false
  pendingBlob = null
  revokePendingUrl()
  if (frameObjectUrl.value) {
    URL.revokeObjectURL(frameObjectUrl.value)
    frameObjectUrl.value = ''
  }
}

function presentFrameBlob(blob: Blob) {
  if (unmounted) return
  // Coalesce incoming frames while the <img> element is still decoding the current one
  // so fast MJPEG streams do not churn ObjectURLs or queue abandoned JPEG decodes.
  if (decodingFrame) {
    pendingBlob = blob
    return
  }
  decodingFrame = true
  const nextUrl = URL.createObjectURL(blob)
  revokePendingUrl()
  if (frameObjectUrl.value) {
    pendingRevokeUrl = frameObjectUrl.value
  }
  frameObjectUrl.value = nextUrl
  imgError.value = false
  imgErrorText.value = ''
}

function flushPendingFrame() {
  decodingFrame = false
  if (pendingBlob && !unmounted && !paused.value) {
    const next = pendingBlob
    pendingBlob = null
    presentFrameBlob(next)
  } else {
    pendingBlob = null
  }
}

function abortProbe() {
  if (localProbeAbort) {
    const ctrl = localProbeAbort
    localProbeAbort = null
    if (globalProbeAbort === ctrl) globalProbeAbort = null
    ctrl.abort()
  }
}

function stopMedia(clearImage = false) {
  decodingFrame = false
  pendingBlob = null
  if (localMediaStop) {
    const stop = localMediaStop
    localMediaStop = null
    if (globalMediaStop === stop) globalMediaStop = null
    stop()
  }
  if (clearImage) {
    clearFrameUrl()
  }
}

function startSnapshotLoop(baseUrl: string): () => void {
  let stopped = false
  let pollTimer: number | null = null
  let fetchTimer: number | null = null
  let activeAbort: AbortController | null = null

  const clearTimers = () => {
    if (pollTimer !== null) {
      window.clearTimeout(pollTimer)
      pollTimer = null
    }
    if (fetchTimer !== null) {
      window.clearTimeout(fetchTimer)
      fetchTimer = null
    }
  }

  const scheduleNext = () => {
    if (stopped) return
    pollTimer = window.setTimeout(() => {
      pollTimer = null
      void fetchOnce()
    }, SNAPSHOT_POLL_INTERVAL_MS)
  }

  const fetchOnce = async () => {
    if (stopped) return
    const controller = new AbortController()
    activeAbort = controller
    let timedOut = false
    fetchTimer = window.setTimeout(() => {
      timedOut = true
      controller.abort()
    }, SNAPSHOT_FETCH_TIMEOUT_MS)

    try {
      const sep = baseUrl.includes('?') ? '&' : '?'
      const res = await fetch(`${baseUrl}${sep}_t=${Date.now()}`, {
        cache: 'no-store',
        signal: controller.signal,
      })
      if (stopped) return
      if (!res.ok) {
        imgLoaded.value = false
        imgError.value = true
        imgErrorText.value = `无法获取摄像头抓拍画面 (HTTP ${res.status})`
        scheduleNext()
        return
      }
      const blob = await res.blob()
      if (stopped) return
      if (blob.size > 0) {
        presentFrameBlob(blob)
      } else {
        imgLoaded.value = false
        imgError.value = true
        imgErrorText.value = '摄像头返回空抓拍画面'
      }
      scheduleNext()
    } catch (err: any) {
      if (stopped) return
      if (!timedOut && err?.name === 'AbortError') return
      imgLoaded.value = false
      imgError.value = true
      imgErrorText.value = timedOut ? '获取摄像头抓拍超时，请检查摄像头服务' : '无法获取摄像头抓拍画面'
      scheduleNext()
    } finally {
      if (fetchTimer !== null) {
        window.clearTimeout(fetchTimer)
        fetchTimer = null
      }
      if (activeAbort === controller) {
        activeAbort = null
      }
    }
  }

  void fetchOnce()

  return () => {
    if (stopped) return
    stopped = true
    clearTimers()
    if (activeAbort) {
      activeAbort.abort()
      activeAbort = null
    }
  }
}

async function loadCameras(showToast = false) {
  abortProbe()
  stopMedia(true)
  if (globalProbeAbort) {
    globalProbeAbort.abort()
    globalProbeAbort = null
  }
  if (globalMediaStop) {
    globalMediaStop()
    globalMediaStop = null
  }

  const seq = ++probeSeq
  const deviceId = props.devView.device.id
  const controller = new AbortController()
  localProbeAbort = controller
  globalProbeAbort = controller
  let timedOut = false
  const timeoutId = window.setTimeout(() => {
    timedOut = true
    controller.abort()
  }, CAMERA_PROBE_TIMEOUT_MS)

  loading.value = true
  try {
    const res = await api.getDeviceCameras(deviceId, { signal: controller.signal })
    if (unmounted || seq !== probeSeq) return
    cameraState.value = res
    if (res.cameras.length > 0) {
      const stillExists = res.cameras.some((c) => c.id === selectedCameraId.value)
      if (!stillExists) {
        const preferred = res.cameras.find((c) => c.enabled) ?? res.cameras[0]
        selectedCameraId.value = preferred.id
      }
      const cam = res.cameras.find((c) => c.id === selectedCameraId.value) ?? res.cameras[0]
      if (!cam.has_stream && cam.has_snapshot) {
        viewMode.value = 'snapshot'
      }
    }
    reconnectMedia()
    if (showToast) {
      message.success('已刷新摄像头列表')
    }
  } catch (err: any) {
    if (unmounted || seq !== probeSeq) return
    if (!timedOut && err?.name === 'AbortError') return
    cameraState.value = {
      device_id: deviceId,
      reachable: false,
      error: timedOut ? '探测摄像头超时，请检查设备网络或 Moonraker 服务' : err?.message || '获取摄像头配置失败',
      cameras: [],
    }
  } finally {
    window.clearTimeout(timeoutId)
    if (localProbeAbort === controller) localProbeAbort = null
    if (globalProbeAbort === controller) globalProbeAbort = null
    if (!unmounted && seq === probeSeq) {
      loading.value = false
    }
  }
}

function reconnectMedia() {
  stopMedia(true)
  if (globalMediaStop) {
    globalMediaStop()
    globalMediaStop = null
  }

  imgLoaded.value = false
  imgError.value = false
  imgErrorText.value = ''
  naturalDims.value = null

  const mode = effectiveMediaMode.value
  const url = activeMediaUrl.value
  if (!mode || !url || paused.value || unmounted || (typeof document !== 'undefined' && document.hidden)) {
    pausedByVisibility = typeof document !== 'undefined' && document.hidden && !paused.value && Boolean(mode && url)
    return
  }
  pausedByVisibility = false

  if (mode === 'stream') {
    const sep = url.includes('?') ? '&' : '?'
    const handle = startMjpegStream(`${url}${sep}_t=${Date.now()}`, {
      connectTimeoutMs: STREAM_CONNECT_TIMEOUT_MS,
      idleTimeoutMs: STREAM_IDLE_TIMEOUT_MS,
      onFrame: (blob) => {
        presentFrameBlob(blob)
      },
      onError: (msg) => {
        if (unmounted || paused.value) return
        imgLoaded.value = false
        imgError.value = true
        imgErrorText.value = msg
      },
    })
    localMediaStop = handle.stop
    globalMediaStop = handle.stop
    return
  }

  const stop = startSnapshotLoop(url)
  localMediaStop = stop
  globalMediaStop = stop
}

function handleImgLoad(ev: Event) {
  const img = ev.target as HTMLImageElement | null
  revokePendingUrl()
  imgLoaded.value = true
  imgError.value = false
  imgErrorText.value = ''
  if (img && img.naturalWidth > 0 && img.naturalHeight > 0) {
    naturalDims.value = { w: img.naturalWidth, h: img.naturalHeight }
  }
  flushPendingFrame()
}

function handleImgError() {
  revokePendingUrl()
  if (paused.value || !frameObjectUrl.value) {
    decodingFrame = false
    pendingBlob = null
    return
  }
  imgLoaded.value = false
  imgError.value = true
  imgErrorText.value =
    viewMode.value === 'stream' ? '无法解码摄像头实时画面，请尝试抓拍模式' : '无法解码摄像头抓拍画面'
  flushPendingFrame()
}

function switchViewMode(mode: 'stream' | 'snapshot') {
  if (viewMode.value === mode) return
  viewMode.value = mode
  reconnectMedia()
}

function togglePaused() {
  paused.value = !paused.value
  if (paused.value) {
    stopMedia(true)
  } else {
    reconnectMedia()
  }
}

async function handleSaveSnapshot() {
  const cam = activeCamera.value
  if (!cam || !cam.has_snapshot || downloadingSnapshot.value) return
  downloadingSnapshot.value = true
  try {
    const fallback = `${props.devView.device.name || props.devView.device.id}-${cam.name}-camera.jpg`
    const saved = await downloadFileWithProgress(
      cameraSnapshotUrl(props.devView.device.id, cam.id, true),
      fallback,
    )
    message.success(`已保存摄像头照片：${saved}`)
  } catch (err: any) {
    message.error(err?.message || '保存摄像头照片失败')
  } finally {
    downloadingSnapshot.value = false
  }
}

function handleCameraSelect(nextId: string) {
  if (!nextId || nextId === selectedCameraId.value) return
  selectedCameraId.value = nextId
  const cam = activeCamera.value
  if (cam) {
    if (!cam.has_stream && cam.has_snapshot) {
      viewMode.value = 'snapshot'
    } else if (cam.has_stream) {
      viewMode.value = 'stream'
    }
  }
  reconnectMedia()
}

watch(
  () => props.devView.device.id,
  () => {
    abortProbe()
    stopMedia(true)
    cameraState.value = null
    selectedCameraId.value = ''
    paused.value = false
    loadCameras(false)
  },
)

function handleVisibilityChange() {
  if (unmounted || paused.value) return
  if (document.hidden) {
    if (localMediaStop) {
      pausedByVisibility = true
      stopMedia(false)
    }
  } else if (pausedByVisibility) {
    pausedByVisibility = false
    reconnectMedia()
  }
}

onMounted(() => {
  document.addEventListener('visibilitychange', handleVisibilityChange)
  loadCameras(false)
})

onBeforeUnmount(() => {
  unmounted = true
  paused.value = true
  document.removeEventListener('visibilitychange', handleVisibilityChange)
  abortProbe()
  stopMedia(true)
})
</script>

<template>
  <aside class="camera-panel" aria-label="机内摄像头监控面板">
    <div class="camera-head">
      <div class="camera-head-left">
        <span class="camera-dot" :class="statusBadge.cls" />
        <div v-if="showModeTabs" class="pane-tabs" role="tablist" aria-label="右侧调试面板切换">
          <NButton size="tiny" quaternary role="tab" aria-selected="false" class="pane-tab" @click="emit('switch-mode', 'gcode')">
            G-code
          </NButton>
          <NButton size="tiny" quaternary role="tab" aria-selected="false" class="pane-tab" @click="emit('switch-mode', 'terminal')">
            SSH 终端
          </NButton>
          <NButton size="tiny" type="primary" secondary role="tab" aria-selected="true" class="pane-tab active">摄像头</NButton>
        </div>
        <span v-else class="panel-head-title">机内摄像头</span>
        <span
          class="pc-status-pill compact"
          :class="statusBadge.cls === 'ready' ? 'green' : statusBadge.cls === 'connecting' ? 'amber' : statusBadge.cls === 'error' ? 'red' : ''"
        >
          {{ statusBadge.label }}
        </span>
      </div>

      <div class="camera-head-actions">
        <NButton
          v-if="activeCamera?.has_snapshot"
          size="tiny"
          quaternary
          title="保存当前摄像头抓拍照片"
          :disabled="downloadingSnapshot"
          @click="handleSaveSnapshot"
        >
          保存照片
        </NButton>
        <NButton size="tiny" quaternary title="刷新摄像头" @click="loadCameras(true)">
          刷新
        </NButton>
        <NButton size="tiny" quaternary class="pc-icon-btn" aria-label="收起面板" title="收起面板" @click="emit('close')">✕</NButton>
      </div>
    </div>

    <div v-if="activeCamera" class="camera-controls">
      <div class="camera-controls-left">
        <NSelect
          v-if="cameras.length > 1"
          :value="selectedCameraId"
          size="tiny"
          :options="cameraOptions"
          class="camera-select"
          @update:value="handleCameraSelect"
        />
        <span v-else class="camera-name truncate" :title="activeCamera.name">{{ activeCamera.name }}</span>
        <span v-if="activeCamera.location" class="camera-meta-chip">{{ activeCamera.location }}</span>
      </div>

      <div class="camera-controls-right">
        <div class="pc-seg" role="group" aria-label="画面模式">
          <NButton
            size="tiny"
            :type="viewMode === 'stream' ? 'primary' : undefined"
            :secondary="viewMode === 'stream'"
            :quaternary="viewMode !== 'stream'"
            :aria-pressed="viewMode === 'stream'"
            :disabled="!activeCamera.has_stream"
            @click="switchViewMode('stream')"
          >
            实时流
          </NButton>
          <NButton
            size="tiny"
            :type="viewMode === 'snapshot' ? 'primary' : undefined"
            :secondary="viewMode === 'snapshot'"
            :quaternary="viewMode !== 'snapshot'"
            :aria-pressed="viewMode === 'snapshot'"
            :disabled="!activeCamera.has_snapshot"
            @click="switchViewMode('snapshot')"
          >
            定时抓拍
          </NButton>
        </div>
        <NButton
          size="tiny"
          :type="paused ? 'primary' : undefined"
          secondary
          :aria-pressed="paused"
          @click="togglePaused"
        >
          {{ paused ? '继续' : '暂停' }}
        </NButton>
      </div>
    </div>

    <div v-if="cameraState && (!cameraState.reachable || cameraState.auth_required || cameraState.error)" class="camera-banner err">
      <span class="truncate">{{ cameraState.error || 'Moonraker 连接异常' }}</span>
    </div>

    <div class="camera-stage">
      <div v-if="loading && !cameraState" class="camera-empty">
        <span class="camera-empty-title">正在探测机器内摄像头...</span>
        <span class="camera-empty-sub">通过 Moonraker 读取摄像头配置</span>
      </div>

      <div v-else-if="!activeCamera" class="camera-empty">
        <span class="camera-empty-title">未检测到可用摄像头</span>
        <span class="camera-empty-sub">
          请在打印机 Moonraker 中配置摄像头，或确认 `/webcam/` 服务已启动
        </span>
        <NButton size="small" secondary @click="loadCameras(true)">重新探测</NButton>
      </div>

      <div v-else-if="paused" class="camera-empty">
        <span class="camera-empty-title">摄像头预览已暂停</span>
        <NButton size="small" type="primary" secondary @click="togglePaused">恢复画面</NButton>
      </div>

      <template v-else>
        <img
          v-if="frameObjectUrl"
          :src="frameObjectUrl"
          :data-source-url="activeMediaUrl"
          :alt="activeCamera.name"
          class="camera-img"
          :class="{ 'is-hidden': imgError }"
          :style="imgTransformStyle"
          @load="handleImgLoad"
          @error="handleImgError"
        />

        <div v-if="!imgLoaded && !imgError" class="camera-overlay">
          <span>正在连接摄像头画面...</span>
        </div>

        <div v-if="imgError" class="camera-empty">
          <span class="camera-empty-title">摄像头画面加载失败</span>
          <span class="camera-empty-sub">{{ imgErrorText }}</span>
          <div class="camera-empty-actions">
            <NButton size="small" secondary @click="reconnectMedia">重试连接</NButton>
            <NButton
              v-if="viewMode === 'stream' && activeCamera.has_snapshot"
              size="small"
              secondary
              @click="switchViewMode('snapshot')"
            >
              切换抓拍模式
            </NButton>
          </div>
        </div>
      </template>
    </div>

    <div class="camera-foot">
      <span v-if="naturalDims" class="mono">{{ naturalDims.w }}×{{ naturalDims.h }}</span>
      <span v-if="activeCamera?.service">{{ activeCamera.service }}</span>
      <span v-if="activeCamera?.target_fps">{{ activeCamera.target_fps }} FPS</span>
      <span v-if="activeCamera?.source_url" class="mono truncate" :title="activeCamera.source_url">
        {{ activeCamera.source_url }}
      </span>
    </div>
  </aside>
</template>

<style scoped>
.camera-panel {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
  border: 1px solid var(--pc-border);
  border-radius: 10px;
  background: var(--pc-surface);
  overflow: hidden;
}

.camera-head {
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

.panel-head-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--pc-text);
  white-space: nowrap;
}

.mode-seg-btn {
  min-block-size: 20px;
  padding: 0 7px;
  font-size: 11px;
}

.camera-head-left {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.camera-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  flex-shrink: 0;
  background: var(--pc-muted);
}
.camera-dot.ready {
  background: var(--pc-green);
}
.camera-dot.connecting {
  background: var(--pc-amber);
}
.camera-dot.error {
  background: var(--pc-red);
}

.pane-tabs {
  display: inline-flex;
  align-items: center;
  padding: 2px;
  border-radius: 7px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  gap: 2px;
  flex-shrink: 0;
}
.pane-tab {
  height: 22px;
  padding: 0 8px;
  border: none;
  border-radius: 5px;
  background: transparent;
  color: var(--pc-muted);
  font-size: 11px;
  font-weight: 500;
  cursor: pointer;
}
.pane-tab:hover {
  color: var(--pc-text);
}
.pane-tab.active {
  background: var(--pc-surface-alt);
  color: var(--pc-green);
  font-weight: 600;
}

.camera-state-pill {
  padding: 1px 7px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 500;
  border: 1px solid var(--pc-border);
  color: var(--pc-muted);
  white-space: nowrap;
}
.camera-state-pill.ready {
  color: var(--pc-green);
  border-color: rgba(16, 185, 129, 0.35);
  background: rgba(16, 185, 129, 0.1);
}
.camera-state-pill.connecting {
  color: var(--pc-amber);
  border-color: rgba(245, 158, 11, 0.35);
  background: rgba(245, 158, 11, 0.1);
}
.camera-state-pill.error {
  color: var(--pc-red);
  border-color: rgba(248, 113, 113, 0.35);
  background: rgba(248, 113, 113, 0.1);
}

.camera-head-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}

.camera-icon-btn {
  height: 24px;
  padding: 0 8px;
  border-radius: 6px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  color: var(--pc-text);
  font-size: 11px;
  cursor: pointer;
}
.camera-icon-btn:hover:not(:disabled) {
  background: var(--pc-hover);
  border-color: var(--pc-border-strong);
}
.camera-icon-btn:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}

.camera-controls {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 10px;
  border-bottom: 1px solid var(--pc-border);
  background: var(--pc-surface);
}

.camera-controls-left,
.camera-controls-right {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.camera-select {
  width: 140px;
}

.camera-name {
  font-size: 12px;
  font-weight: 600;
  color: var(--pc-text);
}

.camera-meta-chip {
  padding: 1px 6px;
  border-radius: 4px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
  font-size: 11px;
  color: var(--pc-muted);
}

.mode-switch {
  display: inline-flex;
  padding: 2px;
  border-radius: 6px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  gap: 2px;
}

.mode-btn {
  height: 20px;
  padding: 0 7px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: var(--pc-muted);
  font-size: 11px;
  cursor: pointer;
}
.mode-btn.active {
  background: var(--pc-surface);
  color: var(--pc-text);
  font-weight: 600;
}
.mode-btn:disabled {
  opacity: 0.4;
  cursor: not-allowed;
}

.camera-banner {
  flex-shrink: 0;
  padding: 6px 10px;
  font-size: 11px;
  border-bottom: 1px solid var(--pc-border);
}
.camera-banner.err {
  background: rgba(248, 113, 113, 0.12);
  color: var(--pc-red);
}

.camera-stage {
  position: relative;
  flex: 1;
  min-height: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  background: #090b10;
  overflow: hidden;
}

.camera-img {
  max-width: 100%;
  max-height: 100%;
  width: 100%;
  height: 100%;
  object-fit: contain;
  display: block;
}
.camera-img.is-hidden {
  display: none;
}

.camera-overlay {
  position: absolute;
  inset: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  font-size: 12px;
  color: var(--pc-muted);
  background: rgba(9, 11, 16, 0.72);
}

.camera-empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  text-align: center;
  padding: 20px;
  gap: 8px;
}
.camera-empty-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--pc-text);
}
.camera-empty-sub {
  font-size: 12px;
  color: var(--pc-muted);
  max-width: 280px;
  line-height: 1.5;
}
.camera-empty-actions {
  display: flex;
  gap: 8px;
  margin-top: 4px;
}
.camera-retry-btn {
  height: 26px;
  padding: 0 12px;
  border-radius: 6px;
  border: 1px solid var(--pc-border-strong);
  background: var(--pc-surface-alt);
  color: var(--pc-text);
  font-size: 12px;
  cursor: pointer;
}
.camera-retry-btn:hover {
  background: var(--pc-hover);
}

.camera-foot {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 6px 10px;
  border-top: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  font-size: 11px;
  color: var(--pc-muted);
  min-width: 0;
}
</style>
