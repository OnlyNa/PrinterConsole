<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { NButton, NModal, NPopover, NSpace, NSpin, useMessage } from 'naive-ui'
import { api } from '../api/client'
import type { DevicePowerOverview, DeviceView, MoonrakerServiceStatus, PowerActionType } from '../types'

interface PendingConfirm {
  kind: 'power' | 'estop'
  action?: PowerActionType
  service?: string
  title: string
  description: string
  confirmLabel: string
  danger: boolean
}

const props = defineProps<{
  devView: DeviceView
  streamActive?: boolean
}>()

const emit = defineEmits<{
  (e: 'ops-action', key: string): void
}>()

function triggerOps(key: string) {
  popoverShow.value = false
  emit('ops-action', key)
}

const message = useMessage()

const popoverShow = ref(false)
const servicesExpanded = ref(false)
const loading = ref(false)
const overview = ref<DevicePowerOverview | null>(null)
const pending = ref<PendingConfirm | null>(null)
const executing = ref(false)

const isPrinting = computed(() => {
  const st = (props.devView.status.print_job?.state || '').trim().toLowerCase()
  return st === 'printing'
})

const klippyBadge = computed(() => {
  if (!overview.value) return { label: '未检测', cls: 'muted' }
  if (overview.value.auth_required) return { label: '需认证', cls: 'error' }
  if (!overview.value.reachable) return { label: '不可达', cls: 'error' }
  const st = (overview.value.klippy_state || 'ready').toLowerCase()
  if (st === 'ready') return { label: 'ready', cls: 'ready' }
  if (st === 'startup') return { label: 'startup', cls: 'warn' }
  return { label: st || 'error', cls: 'error' }
})

async function loadOverview() {
  const id = props.devView.device.id
  loading.value = true
  try {
    const res = await api.getDevicePowerOverview(id)
    if (props.devView.device.id === id) {
      overview.value = res
    }
  } catch (err: any) {
    if (props.devView.device.id === id) {
      overview.value = {
        device_id: id,
        endpoint: '',
        reachable: false,
        error: err?.message || '获取服务状态失败',
        services: [],
      }
    }
  } finally {
    loading.value = false
  }
}

function handlePopoverUpdate(show: boolean) {
  popoverShow.value = show
  if (show) {
    void loadOverview()
  }
}

function serviceStateClass(svc: MoonrakerServiceStatus): string {
  const st = (svc.active_state || '').toLowerCase()
  if (st === 'active') return 'ready'
  if (st === 'activating' || st === 'reloading' || st === 'deactivating') return 'warn'
  if (st === 'failed' || st === 'inactive') return 'error'
  return 'muted'
}

function isMoonrakerService(name: string): boolean {
  return name.trim().toLowerCase() === 'moonraker'
}

function openConfirm(item: PendingConfirm) {
  popoverShow.value = false
  pending.value = item
}

function requestKlipperRestart() {
  openConfirm({
    kind: 'power',
    action: 'klipper_restart',
    title: '确认重启 Klipper',
    description: '将重新加载 Klipper 配置并重启主机进程，正在进行的运动或打印会中断。',
    confirmLabel: '确认重启 Klipper',
    danger: false,
  })
}

function requestFirmwareRestart() {
  openConfirm({
    kind: 'power',
    action: 'firmware_restart',
    title: '确认执行固件重启 (Firmware Restart)',
    description: '将重置打印机 MCU 并重新初始化 Klipper，常用于急停 (M112) 后恢复。',
    confirmLabel: '确认固件重启',
    danger: false,
  })
}

function requestEmergencyStop() {
  openConfirm({
    kind: 'estop',
    title: '确认触发紧急停机 (M112)',
    description: '急停将立即切断电机与加热器并使 Klipper 进入 Shutdown 状态，当前打印任务会立即中止且无法恢复。',
    confirmLabel: '确认急停 (M112)',
    danger: true,
  })
}

function requestServiceAction(svc: MoonrakerServiceStatus, action: 'service_restart' | 'service_start') {
  const verb = action === 'service_restart' ? '重启' : '启动'
  const extra =
    isMoonrakerService(svc.name) && action === 'service_restart'
      ? 'Moonraker 重启期间连接会短暂中断，数秒后自动恢复。'
      : `将通过 Moonraker 对远端 systemd 服务 "${svc.name}" 执行${verb}操作。`
  openConfirm({
    kind: 'power',
    action,
    service: svc.name,
    title: `确认${verb}服务 ${svc.name}`,
    description: extra,
    confirmLabel: `确认${verb}`,
    danger: false,
  })
}

function requestHostReboot() {
  openConfirm({
    kind: 'power',
    action: 'host_reboot',
    title: '确认重启上位机 (Host Reboot)',
    description: '将立即重启打印机上位机操作系统，期间 VNC、SSH、Moonraker 和摄像头均会断开。',
    confirmLabel: '确认重启主机',
    danger: true,
  })
}

async function confirmExecute() {
  const item = pending.value
  if (!item || executing.value) return
  const id = props.devView.device.id
  executing.value = true
  try {
    if (item.kind === 'estop') {
      await api.emergencyStopGcode(id)
      message.warning('已触发紧急停机 (M112)')
    } else if (item.action) {
      await api.executeDevicePowerAction(id, item.action, item.service || '')
      switch (item.action) {
        case 'klipper_restart':
          message.success('已下发 Klipper 重启指令')
          break
        case 'firmware_restart':
          message.success('已下发固件重启 (Firmware Restart) 指令')
          break
        case 'service_restart':
          message.success(`已下发重启服务 ${item.service}`)
          break
        case 'service_start':
          message.success(`已下发启动服务 ${item.service}`)
          break
        case 'service_stop':
          message.success(`已下发停止服务 ${item.service}`)
          break
        case 'host_reboot':
          message.warning('已下发上位机重启指令，设备正在重启')
          break
        case 'host_shutdown':
          message.warning('已下发上位机关机指令')
          break
      }
    }
    pending.value = null
  } catch (err: any) {
    message.error(err?.message || '执行操作失败')
  } finally {
    executing.value = false
  }
}

watch(
  () => props.devView.device.id,
  () => {
    overview.value = null
    popoverShow.value = false
    servicesExpanded.value = false
    pending.value = null
  },
)
</script>

<template>
  <NPopover
    :show="popoverShow"
    trigger="click"
    placement="bottom-end"
    :style="{ padding: '0' }"
    @update:show="handlePopoverUpdate"
  >
    <template #trigger>
      <NButton size="small" secondary class="power-trigger" title="电源、系统服务与远程画面运维">
        <span>电源与运维 ▾</span>
      </NButton>
    </template>

    <div class="power-popover">
      <div class="power-head">
        <div class="power-head-left">
          <span class="power-title">Klipper 与上位机</span>
          <span class="power-pill" :class="klippyBadge.cls">{{ klippyBadge.label }}</span>
        </div>
        <NButton size="tiny" quaternary :disabled="loading" @click="loadOverview">
          {{ loading ? '刷新中' : '刷新' }}
        </NButton>
      </div>

      <div v-if="overview && (!overview.reachable || overview.auth_required || overview.error)" class="power-err">
        {{ overview.error || 'Moonraker 连接异常' }}
      </div>

      <div class="power-section">
        <div class="power-btn-grid">
          <NButton size="tiny" secondary @click="requestKlipperRestart">重启 Klipper</NButton>
          <NButton size="tiny" secondary @click="requestFirmwareRestart">固件重启</NButton>
        </div>
        <NButton size="tiny" type="error" secondary class="full" @click="requestHostReboot">重启上位机</NButton>
      </div>

      <div class="power-section power-advanced-section">
        <NButton
          size="tiny"
          quaternary
          class="power-collapse-toggle"
          :aria-expanded="servicesExpanded"
          @click="servicesExpanded = !servicesExpanded"
        >
          <span class="collapse-row-inner">
            <span>系统服务 ({{ overview?.services?.length ?? 0 }})</span>
            <span class="collapse-chevron">{{ servicesExpanded ? '▴' : '▾' }}</span>
          </span>
        </NButton>

        <template v-if="servicesExpanded">
          <div v-if="loading && !overview" class="power-loading">
            <NSpin size="small" />
            <span>读取服务列表...</span>
          </div>
          <div v-else-if="!overview || overview.services.length === 0" class="power-empty">
            暂无可管理服务（或 Moonraker 不可达）
          </div>
          <div v-else class="power-service-list">
            <div v-for="svc in overview.services" :key="svc.name" class="power-service-row">
              <div class="power-service-info">
                <span class="svc-dot" :class="serviceStateClass(svc)" :title="svc.active_state || '未知状态'" />
                <span class="svc-name mono truncate" :title="svc.name">{{ svc.name }}</span>
                <span v-if="svc.active_state" class="svc-state">{{ svc.active_state }}</span>
              </div>
              <div class="power-service-ops">
                <NButton
                  v-if="(svc.active_state || '').toLowerCase() === 'active' || !svc.active_state || isMoonrakerService(svc.name)"
                  size="tiny"
                  quaternary
                  title="重启服务"
                  @click="requestServiceAction(svc, 'service_restart')"
                >
                  重启
                </NButton>
                <NButton
                  v-else
                  size="tiny"
                  quaternary
                  title="启动服务"
                  @click="requestServiceAction(svc, 'service_start')"
                >
                  启动
                </NButton>
              </div>
            </div>
          </div>
        </template>
      </div>

      <div class="power-section power-advanced-section">
        <div class="power-section-title">远程画面与 SSH 通道</div>
        <div class="ops-menu-list">
          <NButton size="tiny" quaternary class="ops-menu-item" @click="triggerOps('reconnect')">重连画面通道</NButton>
          <NButton size="tiny" quaternary class="ops-menu-item" @click="triggerOps('test')">测试 SSH/VNC 连接</NButton>
          <NButton size="tiny" quaternary class="ops-menu-item" @click="triggerOps('restart_vnc')">重启远端画面服务 (x11vnc)</NButton>
          <NButton size="tiny" quaternary class="ops-menu-item" @click="triggerOps('install_vnc')">安装 / 修复 x11vnc 服务</NButton>
          <NButton
            size="tiny"
            quaternary
            :type="streamActive ? 'error' : undefined"
            class="ops-menu-item"
            @click="triggerOps(streamActive ? 'disconnect' : 'connect')"
          >
            {{ streamActive ? '断开预览连接' : '建立远程连接' }}
          </NButton>
        </div>
      </div>
    </div>
  </NPopover>

  <span class="pc-sep estop-sep" role="separator" aria-orientation="vertical" />

  <NButton
    size="small"
    type="error"
    class="estop-top-btn"
    title="紧急停机 (M112)：立即切断电机与加热器"
    @click="requestEmergencyStop"
  >
    <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <polygon points="7.86 2 16.14 2 22 7.86 22 16.14 16.14 22 7.86 22 2 16.14 2 7.86 7.86 2" />
      <line x1="12" y1="8" x2="12" y2="12" />
      <line x1="12" y1="16" x2="12.01" y2="16" />
    </svg>
    <span>急停</span>
  </NButton>

  <NModal
    :show="pending !== null"
    preset="card"
    :title="pending?.title || '确认操作'"
    style="width: 430px; max-width: 92vw"
    @update:show="(v) => { if (!v && !executing) pending = null }"
  >
    <div v-if="pending" class="power-confirm-body">
      <div class="power-confirm-target">
        目标设备：<strong class="mono">{{ devView.device.name }}</strong>
        <span class="mono muted">({{ devView.device.host }})</span>
      </div>
      <div v-if="isPrinting" class="power-printing-warn">
        当前设备正在打印 {{ devView.status.print_job?.filename || '' }}，执行此操作将立即中断打印且无法恢复！
      </div>
      <p class="power-confirm-desc">{{ pending.description }}</p>
    </div>
    <template #footer>
      <NSpace justify="end" size="small">
        <NButton :disabled="executing" @click="pending = null">取消</NButton>
        <NButton
          :type="pending?.danger ? 'error' : 'primary'"
          :loading="executing"
          @click="confirmExecute"
        >
          {{ executing ? '执行中...' : pending?.confirmLabel || '确认' }}
        </NButton>
      </NSpace>
    </template>
  </NModal>
</template>

<style scoped>
.estop-sep {
  margin: 0 4px;
}

.ops-menu-list {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.ops-menu-item {
  width: 100%;
  min-block-size: 28px;
  padding: 0 8px;
  border: none;
  border-radius: 5px;
  background: transparent;
  color: var(--pc-text);
  font-family: inherit;
  font-size: 12px;
  text-align: left;
  cursor: pointer;
  transition: background-color 0.14s ease, color 0.14s ease;
}
.ops-menu-item:hover {
  background: var(--pc-hover);
}
.ops-menu-item.danger {
  color: var(--pc-red);
}
.ops-menu-item.danger:hover {
  background: var(--pc-red-soft);
}

.power-popover {
  width: 288px;
  padding: 10px 12px 12px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.power-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding-bottom: 6px;
  border-bottom: 1px solid var(--pc-border);
}

.power-head-left {
  display: flex;
  align-items: center;
  gap: 6px;
}

.power-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--pc-text);
}

.power-pill {
  font-size: 10px;
  font-weight: 600;
  padding: 1px 6px;
  border-radius: 999px;
  text-transform: uppercase;
  background: var(--pc-surface-alt);
  color: var(--pc-muted);
}
.power-pill.ready {
  background: rgba(34, 197, 94, 0.14);
  color: var(--pc-green);
}
.power-pill.warn {
  background: rgba(245, 158, 11, 0.14);
  color: var(--pc-amber);
}
.power-pill.error {
  background: rgba(239, 68, 68, 0.14);
  color: var(--pc-red);
}

.power-refresh-btn {
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  color: var(--pc-text);
  border-radius: 6px;
  font-size: 11px;
  padding: 2px 8px;
  cursor: pointer;
}
.power-refresh-btn:hover:not(:disabled) {
  border-color: var(--pc-primary);
  color: var(--pc-primary);
}
.power-refresh-btn:disabled {
  opacity: 0.6;
  cursor: default;
}

.power-err {
  font-size: 11px;
  padding: 6px 8px;
  border-radius: 6px;
  background: rgba(239, 68, 68, 0.1);
  color: var(--pc-red);
  word-break: break-word;
}

.power-section {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.power-section-title {
  font-size: 11px;
  font-weight: 600;
  color: var(--pc-muted);
}

.power-advanced-section {
  padding-top: 6px;
  border-top: 1px solid var(--pc-border);
}

.power-collapse-toggle {
  display: flex;
  align-items: center;
  justify-content: space-between;
  width: 100%;
  padding: 4px 2px;
  border: none;
  background: transparent;
  color: var(--pc-muted);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: color 0.15s;
}
.power-collapse-toggle:hover {
  color: var(--pc-text);
}
.collapse-chevron {
  font-size: 11px;
}

.power-btn-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 6px;
}

.power-action-btn {
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  color: var(--pc-text);
  border-radius: 6px;
  padding: 6px 8px;
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: border-color 0.15s, background 0.15s, color 0.15s;
}
.power-action-btn:hover {
  border-color: var(--pc-primary);
  color: var(--pc-primary);
}
.power-action-btn.danger {
  border-color: rgba(239, 68, 68, 0.35);
  color: var(--pc-red);
  background: rgba(239, 68, 68, 0.06);
}
.power-action-btn.danger:hover {
  border-color: var(--pc-red);
  background: rgba(239, 68, 68, 0.14);
}
.power-action-btn.full {
  width: 100%;
}

.power-loading,
.power-empty {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 11px;
  color: var(--pc-muted);
  padding: 4px 2px;
}

.power-service-list {
  display: flex;
  flex-direction: column;
  gap: 4px;
  max-height: 170px;
  overflow-y: auto;
}

.power-service-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 4px 6px;
  border-radius: 6px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
}

.power-service-info {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  flex: 1;
}

.svc-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  flex-shrink: 0;
  background: var(--pc-muted);
}
.svc-dot.ready {
  background: var(--pc-green);
}
.svc-dot.warn {
  background: var(--pc-amber);
}
.svc-dot.error {
  background: var(--pc-red);
}

.svc-name {
  font-size: 12px;
  color: var(--pc-text);
}

.svc-state {
  font-size: 10px;
  color: var(--pc-muted);
  flex-shrink: 0;
}

.power-service-ops {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

.svc-op-btn {
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  color: var(--pc-text);
  border-radius: 5px;
  padding: 1px 6px;
  font-size: 11px;
  cursor: pointer;
}
.svc-op-btn:hover {
  border-color: var(--pc-primary);
  color: var(--pc-primary);
}
.svc-op-btn.danger:hover {
  border-color: var(--pc-red);
  color: var(--pc-red);
}

.power-collapse-toggle,
.ops-menu-item {
  width: 100%;
  justify-content: flex-start;
}
.power-collapse-toggle :deep(.n-button__content),
.ops-menu-item :deep(.n-button__content) {
  width: 100%;
  justify-content: flex-start;
}
.collapse-row-inner {
  width: 100%;
  display: flex;
  align-items: center;
  justify-content: space-between;
}
.power-confirm-body {
  display: flex;
  flex-direction: column;
  gap: 10px;
  font-size: 13px;
  color: var(--pc-text);
}

.power-confirm-target .muted {
  color: var(--pc-muted);
  margin-left: 4px;
}

.power-printing-warn {
  padding: 8px 10px;
  border-radius: 6px;
  border: 1px solid rgba(239, 68, 68, 0.45);
  background: rgba(239, 68, 68, 0.12);
  color: var(--pc-red);
  font-size: 12px;
  font-weight: 600;
}

.power-confirm-desc {
  margin: 0;
  color: var(--pc-muted);
  line-height: 1.5;
}

.power-confirm-footer {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}

.power-footer-btn {
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  color: var(--pc-text);
  border-radius: 6px;
  padding: 6px 14px;
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
}
.power-footer-btn.primary {
  background: var(--pc-primary);
  border-color: var(--pc-primary);
  color: #fff;
}
.power-footer-btn.danger {
  background: var(--pc-red);
  border-color: var(--pc-red);
  color: #fff;
}
.power-footer-btn:disabled {
  opacity: 0.6;
  cursor: default;
}
</style>
