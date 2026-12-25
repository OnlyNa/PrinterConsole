<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { NButton, NCheckbox, NDropdown, NInput, NPopover, NProgress, NSpace, NSpin, NTag, NTooltip, useMessage } from 'naive-ui'
import type { DropdownOption } from 'naive-ui'
import VncScreen, { RECONNECT_TIER_BRIEF_SEC, RECONNECT_TIER_LONG_SEC, RECONNECT_TIER_MEDIUM_SEC } from './VncScreen.vue'
import { useConsoleStore } from '../stores/console'
import { formatPrintJobSummary, getDeviceStatusMeta } from '../utils/statusMeta'
import type { Device, DeviceView, ReconnectMeta } from '../types'

const store = useConsoleStore()
const message = useMessage()

const props = defineProps<{
  view: DeviceView
  sessionId: string
  streamActive: boolean
  cols?: 1 | 2 | 3 | 4
  selectable?: boolean
  selected?: boolean
}>()

const cardCols = computed<1 | 2 | 3 | 4>(() => props.cols ?? store.effectiveGridCols ?? 2)

const emit = defineEmits<{
  (e: 'connect', id: string): void
  (e: 'disconnect', id: string): void
  (e: 'open-control', id: string, requestControl?: boolean): void
  (e: 'revoke-control', id: string): void
  (e: 'takeover-control', id: string): void
  (e: 'confirm-hostkey', view: DeviceView): void
  (e: 'install-vnc', id: string, sudoPassword: string): void
  (e: 'open-settings'): void
  (e: 'move-group', view: DeviceView): void
  (e: 'edit', dev: Device): void
  (e: 'delete', view: DeviceView): void
  (e: 'update:selected', checked: boolean): void
}>()

const vncRef = ref<InstanceType<typeof VncScreen> | null>(null)
const localState = ref<'idle' | 'connecting' | 'connected' | 'reconnecting' | 'error'>('idle')
const hasFirstFrame = ref(false)
const localDetail = ref('')
const reconnectMeta = ref<ReconnectMeta | null>(null)
const diagRunning = ref(false)
const diagMessage = ref('')
const dims = ref<{ w: number; h: number } | null>(null)
const showInlineInstall = ref(false)
const inlineSudoPassword = ref('')
const submittingInstall = ref(false)
const renameOpen = ref(false)
const renameDraft = ref('')
const renaming = ref(false)

const isSameAsHost = computed(
  () => props.view.device.name.trim() === props.view.device.host.trim(),
)

const isDuplicateName = computed(() =>
  store.duplicateNameSet.has(props.view.device.name.trim().toLowerCase()),
)

function openInlineRename() {
  renameDraft.value = props.view.device.name
  renameOpen.value = true
}

async function submitInlineRename() {
  const next = renameDraft.value.trim()
  if (!next || next === props.view.device.name) {
    renameOpen.value = false
    return
  }
  renaming.value = true
  try {
    await store.renameDevice(props.view.device.id, next)
    renameOpen.value = false
    message.success(`已重命名为 ${next}`)
  } catch (err: any) {
    message.error(err?.message || '重命名失败')
  } finally {
    renaming.value = false
  }
}

watch(
  () => props.view.status.vnc_state,
  (state) => {
    if (state !== 'VNC_NOT_INSTALLED') {
      showInlineInstall.value = false
      submittingInstall.value = false
    }
    if (state === 'VNC_READY' && props.streamActive && localState.value !== 'connected') {
      vncRef.value?.connectNow()
    }
  },
)

const isInstallingVnc = computed(() => props.view.status.vnc_state === 'VNC_INSTALLING')
const installPlaceholder = computed(() =>
  store.defaultCredentials?.has_password && store.defaultCredentials?.use_as_sudo
    ? '已启用全局默认密码，同密码或免密可留空直装'
    : '远端 sudo 密码（NOPASSWD 可留空）',
)

function openInlineInstall() {
  inlineSudoPassword.value = ''
  showInlineInstall.value = true
}

function submitInlineInstall() {
  submittingInstall.value = true
  const pw = inlineSudoPassword.value
  inlineSudoPassword.value = ''
  showInlineInstall.value = false
  emit('install-vnc', props.view.device.id, pw)
}

const BLOCKING_STATUSES = new Set([
  'OFFLINE',
  'AUTH_FAILED',
  'HOST_KEY_UNTRUSTED',
  'HOST_KEY_MISMATCH',
  'IDENTITY_CONFLICT',
  'PORT_CONFLICT',
  'ERROR',
  'VNC_NOT_INSTALLED',
])

const isBlocked = computed(
  () =>
    localState.value === 'error' ||
    Boolean(props.view.status.host_key_challenge) ||
    BLOCKING_STATUSES.has(props.view.status.summary_status),
)

const isManualDisconnected = computed(() => store.isManualDisconnected(props.view.device.id))
const autoStreamTarget = computed(() => store.isAutoStreamTarget(props.view))

const isReconnectingStage = computed(
  () =>
    props.streamActive &&
    !isBlocked.value &&
    !isInstallingVnc.value &&
    !showInlineInstall.value &&
    (localState.value === 'reconnecting' || Boolean(reconnectMeta.value?.paused)),
)

const reconnectTier = computed<'brief' | 'medium' | 'detailed' | 'actionable'>(() => {
  const m = reconnectMeta.value
  if (!m) return 'medium'
  if (m.paused || m.elapsedSec >= RECONNECT_TIER_LONG_SEC) return 'actionable'
  if (m.elapsedSec >= RECONNECT_TIER_MEDIUM_SEC) return 'detailed'
  if (m.elapsedSec >= RECONNECT_TIER_BRIEF_SEC) return 'medium'
  return 'brief'
})

const isConnectingStage = computed(() => {
  if (isBlocked.value || isInstallingVnc.value || showInlineInstall.value || isReconnectingStage.value) return false
  if (props.streamActive && (localState.value !== 'connected' || !hasFirstFrame.value)) return true
  if (!props.streamActive && autoStreamTarget.value) return true
  return false
})

const statusColor = computed(() => {
  if (localState.value === 'connected' && hasFirstFrame.value) return 'var(--pc-green)'
  if (isConnectingStage.value) {
    if (props.view.status.summary_status === 'VNC_READY' || props.view.status.summary_status === 'SSH_CONNECTED') {
      return 'var(--pc-blue)'
    }
    return 'var(--pc-amber)'
  }
  return getDeviceStatusMeta(props.view.status.summary_status).color
})

const statusLabel = computed(() => {
  if (localState.value === 'connected' && hasFirstFrame.value) return '实时画面'
  if (localState.value === 'connected' && !hasFirstFrame.value) return '正在同步首帧画面...'
  if (localState.value === 'reconnecting') return '画面重连中...'
  if (props.streamActive && (localState.value === 'connecting' || localState.value === 'idle')) {
    return '正在加载实时画面...'
  }
  if (isConnectingStage.value) {
    const autoMap: Record<string, string> = {
      UNKNOWN: '正在自动连接...',
      ONLINE: '正在准备连接...',
      CONNECTING: 'SSH 握手中...',
      SSH_CONNECTED: '正在验证会话...',
      VNC_STARTING: '正在启动屏幕服务...',
      VNC_READY: '正在接入屏幕画面...',
      STREAMING: '正在加载实时画面...',
      RECONNECTING: '正在自动重连...',
    }
    return autoMap[props.view.status.summary_status] || '正在自动连接...'
  }
  if (isManualDisconnected.value && !props.streamActive && !isBlocked.value) {
    return props.view.status.vnc_state === 'VNC_READY' ? '已手动断开（服务就绪）' : '已手动断开'
  }
  if (props.view.status.summary_status === 'STREAMING') {
    return '后台推流中（未出画）'
  }
  return getDeviceStatusMeta(props.view.status.summary_status).label
})

const connectingHint = computed(() => {
  if (localState.value === 'connected' && !hasFirstFrame.value) return '已建立 RFB 会话，等待首帧渲染'
  if (props.streamActive) return '正在同步首帧画面'
  return '已开启自动连屏，正在建立远端会话'
})

function onScreenState(val: 'idle' | 'connecting' | 'connected' | 'reconnecting' | 'error', detail?: string) {
  localState.value = val
  localDetail.value = detail || ''
  if (val !== 'connected') {
    hasFirstFrame.value = false
  }
  if (val === 'connected') {
    store.setLocalStreamState(props.view.device.id, hasFirstFrame.value ? 'live_frame' : 'handshake')
  } else if (val === 'connecting') {
    store.setLocalStreamState(props.view.device.id, 'connecting')
  } else if (val === 'reconnecting') {
    store.setLocalStreamState(props.view.device.id, 'reconnecting')
  } else if (val === 'error') {
    store.setLocalStreamState(props.view.device.id, 'error')
  } else {
    store.setLocalStreamState(props.view.device.id, 'disconnected')
  }
}

function onFirstFrame(w: number, h: number) {
  hasFirstFrame.value = true
  reconnectMeta.value = null
  diagMessage.value = ''
  dims.value = { w, h }
  store.setLocalStreamState(props.view.device.id, 'live_frame')
}

async function runDiagnostic() {
  diagRunning.value = true
  try {
    const res = await store.testDevice(props.view.device.id)
    diagMessage.value = res.ok
      ? `诊断通过 (${res.status.summary_status})`
      : res.error || res.status.last_error || '远端暂不可达'
  } catch (err: any) {
    diagMessage.value = err?.message || '诊断请求失败'
  } finally {
    diagRunning.value = false
  }
}

function onDims(w: number, h: number) {
  dims.value = { w, h }
}

watch(
  () => props.streamActive,
  (active) => {
    if (!active) {
      hasFirstFrame.value = false
      localState.value = 'idle'
      store.setLocalStreamState(props.view.device.id, 'disconnected')
    }
  },
)

onBeforeUnmount(() => {
  store.setLocalStreamState(props.view.device.id, 'disconnected')
})

const printJobMeta = computed(() => formatPrintJobSummary(props.view.status.print_job))

const firmwareBadge = computed(() => {
  const entry = store.activeFirmwareDeviceMap[props.view.device.id]
  if (!entry) return null
  const { row, taskId } = entry
  if (row.state === 'waiting') {
    return { taskId, label: '待确认重启', detail: row.message || '等待确认重启', tone: 'warning' as const }
  }
  if (row.state === 'unknown') {
    return { taskId, label: '升级待核实', detail: row.message || '升级状态待核实', tone: 'warning' as const }
  }
  if (row.state === 'queued') {
    return { taskId, label: '排队升级', detail: row.message || '等待开始升级', tone: 'info' as const }
  }
  return {
    taskId,
    label: cardCols.value <= 2 ? `升级中 ${row.progress}%` : `${row.progress}%`,
    detail: `${row.message || '正在升级'} (${row.progress}%)`,
    tone: 'info' as const,
  }
})

const moreMenuOptions = computed<DropdownOption[]>(() => {
  const opts: DropdownOption[] = []
  if (props.view.status.control_mode === 'AI_CONTROL') {
    opts.push({ label: '停止 AI 控制', key: 'revoke_ai' })
    opts.push({ label: '人工接管控制', key: 'takeover' })
    opts.push({ type: 'divider', key: 'div-ai' })
  }
  opts.push({ label: '日志导出中心', key: 'logs' })
  if (props.streamActive) {
    opts.push({ label: '断开预览流', key: 'disconnect' })
  } else if (!isConnectingStage.value && !isInstallingVnc.value) {
    opts.push({ label: '连接实体屏幕', key: 'connect' })
  }
  opts.push({ label: '快速重命名', key: 'rename' })
  opts.push({ label: '移动分组', key: 'move_group' })
  opts.push({ label: '编辑设备', key: 'edit' })
  opts.push({ type: 'divider', key: 'div-danger' })
  opts.push({ label: '删除设备', key: 'delete', props: { style: 'color: var(--pc-red)' } })
  return opts
})

function handleCardDblClick(e: MouseEvent) {
  const target = e.target as HTMLElement | null
  if (
    target?.closest(
      'button, a, input, textarea, select, label, .n-checkbox, .n-popover, .n-dropdown-menu, .inline-panel, .card-select-wrap',
    )
  ) {
    return
  }
  emit('open-control', props.view.device.id, false)
}

function handleMoreAction(key: string) {
  switch (key) {
    case 'revoke_ai':
      emit('revoke-control', props.view.device.id)
      break
    case 'takeover':
      emit('takeover-control', props.view.device.id)
      break
    case 'logs':
      store.logDrawerDeviceId = props.view.device.id
      break
    case 'disconnect':
      emit('disconnect', props.view.device.id)
      break
    case 'connect':
      emit('connect', props.view.device.id)
      break
    case 'rename':
      openInlineRename()
      break
    case 'move_group':
      emit('move-group', props.view)
      break
    case 'edit':
      emit('edit', props.view.device)
      break
    case 'delete':
      emit('delete', props.view)
      break
  }
}
</script>

<template>
  <article class="printer-card" :class="`cols-${cardCols}`" @dblclick="handleCardDblClick">
    <header class="card-header">
      <div class="card-title-row">
        <span v-if="selectable" class="card-select-wrap" @click.stop>
          <NCheckbox :checked="!!selected" @update:checked="(v: boolean) => emit('update:selected', v)" />
        </span>
        <span class="status-dot" :style="{ backgroundColor: statusColor }" />
        <NPopover v-model:show="renameOpen" trigger="manual" placement="bottom-start">
          <template #trigger>
            <button
              type="button"
              class="device-name-wrap"
              :title="`${view.device.name}${dims ? ` (${dims.w}×${dims.h})` : ''} · 点击重命名`"
              :aria-label="`重命名设备 ${view.device.name}`"
              @click.stop="openInlineRename"
            >
              <span class="device-name">{{ view.device.name }}</span>
              <svg class="rename-hint-icon" width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
                <path d="M12 20h9" />
                <path d="M16.5 3.5a2.12 2.12 0 1 1 3 3L7 19l-4 1 1-4Z" />
              </svg>
              <span v-if="isDuplicateName" class="dup-name-tag">重名</span>
            </button>
          </template>
          <div class="rename-pop" @click.stop>
            <NInput
              v-model:value="renameDraft"
              size="tiny"
              placeholder="如：东区 03 号机"
              @keydown.enter.prevent="submitInlineRename"
            />
            <NButton size="tiny" type="primary" :loading="renaming" @click="submitInlineRename">保存</NButton>
            <NButton size="tiny" quaternary @click="renameOpen = false">取消</NButton>
          </div>
        </NPopover>
        <span v-if="cardCols <= 3 && !isSameAsHost" class="device-host mono">{{ view.device.host }}</span>
        <span v-if="dims && cardCols <= 2" class="device-dims mono">{{ dims.w }}×{{ dims.h }}</span>
      </div>

      <div class="card-actions">
        <NTooltip v-if="firmwareBadge" trigger="hover">
          <template #trigger>
            <button
              type="button"
              class="hdr-pill fw-card-pill"
              :class="firmwareBadge.tone === 'warning' ? 'fw-card-warn' : 'fw-card-run'"
              @click.stop="store.openFirmwareHistory(firmwareBadge.taskId)"
            >
              {{ firmwareBadge.label }}
            </button>
          </template>
          {{ firmwareBadge.detail }} · 点击查看升级详情
        </NTooltip>
        <NTag v-if="view.status.identity_conflict" size="tiny" type="error" :bordered="false">冲突</NTag>
        <NTag v-if="view.status.control_mode === 'AI_CONTROL'" size="tiny" type="warning" :bordered="false">
          {{ cardCols <= 2 ? 'AI 控制中' : 'AI' }}
        </NTag>
        <NTag v-else-if="store.isMyControl(view.status) && cardCols <= 3" size="tiny" type="success" :bordered="false">
          {{ cardCols <= 2 ? '你正在控制' : '已控' }}
        </NTag>
        <NTag v-else-if="view.status.control_mode === 'WEB_CONTROL' && cardCols <= 3" size="tiny" type="info" :bordered="false">
          {{ cardCols <= 2 ? '他人控制中' : '他控' }}
        </NTag>

        <template v-if="view.status.control_mode === 'AI_CONTROL' && cardCols <= 2">
          <button
            type="button"
            class="hdr-pill"
            @click="emit('revoke-control', view.device.id)"
          >
            停止 AI 控制
          </button>
          <button
            type="button"
            class="hdr-pill danger"
            @click="emit('takeover-control', view.device.id)"
          >
            人工接管
          </button>
        </template>

        <NTooltip v-if="cardCols <= 3" trigger="hover">
          <template #trigger>
            <button type="button" class="hdr-pill" @click="store.logDrawerDeviceId = view.device.id">
              <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" />
                <polyline points="14 2 14 8 20 8" />
                <line x1="16" y1="13" x2="8" y2="13" />
                <line x1="16" y1="17" x2="8" y2="17" />
              </svg>
              <span>日志</span>
            </button>
          </template>
          打开日志导出面板
        </NTooltip>

        <template v-if="cardCols <= 2">
          <button
            v-if="!streamActive && !isConnectingStage && !isInstallingVnc"
            type="button"
            class="hdr-pill"
            @click="emit('connect', view.device.id)"
          >
            <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <polygon points="5 3 19 12 5 21 5 3" />
            </svg>
            <span>连接</span>
          </button>
          <button
            v-else-if="streamActive"
            type="button"
            class="hdr-pill muted-pill"
            @click="emit('disconnect', view.device.id)"
          >
            <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
              <path d="M18.36 6.64a9 9 0 1 1-12.73 0" />
              <line x1="12" y1="2" x2="12" y2="12" />
            </svg>
            <span>断开</span>
          </button>
        </template>

        <button type="button" class="hdr-pill accent" @click="emit('open-control', view.device.id, true)">
          <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <circle cx="12" cy="12" r="9" />
            <circle cx="12" cy="12" r="3" />
          </svg>
          <span>控制</span>
        </button>

        <NDropdown trigger="click" :options="moreMenuOptions" @select="(k) => handleMoreAction(String(k))">
          <button type="button" class="hdr-pill more-pill" title="更多操作" @click.stop>
            <span>更多 ▾</span>
          </button>
        </NDropdown>
      </div>
    </header>

    <div class="screen-box" title="双击打开单设备页面">
      <VncScreen
        v-if="streamActive"
        ref="vncRef"
        :device-id="view.device.id"
        :session-id="sessionId"
        :active="streamActive"
        :view-only="true"
        :scale-viewport="true"
        :quality-level="2"
        :compression-level="6"
        @state="onScreenState"
        @dimensions="onDims"
        @first-frame="onFirstFrame"
        @reconnect-meta="(m) => (reconnectMeta = m)"
      />

      <div v-if="isReconnectingStage && reconnectTier === 'brief'" class="brief-stale-badge">
        非实时 · 后台恢复中
      </div>

      <Transition name="overlay-fade">
        <div
          v-if="!streamActive || ((localState !== 'connected' || !hasFirstFrame) && !(isReconnectingStage && reconnectTier === 'brief'))"
          class="screen-overlay"
          :class="{ 'is-translucent': isReconnectingStage && reconnectTier === 'medium' }"
        >
          <template v-if="isInstallingVnc">
            <div class="overlay-badge">
              <span class="status-dot" :style="{ backgroundColor: statusColor }" />
              <span>{{ statusLabel }}</span>
            </div>
            <div class="inline-panel" @dblclick.stop>
              <div class="inline-prog-head">
                <span>本机后台安装中（不阻塞其他设备）</span>
                <b class="mono">{{ view.status.install_progress || 10 }}%</b>
              </div>
              <NProgress
                type="line"
                :percentage="view.status.install_progress || 10"
                :processing="true"
                :height="8"
                status="warning"
                :show-indicator="false"
              />
              <div class="inline-install-msg mono">
                {{ view.status.install_message || '正在后台执行 apt-get install -y x11vnc...' }}
              </div>
            </div>
          </template>

          <template v-else-if="showInlineInstall">
            <div class="overlay-badge">
              <span class="status-dot" :style="{ backgroundColor: statusColor }" />
              <span>{{ statusLabel }}</span>
            </div>
            <div class="inline-panel" @dblclick.stop>
              <div class="inline-install-hint">
                授权执行 <code>apt-get install -y x11vnc</code>（不写入 systemd 自启）
              </div>
              <NInput
                v-model:value="inlineSudoPassword"
                size="small"
                type="password"
                show-password-on="click"
                :placeholder="installPlaceholder"
                @keyup.enter="submitInlineInstall"
              />
              <NSpace justify="end" size="small">
                <NButton size="tiny" quaternary @click="showInlineInstall = false">取消</NButton>
                <NButton size="tiny" type="primary" :loading="submittingInstall" @click="submitInlineInstall">
                  开始安装并连接
                </NButton>
              </NSpace>
            </div>
          </template>

          <template v-else-if="isReconnectingStage">
            <div class="connecting-stage">
              <NSpin v-if="!reconnectMeta?.paused" size="small" />
              <div class="overlay-badge">
                <span class="status-dot" :class="{ 'pulse-dot': !reconnectMeta?.paused }" :style="{ backgroundColor: statusColor }" />
                <span>{{ reconnectMeta?.paused ? '已停止自动重连' : '画面已中断，正在重连' }}</span>
              </div>
              <p v-if="reconnectTier === 'detailed' || reconnectTier === 'actionable'" class="connecting-hint">
                {{ reconnectMeta?.reason || localDetail || '连接已中断' }} · 已等待 {{ reconnectMeta?.elapsedSec ?? 0 }}s
                <template v-if="reconnectMeta && !reconnectMeta.paused">
                  · 第 {{ reconnectMeta.attempt }} 次 · {{ reconnectMeta.nextRetryInSec }}s 后重试
                </template>
              </p>
              <p v-if="diagMessage" class="overlay-err">{{ diagMessage }}</p>
              <div v-if="reconnectTier === 'actionable'" class="overlay-actions" @dblclick.stop>
                <NButton size="small" type="primary" @click.stop="vncRef?.connectNow()">立即重连</NButton>
                <NButton size="small" secondary :loading="diagRunning" @click.stop="runDiagnostic">查看诊断</NButton>
                <NButton
                  v-if="!reconnectMeta?.paused"
                  size="small"
                  quaternary
                  @click.stop="vncRef?.stopRetry()"
                >
                  停止重试
                </NButton>
              </div>
            </div>
          </template>

          <template v-else-if="isConnectingStage">
            <div class="connecting-stage">
              <NSpin size="small" />
              <div class="overlay-badge">
                <span class="status-dot pulse-dot" :style="{ backgroundColor: statusColor }" />
                <span>{{ statusLabel }}</span>
              </div>
              <p class="connecting-hint">{{ connectingHint }}</p>
            </div>
          </template>

          <template v-else>
            <div class="overlay-badge">
              <span class="status-dot" :style="{ backgroundColor: statusColor }" />
              <span>{{ statusLabel }}</span>
            </div>

            <p v-if="localDetail || view.status.conflict_reason || view.status.last_error" class="overlay-err">
              {{ localDetail || view.status.conflict_reason || view.status.last_error }}
            </p>

            <div class="overlay-actions">
              <NButton
                v-if="view.status.host_key_challenge"
                size="small"
                type="primary"
                @click="emit('confirm-hostkey', view)"
              >
                确认 SSH 主机指纹
              </NButton>
              <NButton
                v-else-if="view.status.vnc_state === 'VNC_NOT_INSTALLED'"
                size="small"
                type="primary"
                @click="openInlineInstall"
              >
                授权安装并连屏
              </NButton>
              <template v-else-if="!streamActive || isBlocked">
                <NButton size="small" type="primary" @click="emit('connect', view.device.id)">
                  {{ isBlocked ? '重试连接' : '连接实体屏幕' }}
                </NButton>
                <NButton
                  v-if="view.status.summary_status === 'AUTH_FAILED'"
                  size="small"
                  secondary
                  @click.stop="emit('open-settings')"
                >
                  设置默认凭据
                </NButton>
              </template>
            </div>
          </template>
        </div>
      </Transition>
    </div>

    <div class="card-job-strip" :class="`tone-${printJobMeta.tone}`" :title="printJobMeta.label">
      <span class="job-label-prefix">打印任务</span>
      <span class="job-summary truncate">{{ printJobMeta.label }}</span>
    </div>
  </article>
</template>

<style scoped>
.printer-card {
  border: 1px solid var(--pc-border);
  border-radius: 10px;
  background: var(--pc-surface);
  display: flex;
  flex-direction: column;
  overflow: hidden;
  transition: border-color 0.15s ease;
}
.printer-card:hover {
  border-color: var(--pc-border-strong);
}
.card-job-strip {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 5px 10px;
  border-top: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
}
.card-job-strip.tone-green .job-summary {
  color: var(--pc-green);
  font-weight: 500;
}
.card-job-strip.tone-amber .job-summary {
  color: var(--pc-amber);
}
.card-job-strip.tone-red .job-summary {
  color: var(--pc-red);
}
.card-job-strip.tone-blue .job-summary {
  color: var(--pc-blue);
}
.job-label-prefix {
  flex-shrink: 0;
  color: var(--pc-muted);
}
.job-summary {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.card-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: nowrap;
  gap: 8px;
  padding: 0 10px;
  border-bottom: 1px solid var(--pc-border);
  background: var(--pc-sidebar);
  height: 46px;
  min-height: 46px;
  overflow: hidden;
}
.card-title-row {
  display: flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
  flex: 1 1 auto;
  white-space: nowrap;
  overflow: hidden;
}
.status-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  flex-shrink: 0;
}
.device-name-wrap {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  min-width: 0;
  min-height: 28px;
  padding: 0 4px;
  border: none;
  border-radius: 5px;
  background: transparent;
  color: inherit;
  font: inherit;
  cursor: pointer;
}
.device-name-wrap:hover {
  background: var(--pc-hover);
}
.device-name-wrap:hover .device-name {
  text-decoration: underline dotted var(--pc-muted);
}
.rename-hint-icon {
  flex-shrink: 0;
  color: var(--pc-muted);
  opacity: 0.65;
  transition: opacity 0.15s ease;
}
.device-name-wrap:hover .rename-hint-icon,
.device-name-wrap:focus-visible .rename-hint-icon {
  opacity: 1;
}
.dup-name-tag {
  flex-shrink: 0;
  padding: 0 5px;
  border-radius: 4px;
  font-size: var(--pc-fs-meta);
  color: var(--pc-amber);
  background: rgba(245, 158, 11, 0.14);
}
.rename-pop {
  display: flex;
  align-items: center;
  gap: 6px;
  width: 240px;
}
.device-name {
  font-weight: 500;
  font-size: 13px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.device-host {
  font-size: 12px;
  color: var(--pc-muted);
  white-space: nowrap;
}
.device-dims {
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
}
.card-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
  white-space: nowrap;
}
.hdr-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 28px;
  padding: 0 9px;
  border-radius: 6px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  color: var(--pc-text);
  font-size: var(--pc-fs-meta);
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
  transition: background 0.15s ease, border-color 0.15s ease, color 0.15s ease;
}
.hdr-pill:hover {
  background: var(--pc-hover);
  border-color: var(--pc-border-strong);
}
.hdr-pill.muted-pill {
  color: var(--pc-muted);
}
.hdr-pill.muted-pill:hover {
  color: var(--pc-red);
  border-color: rgba(248, 113, 113, 0.35);
  background: rgba(248, 113, 113, 0.08);
}
.hdr-pill.accent {
  border-color: rgba(52, 211, 153, 0.28);
  background: rgba(52, 211, 153, 0.1);
  color: var(--pc-green);
}
.hdr-pill.accent:hover {
  background: rgba(52, 211, 153, 0.18);
  border-color: rgba(52, 211, 153, 0.45);
}
.hdr-pill.danger {
  border-color: rgba(248, 113, 113, 0.35);
  background: rgba(248, 113, 113, 0.12);
  color: var(--pc-red);
}
.screen-box {
  position: relative;
  width: 100%;
  aspect-ratio: 16 / 9.5;
  background: #0a0c10;
  overflow: hidden;
  user-select: none;
}
.screen-overlay {
  position: absolute;
  inset: 0;
  z-index: 2;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 10px;
  padding: 18px;
  background: var(--pc-surface-alt);
  text-align: center;
}
.connecting-stage {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
}
.connecting-hint {
  margin: 0;
  font-size: 12px;
  color: var(--pc-muted);
}
.pulse-dot {
  animation: pcPulseDot 1.6s ease-in-out infinite;
}
@keyframes pcPulseDot {
  0%,
  100% {
    opacity: 1;
    transform: scale(1);
  }
  50% {
    opacity: 0.45;
    transform: scale(0.85);
  }
}
.overlay-fade-enter-active,
.overlay-fade-leave-active {
  transition: opacity 0.32s cubic-bezier(0.22, 1, 0.36, 1), transform 0.32s cubic-bezier(0.22, 1, 0.36, 1);
}
.overlay-fade-leave-active {
  pointer-events: none;
}
.overlay-fade-enter-from,
.overlay-fade-leave-to {
  opacity: 0;
  transform: scale(1.015);
}
.overlay-badge {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  padding: 4px 10px;
  border: 1px solid var(--pc-border);
  border-radius: 999px;
  font-size: 12px;
  font-weight: 500;
  background: var(--pc-surface);
  color: var(--pc-text);
}
.overlay-err {
  margin: 0;
  max-width: 88%;
  font-size: 12px;
  color: var(--pc-muted);
  word-break: break-word;
}
.overlay-actions {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
  justify-content: center;
}
.inline-panel {
  width: min(340px, 92%);
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 12px 14px;
  border-radius: 9px;
  background: var(--pc-surface);
  border: 1px solid var(--pc-border-strong);
  text-align: left;
}
.inline-prog-head {
  display: flex;
  justify-content: space-between;
  font-size: 12px;
}
.inline-install-msg {
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
  word-break: break-word;
}
.inline-install-hint {
  font-size: 12px;
  color: var(--pc-muted);
}
.brief-stale-badge {
  position: absolute;
  top: 8px;
  right: 8px;
  z-index: 3;
  padding: 2px 8px;
  border-radius: 999px;
  font-size: var(--pc-fs-meta);
  font-weight: 500;
  background: rgba(15, 23, 42, 0.78);
  border: 1px solid rgba(245, 158, 11, 0.45);
  color: var(--pc-amber);
  pointer-events: none;
}
.screen-overlay.is-translucent {
  background: rgba(11, 14, 20, 0.58);
}
.fw-card-pill {
  font-weight: 500;
}
.fw-card-run {
  border-color: rgba(56, 189, 248, 0.45);
  color: #38bdf8;
}
.fw-card-warn {
  border-color: rgba(251, 191, 36, 0.45);
  color: #fbbf24;
}
</style>
