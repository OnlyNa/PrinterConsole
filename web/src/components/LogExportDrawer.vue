<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { NAlert, NButton, NDrawer, NDrawerContent, NEmpty, NProgress, NSpace, NSpin, useMessage } from 'naive-ui'
import { api, downloadFileWithProgress } from '../api/client'
import { useConsoleStore } from '../stores/console'
import type { DeviceLogFile } from '../types'

const store = useConsoleStore()
const message = useMessage()

const scope = ref<'full' | 'recent'>('full')
const loadingList = ref(false)
const logFiles = ref<DeviceLogFile[]>([])
const listError = ref('')

const exportingZip = ref(false)
const exportPct = ref(0)
const exportBytesText = ref('')
const downloadingPath = ref<string | null>(null)
const previewPath = ref('')
const previewText = ref('')
const previewTruncated = ref(false)
const previewLinesReturned = ref(0)
const loadingPreview = ref(false)

let listAbortController: AbortController | null = null
let previewAbortController: AbortController | null = null
let listRequestSeq = 0
let previewRequestSeq = 0

const devView = computed(() => store.logDrawerDevice)
const drawerWidth = computed(() => Math.min(560, Math.max(320, Math.floor(store.viewportWidth * 0.94))))

const remoteDataPath = computed(() => {
  const user = devView.value?.device.ssh_user?.trim()
  if (!user || user === 'root') {
    return user === 'root' ? '/root/printer_data' : '~/printer_data'
  }
  return `/home/${user}/printer_data`
})

const drawerVisible = computed({
  get: () => !!store.logDrawerDeviceId,
  set: (v: boolean) => {
    if (!v) store.logDrawerDeviceId = null
  },
})

function formatSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`
}

function resetPreviewState() {
  previewAbortController?.abort()
  previewAbortController = null
  previewRequestSeq++
  previewPath.value = ''
  previewText.value = ''
  previewTruncated.value = false
  previewLinesReturned.value = 0
  loadingPreview.value = false
}

async function fetchLogList() {
  const targetDeviceId = devView.value?.device.id
  if (!targetDeviceId) return
  listAbortController?.abort()
  const controller = new AbortController()
  listAbortController = controller
  const seq = ++listRequestSeq

  loadingList.value = true
  listError.value = ''
  try {
    const res = await api.listDeviceLogs(targetDeviceId, { signal: controller.signal })
    if (controller.signal.aborted || seq !== listRequestSeq || store.logDrawerDeviceId !== targetDeviceId) {
      return
    }
    logFiles.value = res.files ?? []
  } catch (err: any) {
    if (controller.signal.aborted || seq !== listRequestSeq) return
    listError.value = err?.message || '读取远端日志目录失败'
    logFiles.value = []
  } finally {
    if (seq === listRequestSeq) {
      loadingList.value = false
    }
  }
}

watch(
  () => store.logDrawerDeviceId,
  (id) => {
    listAbortController?.abort()
    listAbortController = null
    listRequestSeq++
    logFiles.value = []
    listError.value = ''
    resetPreviewState()
    exportingZip.value = false
    exportPct.value = 0
    exportBytesText.value = ''
    if (id) {
      fetchLogList()
    }
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  listAbortController?.abort()
  previewAbortController?.abort()
})

async function handleExportZip() {
  if (!devView.value || exportingZip.value) return
  exportingZip.value = true
  exportPct.value = 10
  exportBytesText.value = '正在向打印机打包 config 与 logs...'
  try {
    const url = api.exportDeviceLogsUrl(devView.value.device.id, scope.value)
    const fallback = `FibreTouch_Log_${devView.value.device.name}.zip`
    const savedName = await downloadFileWithProgress(url, fallback, (p) => {
      exportPct.value = Math.max(15, p.percent)
      exportBytesText.value =
        p.totalBytes > 0
          ? `已接收 ${formatSize(p.loadedBytes)} / ${formatSize(p.totalBytes)}`
          : `已接收 ${formatSize(p.loadedBytes)}...`
    })
    exportPct.value = 100
    message.success(`日志包已保存: ${savedName}`)
  } catch (err: any) {
    message.error(err?.message || '导出日志失败')
  } finally {
    exportingZip.value = false
  }
}

async function handleDownloadOne(relPath: string) {
  if (!devView.value || downloadingPath.value) return
  downloadingPath.value = relPath
  try {
    const url = api.downloadDeviceLogFileUrl(devView.value.device.id, relPath)
    const saved = await downloadFileWithProgress(url, relPath.split('/').pop() || 'printer.log')
    message.success(`已保存 ${saved}`)
  } catch (err: any) {
    message.error(err?.message || '下载日志文件失败')
  } finally {
    downloadingPath.value = null
  }
}

async function handlePreviewOne(relPath: string) {
  const targetDeviceId = devView.value?.device.id
  if (!targetDeviceId) return

  previewAbortController?.abort()
  const controller = new AbortController()
  previewAbortController = controller
  const seq = ++previewRequestSeq

  previewPath.value = relPath
  loadingPreview.value = true
  previewText.value = ''
  previewTruncated.value = false
  previewLinesReturned.value = 0

  try {
    const res = await api.previewDeviceLogFile(targetDeviceId, relPath, {
      tailLines: 180,
      maxBytes: 131072,
      signal: controller.signal,
    })
    if (
      controller.signal.aborted ||
      seq !== previewRequestSeq ||
      store.logDrawerDeviceId !== targetDeviceId ||
      res.device_id !== targetDeviceId ||
      res.path !== relPath
    ) {
      return
    }
    previewText.value = res.content || '(日志为空)'
    previewTruncated.value = Boolean(res.truncated)
    previewLinesReturned.value = res.lines_returned || 0
  } catch (err: any) {
    if (controller.signal.aborted || err?.name === 'AbortError' || seq !== previewRequestSeq) {
      return
    }
    previewText.value = `读取失败: ${err?.message || err}`
  } finally {
    if (seq === previewRequestSeq) {
      loadingPreview.value = false
    }
  }
}
</script>

<template>
  <NDrawer v-model:show="drawerVisible" :width="drawerWidth" placement="right">
    <NDrawerContent closable>
      <template #header>
        <div v-if="devView" class="head-wrap">
          <div class="head-title">上位机日志导出 — {{ devView.device.name }}</div>
          <div class="head-sub mono">{{ devView.device.host }} · {{ remoteDataPath }}</div>
        </div>
      </template>

      <div v-if="devView" class="drawer-body">
        <div class="scope-grid">
          <NButton
            class="scope-card"
            :type="scope === 'full' ? 'primary' : undefined"
            secondary
            @click="scope = 'full'"
          >
            <div class="scope-card-inner">
              <div class="scope-top">
                <b>完整诊断包（与上位机一致）</b>
                <span class="scope-badge">推荐</span>
              </div>
              <div class="scope-desc">包含 config/、全部 logs/（含历史轮转及 ai_errors）及 release_info.json</div>
            </div>
          </NButton>

          <NButton
            class="scope-card"
            :type="scope === 'recent' ? 'primary' : undefined"
            secondary
            @click="scope = 'recent'"
          >
            <div class="scope-card-inner">
              <div class="scope-top">
                <b>快速近期包</b>
                <span class="scope-badge ok">体积小</span>
              </div>
              <div class="scope-desc">包含 config/、当前活跃日志与 print_logs，跳过历史大体积轮转文件</div>
            </div>
          </NButton>
        </div>

        <div v-if="exportingZip" class="prog-box">
          <div class="prog-head">
            <span>正在当前页流式打包下载（无需弹出空白标签页）</span>
            <b class="mono">{{ exportPct }}%</b>
          </div>
          <NProgress type="line" :percentage="exportPct" :processing="true" :show-indicator="false" />
          <div class="prog-bytes mono">{{ exportBytesText }}</div>
        </div>

        <NSpace>
          <NButton type="primary" :loading="exportingZip" @click="handleExportZip">
            当前页打包并下载 ZIP
          </NButton>
          <NButton secondary :loading="loadingList" @click="fetchLogList">刷新文件列表</NButton>
        </NSpace>

        <NAlert v-if="listError" type="warning" size="small" :bordered="false">{{ listError }}</NAlert>

        <div class="section-label">远端日志文件列表 ({{ logFiles.length }})</div>
        <div v-if="loadingList" class="center-spin"><NSpin size="small" /></div>
        <NEmpty v-else-if="logFiles.length === 0" description="暂无可列出的日志文件（仍可直接点击上方按钮打包导出）" />
        <div v-else class="file-list">
          <div v-for="f in logFiles" :key="f.path" class="file-row">
            <div class="file-info">
              <span class="mono file-path" :title="f.path">{{ f.path }}</span>
              <span class="mono file-size">{{ formatSize(f.size) }}</span>
            </div>
            <NSpace size="small" style="flex-shrink: 0">
              <NButton size="tiny" quaternary @click="handlePreviewOne(f.path)">预览</NButton>
              <NButton
                size="tiny"
                secondary
                :loading="downloadingPath === f.path"
                @click="handleDownloadOne(f.path)"
              >
                下载
              </NButton>
            </NSpace>
          </div>
        </div>

        <div v-if="previewPath" class="preview-wrap">
          <div class="section-label mono">
            来源：{{ devView.device.name }} / {{ previewPath }}（仅预览末尾 {{ previewLinesReturned || 180 }} 行<span v-if="previewTruncated"> · 已截断</span>）
          </div>
          <div v-if="loadingPreview" class="center-spin"><NSpin size="small" /></div>
          <pre v-else class="preview-code mono">{{ previewText }}</pre>
        </div>
      </div>
    </NDrawerContent>
  </NDrawer>
</template>

<style scoped>
.head-wrap {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.head-title {
  font-size: 14px;
  font-weight: 600;
}
.head-sub {
  font-size: var(--pc-fs-meta);
  font-weight: 400;
  color: var(--pc-muted);
}
.drawer-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.scope-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 8px;
}
.scope-card {
  height: auto !important;
  padding: 10px !important;
  border-radius: 8px;
  text-align: left;
  white-space: normal;
  align-items: stretch;
}
.scope-card :deep(.n-button__content) {
  width: 100%;
  white-space: normal;
}
.scope-card-inner {
  width: 100%;
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.scope-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 12px;
}
.scope-badge {
  font-size: var(--pc-fs-meta);
  color: var(--pc-green);
}
.scope-desc {
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
  line-height: 1.45;
}
.prog-box {
  padding: 10px 12px;
  border-radius: 8px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.prog-head {
  display: flex;
  justify-content: space-between;
  font-size: 12px;
}
.prog-bytes {
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
}
.section-label {
  font-size: 12px;
  font-weight: 600;
  color: var(--pc-muted);
}
.center-spin {
  display: flex;
  justify-content: center;
  padding: 18px 0;
}
.file-list {
  max-height: 260px;
  overflow-y: auto;
  border: 1px solid var(--pc-border);
  border-radius: 8px;
  background: var(--pc-surface-alt);
}
.file-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 10px;
  border-bottom: 1px solid var(--pc-border);
}
.file-row:last-child {
  border-bottom: none;
}
.file-info {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
  flex: 1;
}
.file-path {
  font-size: 12px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.file-size {
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
  flex-shrink: 0;
}
.preview-wrap {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.preview-code {
  margin: 0;
  padding: 10px;
  border-radius: 8px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
  font-size: var(--pc-fs-meta);
  line-height: 1.5;
  max-height: 220px;
  overflow: auto;
  white-space: pre-wrap;
  word-break: break-all;
}
</style>
