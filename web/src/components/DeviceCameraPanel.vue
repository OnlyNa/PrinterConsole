<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { NSelect, useMessage } from 'naive-ui'
import { api, cameraSnapshotUrl, cameraStreamUrl, downloadFileWithProgress } from '../api/client'
import type { DeviceCamera, DeviceCamerasState, DeviceView } from '../types'

const SNAPSHOT_POLL_INTERVAL_MS = 1000

const props = defineProps<{
  devView: DeviceView
}>()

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
const streamNonce = ref(Date.now())
const snapshotNonce = ref(Date.now())
const imgLoaded = ref(false)
const imgError = ref(false)
const imgErrorText = ref('')
const naturalDims = ref<{ w: number; h: number } | null>(null)
const downloadingSnapshot = ref(false)

let snapshotTimer: number | null = null
let unmounted = false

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

const activeImgUrl = computed(() => {
  const cam = activeCamera.value
  if (!cam || paused.value) return ''
  const deviceId = props.devView.device.id
  if (viewMode.value === 'stream' && cam.has_stream) {
    return `${cameraStreamUrl(deviceId, cam.id)}&_t=${streamNonce.value}`
  }
  if (cam.has_snapshot) {
    return `${cameraSnapshotUrl(deviceId, cam.id)}&_t=${snapshotNonce.value}`
  }
  if (cam.has_stream) {
    return `${cameraStreamUrl(deviceId, cam.id)}&_t=${streamNonce.value}`
  }
  return ''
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

function stopSnapshotPolling() {
  if (snapshotTimer !== null) {
    window.clearInterval(snapshotTimer)
    snapshotTimer = null
  }
}

function startSnapshotPolling() {
  stopSnapshotPolling()
  if (viewMode.value !== 'snapshot' || paused.value || !activeCamera.value?.has_snapshot) {
    return
  }
  snapshotTimer = window.setInterval(() => {
    if (!paused.value && viewMode.value === 'snapshot') {
      snapshotNonce.value = Date.now()
    }
  }, SNAPSHOT_POLL_INTERVAL_MS)
}

async function loadCameras(showToast = false) {
  if (loading.value) return
  loading.value = true
  try {
    const res = await api.getDeviceCameras(props.devView.device.id)
    if (unmounted) return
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
    if (unmounted) return
    cameraState.value = {
      device_id: props.devView.device.id,
      reachable: false,
      error: err?.message || '获取摄像头配置失败',
      cameras: [],
    }
  } finally {
    loading.value = false
  }
}

function reconnectMedia() {
  imgLoaded.value = false
  imgError.value = false
  imgErrorText.value = ''
  naturalDims.value = null
  streamNonce.value = Date.now()
  snapshotNonce.value = Date.now()
  startSnapshotPolling()
}

function handleImgLoad(ev: Event) {
  const img = ev.target as HTMLImageElement | null
  imgLoaded.value = true
  imgError.value = false
  imgErrorText.value = ''
  if (img && img.naturalWidth > 0 && img.naturalHeight > 0) {
    naturalDims.value = { w: img.naturalWidth, h: img.naturalHeight }
  }
}

function handleImgError() {
  if (paused.value || !activeImgUrl.value) return
  imgLoaded.value = false
  imgError.value = true
  imgErrorText.value =
    viewMode.value === 'stream' ? '无法读取实时视频流，请检查摄像头服务或尝试抓拍模式' : '无法获取摄像头抓拍画面'
}

function switchViewMode(mode: 'stream' | 'snapshot') {
  if (viewMode.value === mode) return
  viewMode.value = mode
  reconnectMedia()
}

function togglePaused() {
  paused.value = !paused.value
  if (paused.value) {
    stopSnapshotPolling()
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

watch(selectedCameraId, () => {
  const cam = activeCamera.value
  if (cam) {
    if (!cam.has_stream && cam.has_snapshot) {
      viewMode.value = 'snapshot'
    } else if (cam.has_stream) {
      viewMode.value = 'stream'
    }
  }
  reconnectMedia()
})

watch(
  () => props.devView.device.id,
  () => {
    cameraState.value = null
    selectedCameraId.value = ''
    paused.value = false
    loadCameras(false)
  },
)

onMounted(() => {
  loadCameras(false)
})

onBeforeUnmount(() => {
  unmounted = true
  paused.value = true
  stopSnapshotPolling()
})
</script>

<template>
  <aside class="camera-panel" aria-label="机内摄像头监控面板">
    <div class="camera-head">
      <div class="camera-head-left">
        <span class="camera-dot" :class="statusBadge.cls" />
        <div class="pane-tabs" role="tablist" aria-label="右侧调试面板切换">
          <button type="button" role="tab" aria-selected="false" class="pane-tab" @click="emit('switch-mode', 'gcode')">
            G-code
          </button>
          <button type="button" role="tab" aria-selected="false" class="pane-tab" @click="emit('switch-mode', 'terminal')">
            SSH 终端
          </button>
          <button type="button" role="tab" aria-selected="true" class="pane-tab active">摄像头</button>
        </div>
        <span class="camera-state-pill" :class="statusBadge.cls">{{ statusBadge.label }}</span>
      </div>

      <div class="camera-head-actions">
        <button type="button" class="camera-icon-btn" title="刷新摄像头" :disabled="loading" @click="loadCameras(true)">
          刷新
        </button>
        <button
          v-if="activeCamera?.has_snapshot"
          type="button"
          class="camera-icon-btn"
          title="保存当前摄像头抓拍照片"
          :disabled="downloadingSnapshot"
          @click="handleSaveSnapshot"
        >
          拍照
        </button>
        <button type="button" class="camera-icon-btn" title="收起面板" @click="emit('close')">关闭</button>
      </div>
    </div>

    <div v-if="activeCamera" class="camera-controls">
      <div class="camera-controls-left">
        <NSelect
          v-if="cameras.length > 1"
          v-model:value="selectedCameraId"
          size="tiny"
          :options="cameraOptions"
          class="camera-select"
        />
        <span v-else class="camera-name truncate" :title="activeCamera.name">{{ activeCamera.name }}</span>
        <span v-if="activeCamera.location" class="camera-meta-chip">{{ activeCamera.location }}</span>
      </div>

      <div class="camera-controls-right">
        <div class="mode-switch" role="group" aria-label="画面模式">
          <button
            type="button"
            class="mode-btn"
            :class="{ active: viewMode === 'stream' }"
            :disabled="!activeCamera.has_stream"
            @click="switchViewMode('stream')"
          >
            实时流
          </button>
          <button
            type="button"
            class="mode-btn"
            :class="{ active: viewMode === 'snapshot' }"
            :disabled="!activeCamera.has_snapshot"
            @click="switchViewMode('snapshot')"
          >
            抓拍
          </button>
        </div>
        <button type="button" class="camera-icon-btn" @click="togglePaused">
          {{ paused ? '继续' : '暂停' }}
        </button>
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
        <button type="button" class="camera-retry-btn" @click="loadCameras(true)">重新探测</button>
      </div>

      <div v-else-if="paused" class="camera-empty">
        <span class="camera-empty-title">摄像头预览已暂停</span>
        <button type="button" class="camera-retry-btn" @click="togglePaused">恢复画面</button>
      </div>

      <template v-else>
        <img
          v-if="activeImgUrl"
          :src="activeImgUrl"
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
            <button type="button" class="camera-retry-btn" @click="reconnectMedia">重试连接</button>
            <button
              v-if="viewMode === 'stream' && activeCamera.has_snapshot"
              type="button"
              class="camera-retry-btn"
              @click="switchViewMode('snapshot')"
            >
              切换抓拍模式
            </button>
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
  padding: 8px 10px;
  border-bottom: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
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
