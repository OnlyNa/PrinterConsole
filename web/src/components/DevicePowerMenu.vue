<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { NModal, NPopover, NSpin, useMessage } from 'naive-ui'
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
}>()

const message = useMessage()

const popoverShow = ref(false)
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

function requestServiceAction(svc: MoonrakerServiceStatus, action: 'service_restart' | 'service_start' | 'service_stop') {
  const verb = action === 'service_restart' ? '重启' : action === 'service_start' ? '启动' : '停止'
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
    danger: action === 'service_stop',
  })
}

function requestHostPower(action: 'host_reboot' | 'host_shutdown') {
  if (action === 'host_reboot') {
    openConfirm({
      kind: 'power',
      action,
      title: '确认重启上位机 (Host Reboot)',
      description: '将立即重启打印机上位机操作系统，期间 VNC、SSH、Moonraker 和摄像头均会断开。',
      confirmLabel: '确认重启主机',
      danger: true,
    })
  } else {
    openConfirm({
      kind: 'power',
      action,
      title: '确认关闭上位机 (Host Shutdown)',
      description: '将立即关闭打印机上位机操作系统，关机后需人工重新通电或开机才可恢复远程连接。',
      confirmLabel: '确认关机',
      danger: true,
    })
  }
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
      <button type="button" class="dock-item power-trigger" title="Klipper / Moonraker 服务与主机电源控制">
        <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d="M18.36 6.64a9 9 0 1 1-12.73 0" />
          <line x1="12" y1="2" x2="12" y2="12" />
        </svg>
        <span>电源 / 服务</span>
      </button>
    </template>

    <div class="power-popover">
      <div class="power-head">
        <div class="power-head-left">
          <span class="power-title">服务与电源</span>
          <span class="power-pill" :class="klippyBadge.cls">{{ klippyBadge.label }}</span>
        </div>
        <button type="button" class="power-refresh-btn" :disabled="loading" @click="loadOverview">
          {{ loading ? '刷新中' : '刷新' }}
        </button>
      </div>

      <div v-if="overview && (!overview.reachable || overview.auth_required || overview.error)" class="power-err">
        {{ overview.error || 'Moonraker 连接异常' }}
      </div>

      <div class="power-section">
        <div class="power-section-title">Klipper 控制</div>
        <div class="power-btn-grid">
          <button type="button" class="power-action-btn" @click="requestKlipperRestart">重启 Klipper</button>
          <button type="button" class="power-action-btn" @click="requestFirmwareRestart">固件重启</button>
        </div>
        <button type="button" class="power-action-btn danger full" @click="requestEmergencyStop">
          紧急停机 (M112)
        </button>
      </div>

      <div class="power-section">
        <div class="power-section-title">系统服务</div>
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
              <button
                type="button"
                class="svc-op-btn"
                title="重启服务"
                @click="requestServiceAction(svc, 'service_restart')"
              >
                重启
              </button>
              <button
                v-if="!isMoonrakerService(svc.name) && (svc.active_state || '').toLowerCase() !== 'active'"
                type="button"
                class="svc-op-btn"
                title="启动服务"
                @click="requestServiceAction(svc, 'service_start')"
              >
                启动
              </button>
              <button
                v-if="!isMoonrakerService(svc.name) && (svc.active_state || '').toLowerCase() === 'active'"
                type="button"
                class="svc-op-btn danger"
                title="停止服务"
                @click="requestServiceAction(svc, 'service_stop')"
              >
                停止
              </button>
            </div>
          </div>
        </div>
      </div>

      <div class="power-section">
        <div class="power-section-title">上位机电源</div>
        <div class="power-btn-grid">
          <button type="button" class="power-action-btn danger" @click="requestHostPower('host_reboot')">重启主机</button>
          <button type="button" class="power-action-btn danger" @click="requestHostPower('host_shutdown')">关闭主机</button>
        </div>
      </div>
    </div>
  </NPopover>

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
      <div class="power-confirm-footer">
        <button type="button" class="power-footer-btn" :disabled="executing" @click="pending = null">取消</button>
        <button
          type="button"
          class="power-footer-btn"
          :class="pending?.danger ? 'danger' : 'primary'"
          :disabled="executing"
          @click="confirmExecute"
        >
          {{ executing ? '执行中...' : pending?.confirmLabel || '确认' }}
        </button>
      </div>
    </template>
  </NModal>
</template>

<style scoped>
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
  border-color: var(--pc-accent);
  color: var(--pc-accent);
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
  border-color: var(--pc-accent);
  color: var(--pc-accent);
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
  border-color: var(--pc-accent);
  color: var(--pc-accent);
}
.svc-op-btn.danger:hover {
  border-color: var(--pc-red);
  color: var(--pc-red);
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
  background: var(--pc-accent);
  border-color: var(--pc-accent);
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
