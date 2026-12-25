<script setup lang="ts">
import { computed, defineAsyncComponent, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { darkTheme, type GlobalThemeOverrides, NButton, NConfigProvider, NMessageProvider, NModal, NSpace } from 'naive-ui'
import logoUrl from './assets/logo.png'
import { useConsoleStore, type NavSection, type SettingsTab } from './stores/console'
import type { DefaultCredentialsConfig, Device } from './types'
import ControlView from './views/ControlView.vue'
import OverviewView from './views/OverviewView.vue'

const DiscoveryDrawer = defineAsyncComponent(() => import('./components/DiscoveryDrawer.vue'))
const DiscoveryModal = defineAsyncComponent(() => import('./components/DiscoveryModal.vue'))
const DeviceFormModal = defineAsyncComponent(() => import('./components/DeviceFormModal.vue'))
const CredentialSetupModal = defineAsyncComponent(() => import('./components/CredentialSetupModal.vue'))
const FirmwareModal = defineAsyncComponent(() => import('./components/FirmwareModal.vue'))
const HostKeyModal = defineAsyncComponent(() => import('./components/HostKeyModal.vue'))
const LogExportDrawer = defineAsyncComponent(() => import('./components/LogExportDrawer.vue'))
const AuditView = defineAsyncComponent(() => import('./views/AuditView.vue'))
const DevicesView = defineAsyncComponent(() => import('./views/DevicesView.vue'))
const SettingsView = defineAsyncComponent(() => import('./views/SettingsView.vue'))

const store = useConsoleStore()

const showDeviceModal = ref(false)
const setupDefaults = ref<DefaultCredentialsConfig | null>(null)
const editingDevice = ref<Device | null>(null)
const showDiscoveryModal = ref(false)
const pendingLeaveAction = ref<(() => void) | null>(null)
let syncingFromHash = false

function applyHashRoute() {
  const raw = window.location.hash.replace(/^#\/?/, '')
  if (!raw) return
  syncingFromHash = true
  try {
    const [pathPart, queryPart] = raw.split('?')
    const segments = pathPart.split('/').filter(Boolean)
    if (segments[0] === 'control' && segments[1]) {
      store.activeControlDeviceId = decodeURIComponent(segments[1])
    } else if (segments[0] === 'devices' || segments[0] === 'audit' || segments[0] === 'overview') {
      store.activeControlDeviceId = null
      store.nav = segments[0]
    } else if (segments[0] === 'settings') {
      store.activeControlDeviceId = null
      store.nav = 'settings'
      const params = new URLSearchParams(queryPart || '')
      const tab = params.get('tab') as SettingsTab | null
      if (tab && ['all', 'mcp', 'credentials', 'discovery', 'known_hosts', 'updates'].includes(tab)) {
        store.settingsTab = tab
      }
    }
  } finally {
    syncingFromHash = false
  }
}

watch(
  () => [store.nav, store.activeControlDeviceId, store.settingsTab] as const,
  ([n, ctrlId, tab]) => {
    if (syncingFromHash) return
    const nextHash = ctrlId
      ? `#/control/${encodeURIComponent(ctrlId)}`
      : n === 'settings' && tab !== 'all'
        ? `#/settings?tab=${tab}`
        : `#/${n}`
    if (window.location.hash !== nextHash) {
      window.history.replaceState(null, '', nextHash)
    }
  },
)

const naiveTheme = computed(() => (store.theme === 'dark' ? darkTheme : null))

const themeOverrides = computed<GlobalThemeOverrides>(() =>
  store.theme === 'dark'
    ? {
        common: {
          bodyColor: '#090a0d',
          cardColor: '#13161c',
          modalColor: '#0e1015',
          popoverColor: '#13161c',
          tableColor: '#13161c',
          inputColor: '#090a0d',
          borderColor: 'rgba(255,255,255,0.10)',
          primaryColor: '#3b82f6',
          primaryColorHover: '#60a5fa',
          primaryColorPressed: '#2563eb',
          primaryColorSuppl: '#3b82f6',
          infoColor: '#3b82f6',
          successColor: '#34d399',
          warningColor: '#f59e0b',
          errorColor: '#f87171',
        },
        Button: {
          textColorPrimary: '#ffffff',
          textColorHoverPrimary: '#ffffff',
          textColorPressedPrimary: '#ffffff',
          textColorFocusPrimary: '#ffffff',
        },
        Switch: {
          railColor: 'rgba(255, 255, 255, 0.16)',
          railColorActive: '#10b981',
          buttonColor: '#ffffff',
          boxShadowFocus: '0 0 0 2px rgba(16, 185, 129, 0.28)',
        },
        Checkbox: {
          colorChecked: '#3b82f6',
          borderChecked: '1px solid #3b82f6',
          checkMarkColor: '#ffffff',
        },
      }
    : {
        common: {
          bodyColor: '#f6f7f9',
          cardColor: '#ffffff',
          modalColor: '#ffffff',
          primaryColor: '#2563eb',
          primaryColorHover: '#1d4ed8',
          primaryColorPressed: '#1e40af',
          primaryColorSuppl: '#2563eb',
          infoColor: '#2563eb',
          successColor: '#10b981',
          warningColor: '#d97706',
          errorColor: '#dc2626',
        },
        Button: {
          textColorPrimary: '#ffffff',
          textColorHoverPrimary: '#ffffff',
          textColorPressedPrimary: '#ffffff',
        },
        Switch: {
          railColor: 'rgba(15, 23, 42, 0.18)',
          railColorActive: '#10b981',
          buttonColor: '#ffffff',
          boxShadowFocus: '0 0 0 2px rgba(16, 185, 129, 0.24)',
        },
        Checkbox: {
          colorChecked: '#2563eb',
          borderChecked: '1px solid #2563eb',
          checkMarkColor: '#ffffff',
        },
      },
)

watch(
  () => store.theme,
  (t) => {
    document.documentElement.setAttribute('data-theme', t)
  },
  { immediate: true },
)

let mainPaneObserver: ResizeObserver | null = null

function syncResponsiveSidebar() {
  if (window.innerWidth <= 768) {
    store.sidebarCollapsed = true
  }
  const mainPane = document.querySelector('.main-pane') as HTMLElement | null
  const measured = mainPane && mainPane.clientWidth > 0 ? mainPane.clientWidth : window.innerWidth
  store.setViewportWidth(measured)
}

onMounted(async () => {
  applyHashRoute()
  window.addEventListener('hashchange', applyHashRoute)
  syncResponsiveSidebar()
  window.addEventListener('resize', syncResponsiveSidebar)
  if (typeof ResizeObserver !== 'undefined') {
    const mainPane = document.querySelector('.main-pane') as HTMLElement | null
    if (mainPane) {
      mainPaneObserver = new ResizeObserver((entries) => {
        const w = entries[0]?.contentRect.width
        if (w && w > 0) store.setViewportWidth(w)
      })
      mainPaneObserver.observe(mainPane)
    }
  }
  await store.refreshDevices().catch(() => {})
  if (store.defaultCredentials?.needs_setup && !store.devices.length && !localStorage.getItem('pc-credential-setup-skipped')) {
    setupDefaults.value = store.defaultCredentials
  }
  store.startEvents()
  void store.refreshFirmwareTasks()
})

onBeforeUnmount(() => {
  window.removeEventListener('hashchange', applyHashRoute)
  window.removeEventListener('resize', syncResponsiveSidebar)
  mainPaneObserver?.disconnect()
  mainPaneObserver = null
  store.stopEvents()
})

function openAddDevice() {
  editingDevice.value = null
  showDeviceModal.value = true
}

function openEditDevice(dev: Device) {
  editingDevice.value = dev
  showDeviceModal.value = true
}

function guardSettingsLeave(action: () => void) {
  if (!store.activeControlDeviceId && store.nav === 'settings' && store.settingsDirty) {
    pendingLeaveAction.value = action
    return
  }
  action()
}

function confirmLeaveSettings() {
  store.settingsDirty = false
  const act = pendingLeaveAction.value
  pendingLeaveAction.value = null
  act?.()
}

function openUpdateSettings() {
  void store.openSettings('updates')
}

function selectNav(n: NavSection) {
  if (n === store.nav && !store.activeControlDeviceId) return
  guardSettingsLeave(() => {
    store.closeDeviceControl()
    store.nav = n
    if (window.innerWidth <= 768) {
      store.sidebarCollapsed = true
    }
  })
}

function selectGroupFromSidebar(groupName: string) {
  guardSettingsLeave(() => {
    store.selectedGroup = groupName
    if (window.innerWidth <= 768) {
      store.sidebarCollapsed = true
    }
    if (store.activeControlDeviceId) {
      store.openControlTab()
      return
    }
    if (store.nav !== 'devices') {
      store.nav = 'overview'
    }
  })
}
</script>

<template>
  <NConfigProvider :theme="naiveTheme" :theme-overrides="themeOverrides">
    <NMessageProvider>
      <div class="app-shell">
        <header class="topbar">
          <div class="topbar-left">
            <button
              type="button"
              class="icon-btn"
              :title="store.sidebarCollapsed ? '展开导航' : '收起导航'"
              :aria-label="store.sidebarCollapsed ? '展开导航' : '收起导航'"
              :aria-expanded="!store.sidebarCollapsed"
              @click="store.sidebarCollapsed = !store.sidebarCollapsed"
            >
              <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
                <rect x="3" y="3" width="18" height="18" rx="2" />
                <path d="M9 3v18" />
              </svg>
            </button>

            <div class="brand-wrap">
              <span class="brand-mark">
                <img class="brand-logo" :src="logoUrl" alt="Printer Console Logo" />
              </span>
              <span class="brand">Printer Console</span>
            </div>
          </div>

          <div class="topbar-right">
            <button
              v-if="store.hasAvailableUpdate"
              type="button"
              class="disc-pill-btn update-pill-btn"
              :title="`发现新版本 ${store.updateInfo?.latest}，点击查看更新详情`"
              @click="openUpdateSettings"
            >
              <span class="dot dot-info" />
              <span>新版本 {{ store.updateInfo?.latest }}</span>
            </button>

            <button
              v-if="store.firmwareSummary"
              type="button"
              class="disc-pill-btn fw-pill-btn"
              :class="`fw-tone-${store.firmwareSummary.tone}`"
              :title="store.firmwareSummary.detail"
              @click="store.openFirmwareHistory(store.firmwareSummary.taskId)"
            >
              <span class="dot" :class="`dot-${store.firmwareSummary.tone}`" />
              <span>{{ store.firmwareSummary.label }}</span>
            </button>

            <!-- Single discovery entry point in entire UI -->
            <button
              type="button"
              class="disc-pill-btn"
              :title="`待添加发现记录 ${store.unmanagedDiscovered.length} 条${store.unmanagedConflictCount > 0 ? `（含冲突 ${store.unmanagedConflictCount} 条）` : ''}`"
              @click="store.discoveryDrawerOpen = true"
            >
              <span class="dot" :class="store.unmanagedDiscovered.length > 0 ? 'dot-green' : 'dot-muted'" />
              <span>局域网发现</span>
              <span class="mono disc-count">{{ store.unmanagedDiscovered.length }}</span>
            </button>

            <button
              type="button"
              class="quiet-btn"
              :aria-label="store.theme === 'dark' ? '切换为浅色主题' : '切换为深色主题'"
              @click="store.setTheme(store.theme === 'dark' ? 'light' : 'dark')"
            >
              {{ store.theme === 'dark' ? '浅色' : '深色' }}
            </button>

            <button type="button" class="add-device-btn" aria-haspopup="dialog" @click="openAddDevice">
              <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
                <rect x="3" y="3" width="18" height="18" rx="3" />
                <path d="M3 7h18M10 7v4l2 2 2-2V7M7 17h10M8 21v-4m8 0v4" />
              </svg>
              添加设备
            </button>
          </div>
        </header>

        <div class="workspace">
          <div
            v-if="!store.sidebarCollapsed"
            class="sidebar-backdrop"
            @click="store.sidebarCollapsed = true"
          />
          <aside class="sidebar" :class="{ collapsed: store.sidebarCollapsed }">
            <nav class="nav-list">
              <button
                type="button"
                class="nav-item"
                :class="{ active: !store.activeControlDeviceId && store.nav === 'overview' }"
                :title="store.sidebarCollapsed ? '设备总览' : undefined"
                :aria-label="store.sidebarCollapsed ? '设备总览' : undefined"
                @click="selectNav('overview')"
              >
                <svg class="nav-icon" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
                  <rect x="3" y="3" width="7" height="7" rx="1" />
                  <rect x="14" y="3" width="7" height="7" rx="1" />
                  <rect x="3" y="14" width="7" height="7" rx="1" />
                  <rect x="14" y="14" width="7" height="7" rx="1" />
                </svg>
                <span v-if="!store.sidebarCollapsed">设备总览</span>
              </button>

              <button
                type="button"
                class="nav-item"
                :class="{ active: !!store.activeControlDeviceId }"
                :disabled="!store.groupDevices.length"
                :title="!store.groupDevices.length ? '当前分组暂无设备' : store.sidebarCollapsed ? '单设备控制' : undefined"
                aria-label="单设备控制"
                @click="store.openControlTab()"
              >
                <svg class="nav-icon" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
                  <rect x="2" y="3" width="20" height="14" rx="2" />
                  <path d="M12 17v4M7 21h10M9 7l5 3-5 3z" />
                </svg>
                <span v-if="!store.sidebarCollapsed">单设备控制</span>
              </button>

              <button
                type="button"
                class="nav-item"
                :class="{ active: !store.activeControlDeviceId && store.nav === 'devices' }"
                :title="store.sidebarCollapsed ? '设备与日志' : undefined"
                :aria-label="store.sidebarCollapsed ? '设备与日志' : undefined"
                @click="selectNav('devices')"
              >
                <svg class="nav-icon" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
                  <path d="M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01" />
                </svg>
                <span v-if="!store.sidebarCollapsed">设备与日志</span>
              </button>

              <button
                type="button"
                class="nav-item"
                :class="{ active: !store.activeControlDeviceId && store.nav === 'audit' }"
                :title="store.sidebarCollapsed ? '操作审计' : undefined"
                :aria-label="store.sidebarCollapsed ? '操作审计' : undefined"
                @click="selectNav('audit')"
              >
                <svg class="nav-icon" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
                  <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" />
                  <path d="M14 2v6h6M16 13H8M16 17H8" />
                </svg>
                <span v-if="!store.sidebarCollapsed">操作审计</span>
              </button>

              <button
                type="button"
                class="nav-item"
                :class="{ active: !store.activeControlDeviceId && store.nav === 'settings' }"
                :title="store.sidebarCollapsed ? (store.hasAvailableUpdate ? `系统与 AI 设置（新版本 ${store.updateInfo?.latest}）` : '系统与 AI 设置') : undefined"
                :aria-label="store.sidebarCollapsed ? '系统与 AI 设置' : undefined"
                @click="selectNav('settings')"
              >
                <svg class="nav-icon" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true">
                  <circle cx="12" cy="12" r="3" />
                  <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z" />
                </svg>
                <span v-if="!store.sidebarCollapsed">系统与 AI 设置</span>
                <span v-if="store.hasAvailableUpdate" class="nav-badge-dot" aria-hidden="true" />
              </button>
            </nav>

            <div v-if="!store.sidebarCollapsed" class="group-section">
              <div class="group-title">设备分组</div>
              <button
                type="button"
                class="group-item"
                :class="{ active: store.selectedGroup === 'ALL' }"
                @click="selectGroupFromSidebar('ALL')"
              >
                <span>全部设备</span>
                <span class="mono">{{ store.devices.length }}</span>
              </button>
              <button
                v-for="g in store.groups"
                :key="g.name"
                type="button"
                class="group-item"
                :class="{ active: store.selectedGroup === g.name }"
                @click="selectGroupFromSidebar(g.name)"
              >
                <span class="truncate">{{ g.name }}</span>
                <span class="mono">{{ g.count }}</span>
              </button>
            </div>

            <!-- Clickable ZeroConf summary telemetry opening the Discovery drawer -->
            <button
              v-if="!store.sidebarCollapsed && store.discoveryStatus"
              type="button"
              class="telemetry-box telemetry-btn"
              title="点击查看局域网发现服务记录"
              @click="store.discoveryDrawerOpen = true"
            >
              <div class="telemetry-row">
                <span>ZeroConf</span>
                <span class="mono" :style="{ color: store.discoveryStatus.running ? 'var(--pc-green)' : 'var(--pc-muted)' }">
                  {{ store.discoveryStatus.running ? 'LIVE' : 'OFF' }}
                </span>
              </div>
              <div class="telemetry-sub truncate">
                {{ store.discoveryStatus.active_interfaces?.join(', ') || '自动选择网卡' }}
              </div>
              <div class="telemetry-sub mono">
                发现服务记录 {{ store.discoveryStatus.discovered_total }} 条
              </div>
              <div class="telemetry-sub mono">
                待添加 {{ store.unmanagedDiscovered.length }} 条<span v-if="store.unmanagedConflictCount > 0"> · 冲突 {{ store.unmanagedConflictCount }}</span>
              </div>
            </button>
          </aside>

          <main class="main-pane" :class="{ 'fixed-mode': !!store.activeControlDeviceId }">
            <div v-if="!store.backendReachable" class="global-conn-banner" role="alert">
              <div class="conn-banner-text">
                <strong>与本地控制台服务连接异常：</strong>
                <span>{{ store.lastError || '后端服务暂不可达，已保留最近同步数据' }}</span>
                <span v-if="store.lastSyncedAt" class="conn-sync-time mono">
                  上次同步 {{ new Date(store.lastSyncedAt).toLocaleTimeString() }}
                </span>
              </div>
              <button
                type="button"
                class="conn-retry-btn"
                :disabled="store.loading"
                @click="store.refreshDevices().catch(() => {})"
              >
                {{ store.loading ? '重试中...' : '立即重试' }}
              </button>
            </div>
            <!-- Keep the cards' read-only VNC sessions alive when navigating away. -->
            <OverviewView
              v-show="!store.activeControlDeviceId && store.nav === 'overview'"
              @add-device="openAddDevice"
              @edit-device="openEditDevice"
            />
            <ControlView v-if="store.activeControlDeviceId" />
            <DevicesView v-else-if="store.nav === 'devices'" @add="openAddDevice" @edit="openEditDevice" />
            <AuditView v-else-if="store.nav === 'audit'" />
            <SettingsView v-else-if="store.nav === 'settings'" />
          </main>
        </div>

        <CredentialSetupModal v-if="setupDefaults" :defaults="setupDefaults" @close="setupDefaults = null" />
        <DiscoveryDrawer v-if="store.discoveryDrawerOpen" @open-subnet-scan="showDiscoveryModal = true" />
        <LogExportDrawer v-if="store.logDrawerDeviceId" />
        <DeviceFormModal v-if="showDeviceModal" v-model:show="showDeviceModal" :editing="editingDevice" />
        <DiscoveryModal v-if="showDiscoveryModal" v-model:show="showDiscoveryModal" />
        <FirmwareModal
          v-if="store.firmwareModalState"
          :mode="store.firmwareModalState.mode"
          :ids="store.firmwareModalState.ids"
          :task-id="store.firmwareModalState.taskId"
          @close="store.closeFirmwareModal()"
        />
        <HostKeyModal
          v-if="store.hostKeyPrompt"
          :prompt="store.hostKeyPrompt"
          @close="store.closeHostKeyModal()"
          @skip="store.skipCurrentHostKeyPrompt()"
        />

        <NModal
          :show="pendingLeaveAction !== null"
          preset="card"
          title="有未保存的设置更改"
          style="width: 440px; max-width: 94vw"
          @update:show="(v: boolean) => { if (!v) pendingLeaveAction = null }"
        >
          <div>你在「系统与 AI 设置」中有尚未保存的修改，直接离开将丢失这些更改，确定继续吗？</div>
          <template #footer>
            <NSpace justify="end">
              <NButton @click="pendingLeaveAction = null">留在本页</NButton>
              <NButton type="error" @click="confirmLeaveSettings">放弃更改并离开</NButton>
            </NSpace>
          </template>
        </NModal>
      </div>
    </NMessageProvider>
  </NConfigProvider>
</template>

<style scoped>
.app-shell {
  display: flex;
  flex-direction: column;
  width: 100%;
  height: 100dvh;
  overflow: hidden;
  background: var(--pc-bg);
  color: var(--pc-text);
}
.topbar {
  min-height: 52px;
  padding: 6px 16px;
  border-bottom: 1px solid var(--pc-border);
  background: var(--pc-sidebar);
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px 14px;
  flex-shrink: 0;
}
.topbar-left,
.topbar-right {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}
.icon-btn {
  width: 28px;
  height: 28px;
  border-radius: 6px;
  border: 1px solid transparent;
  background: transparent;
  color: var(--pc-muted);
  display: grid;
  place-items: center;
  cursor: pointer;
}
.icon-btn:hover {
  color: var(--pc-text);
  background: var(--pc-hover);
}
.brand-wrap {
  display: flex;
  align-items: center;
  gap: 8px;
}
.brand-mark {
  width: 28px;
  height: 28px;
  border-radius: 7px;
  background: #ffffff;
  border: 1px solid var(--pc-border);
  padding: 2px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
  overflow: hidden;
}
.brand-logo {
  width: 100%;
  height: 100%;
  object-fit: contain;
  display: block;
}
.brand {
  font-weight: 600;
  font-size: 14px;
  letter-spacing: -0.01em;
}
.dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  flex-shrink: 0;
}
.dot-green {
  background: var(--pc-green);
}
.dot-muted {
  background: var(--pc-muted);
}
.disc-pill-btn {
  height: 30px;
  padding: 0 10px;
  border-radius: 7px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  color: var(--pc-text);
  font-size: 12px;
  display: inline-flex;
  align-items: center;
  gap: 7px;
  cursor: pointer;
  transition: border-color 0.15s, background-color 0.15s;
}
.disc-pill-btn:hover {
  border-color: var(--pc-border-strong);
  background: var(--pc-hover);
}
.disc-count {
  padding: 1px 6px;
  border-radius: 5px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
  font-size: var(--pc-fs-meta);
  font-weight: 600;
}
.quiet-btn {
  height: 30px;
  padding: 0 9px;
  border-radius: 7px;
  border: 1px solid transparent;
  background: transparent;
  color: var(--pc-muted);
  font-size: 12px;
  display: inline-flex;
  align-items: center;
  gap: 5px;
  cursor: pointer;
}
.quiet-btn:hover {
  color: var(--pc-text);
  background: var(--pc-hover);
}
.add-device-btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 34px;
  padding: 0 14px;
  border: 1px solid color-mix(in srgb, var(--pc-blue) 44%, transparent);
  border-radius: 7px;
  background: color-mix(in srgb, var(--pc-blue) 11%, var(--pc-sidebar));
  color: var(--pc-blue);
  font-family: inherit;
  font-size: 13px;
  font-weight: 600;
  cursor: pointer;
  transition: background-color .15s;
}
.add-device-btn:hover {
  background: color-mix(in srgb, var(--pc-blue) 20%, var(--pc-sidebar));
}
.workspace {
  flex: 1;
  min-height: 0;
  display: flex;
  position: relative;
  overflow: hidden;
}
.sidebar-backdrop {
  display: none;
}
.sidebar {
  width: 192px;
  border-right: 1px solid var(--pc-border);
  background: var(--pc-sidebar);
  display: flex;
  flex-direction: column;
  padding: 12px 9px;
  gap: 12px;
  flex-shrink: 0;
  z-index: 25;
  transition: width 0.15s ease, transform 0.18s ease;
}
.sidebar.collapsed {
  width: 54px;
  padding: 12px 7px;
}
@media (max-width: 768px) {
  .sidebar {
    position: absolute;
    top: 0;
    left: 0;
    bottom: 0;
    width: 224px;
    box-shadow: 0 12px 32px rgba(0, 0, 0, 0.35);
    transform: translateX(0);
  }
  .sidebar.collapsed {
    width: 224px;
    padding: 12px 9px;
    transform: translateX(-105%);
    pointer-events: none;
  }
  .sidebar-backdrop {
    display: block;
    position: absolute;
    inset: 0;
    background: rgba(0, 0, 0, 0.45);
    z-index: 20;
  }
}
.nav-list {
  display: flex;
  flex-direction: column;
  gap: 3px;
}
.nav-item {
  position: relative;
  display: flex;
  align-items: center;
  gap: 9px;
  padding: 8px 10px;
  border: 1px solid transparent;
  border-radius: 7px;
  background: transparent;
  color: var(--pc-muted);
  cursor: pointer;
  font-size: 13px;
  text-align: left;
  transition: all 0.15s;
}
.nav-item:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}
.nav-item:hover:not(:disabled) {
  background: var(--pc-hover);
  color: var(--pc-text);
}
.nav-item.active {
  background: var(--pc-surface);
  border-color: var(--pc-border);
  color: var(--pc-text);
  font-weight: 500;
}
.nav-icon {
  flex-shrink: 0;
}
.nav-badge-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--pc-info);
  flex-shrink: 0;
  margin-left: auto;
}
.sidebar.collapsed .nav-badge-dot {
  position: absolute;
  top: 6px;
  right: 6px;
  margin-left: 0;
}
.group-section {
  border-top: 1px solid var(--pc-border);
  padding-top: 10px;
  display: flex;
  flex-direction: column;
  gap: 2px;
  overflow-y: auto;
}
.group-title {
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
  padding: 0 8px 4px;
}
.group-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 5px 8px;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--pc-muted);
  font-size: 12px;
  cursor: pointer;
}
.group-item:hover,
.group-item.active {
  background: var(--pc-surface);
  color: var(--pc-text);
}
.truncate {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.telemetry-box {
  margin-top: auto;
  padding: 10px;
  border-radius: 8px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
  display: flex;
  flex-direction: column;
  gap: 3px;
  font-size: var(--pc-fs-meta);
  width: 100%;
  text-align: left;
  color: inherit;
  font-family: inherit;
}
.telemetry-btn {
  cursor: pointer;
  transition: border-color .15s, background-color .15s;
}
.telemetry-btn:hover {
  border-color: var(--pc-border-strong);
  background: var(--pc-hover);
}
.telemetry-row {
  display: flex;
  justify-content: space-between;
  font-weight: 600;
}
.telemetry-sub {
  color: var(--pc-muted);
}
.main-pane {
  flex: 1;
  min-width: 0;
  min-height: 0;
  padding: 16px 20px;
  overflow-y: auto;
}
.main-pane.fixed-mode {
  overflow: hidden;
  padding: 12px 16px;
  display: flex;
  flex-direction: column;
}
.global-conn-banner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 8px 12px;
  margin-bottom: 12px;
  border-radius: 8px;
  border: 1px solid rgba(248, 113, 113, 0.35);
  background: rgba(248, 113, 113, 0.12);
  color: var(--pc-text);
  font-size: var(--pc-fs-meta);
}
.conn-banner-text {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}
.conn-sync-time {
  color: var(--pc-muted);
}
.fw-pill-btn {
  font-weight: 500;
}
.update-pill-btn {
  border-color: color-mix(in srgb, var(--pc-info) 45%, transparent);
  font-weight: 500;
}
.dot-info {
  background: var(--pc-info);
}
.fw-tone-running {
  border-color: color-mix(in srgb, var(--pc-info) 45%, transparent);
}
.fw-tone-warning {
  border-color: color-mix(in srgb, var(--pc-amber) 45%, transparent);
}
.fw-tone-error {
  border-color: color-mix(in srgb, var(--pc-red) 45%, transparent);
}
.fw-tone-success {
  border-color: color-mix(in srgb, var(--pc-green) 45%, transparent);
}
.dot-running {
  background: var(--pc-info);
  box-shadow: 0 0 0 0 color-mix(in srgb, var(--pc-info) 65%, transparent);
  animation: fw-pulse 1.6s infinite;
}
.dot-warning {
  background: var(--pc-amber);
}
.dot-error {
  background: var(--pc-red);
}
.dot-success {
  background: var(--pc-green);
}
@keyframes fw-pulse {
  0% { box-shadow: 0 0 0 0 rgba(56, 189, 248, 0.6); }
  70% { box-shadow: 0 0 0 6px rgba(56, 189, 248, 0); }
  100% { box-shadow: 0 0 0 0 rgba(56, 189, 248, 0); }
}
.conn-retry-btn {
  flex-shrink: 0;
  height: 26px;
  padding: 0 10px;
  border-radius: 6px;
  border: 1px solid var(--pc-border-strong);
  background: var(--pc-surface);
  color: var(--pc-text);
  font-size: var(--pc-fs-meta);
  cursor: pointer;
}
.conn-retry-btn:hover:not(:disabled) {
  background: var(--pc-hover);
}
</style>
