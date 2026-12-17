<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { darkTheme, type GlobalThemeOverrides, NConfigProvider, NMessageProvider } from 'naive-ui'
import logoUrl from './assets/logo.png'
import DiscoveryDrawer from './components/DiscoveryDrawer.vue'
import DiscoveryModal from './components/DiscoveryModal.vue'
import DeviceFormModal from './components/DeviceFormModal.vue'
import CredentialSetupModal from './components/CredentialSetupModal.vue'
import HostKeyModal from './components/HostKeyModal.vue'
import LogExportDrawer from './components/LogExportDrawer.vue'
import { useConsoleStore, type NavSection } from './stores/console'
import type { DefaultCredentialsConfig, Device, StatusFilter } from './types'
import AuditView from './views/AuditView.vue'
import ControlView from './views/ControlView.vue'
import DevicesView from './views/DevicesView.vue'
import OverviewView from './views/OverviewView.vue'
import SettingsView from './views/SettingsView.vue'

const store = useConsoleStore()

const showDeviceModal = ref(false)
const setupDefaults = ref<DefaultCredentialsConfig | null>(null)
const editingDevice = ref<Device | null>(null)
const showDiscoveryModal = ref(false)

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
})

onBeforeUnmount(() => {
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

function selectNav(n: NavSection) {
  store.closeDeviceControl()
  store.nav = n
}

function selectGroupFromSidebar(groupName: string) {
  store.closeDeviceControl()
  store.selectedGroup = groupName
  if (store.nav !== 'devices') {
    store.nav = 'overview'
  }
}

function selectStatusFilter(f: StatusFilter) {
  store.statusFilter = f
  if (f !== 'attention') {
    store.attentionCategory = 'all'
  }
  if (store.activeControlDeviceId || store.nav !== 'overview') {
    store.closeDeviceControl()
    store.nav = 'overview'
  }
}

function selectGridCols(cols: 2 | 3 | 4) {
  store.setGridCols(cols)
  if (store.activeControlDeviceId || store.nav !== 'overview') {
    store.closeDeviceControl()
    store.nav = 'overview'
  }
}
</script>

<template>
  <NConfigProvider :theme="naiveTheme" :theme-overrides="themeOverrides">
    <NMessageProvider>
      <div class="app-shell">
        <header class="topbar">
          <div class="topbar-left">
            <button
              class="icon-btn"
              :title="store.sidebarCollapsed ? '展开导航' : '收起导航'"
              @click="store.sidebarCollapsed = !store.sidebarCollapsed"
            >
              <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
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

            <nav class="seg-strip" aria-label="设备状态过滤">
              <button
                class="seg-btn"
                :class="{ active: store.statusFilter === 'all' }"
                :title="`已管理设备 ${store.devices.length} 台 · 在线 ${store.onlineCount} 台 · 服务就绪 ${store.vncReadyCount} 台`"
                @click="selectStatusFilter('all')"
              >
                <span>已管理</span>
                <span class="mono seg-cnt">{{ store.devices.length }}</span>
              </button>
              <button
                class="seg-btn"
                :class="{ active: store.statusFilter === 'streaming' }"
                :title="`当前窗口实时画面 ${store.liveFrameCount} 台（远端服务就绪 ${store.vncReadyCount} 台 / 设备在线 ${store.onlineCount} 台）`"
                @click="selectStatusFilter('streaming')"
              >
                <span class="dot dot-green" />
                <span>本窗画面</span>
                <span class="mono seg-cnt">{{ store.liveFrameCount }}</span>
              </button>
              <span class="seg-substat mono" title="远端设备在线数 / x11vnc 服务就绪数">
                在线 {{ store.onlineCount }} · 就绪 {{ store.vncReadyCount }}
              </span>
              <button
                class="seg-btn"
                :class="{ active: store.statusFilter === 'attention' }"
                @click="selectStatusFilter('attention')"
              >
                <span
                  class="dot"
                  :class="store.attentionBreakdown.security > 0 || store.attentionBreakdown.auth_failed > 0 ? 'dot-red' : 'dot-amber'"
                />
                <span>待处理</span>
                <span class="mono seg-cnt">{{ store.attentionCount }}</span>
              </button>
              <button
                class="seg-btn"
                :class="{ active: store.statusFilter === 'offline' }"
                @click="selectStatusFilter('offline')"
              >
                <span class="dot dot-red" />
                <span>离线</span>
                <span class="mono seg-cnt">{{ store.offlineCount }}</span>
              </button>
            </nav>
          </div>

          <div class="topbar-right">
            <!-- Single discovery entry point in entire UI -->
            <button
              class="disc-pill-btn"
              :title="`待添加发现记录 ${store.unmanagedDiscovered.length} 条${store.unmanagedConflictCount > 0 ? `（含冲突 ${store.unmanagedConflictCount} 条）` : ''}`"
              @click="store.discoveryDrawerOpen = true"
            >
              <span class="dot" :class="store.unmanagedDiscovered.length > 0 ? 'dot-green' : 'dot-muted'" />
              <span>局域网发现</span>
              <span class="mono disc-count">{{ store.unmanagedDiscovered.length }}</span>
            </button>

            <button
              class="quiet-btn"
              title="配置全局默认账户密码"
              @click="store.openSettings('credentials')"
            >
              <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                <rect x="3" y="11" width="18" height="11" rx="2" />
                <path d="M7 11V7a5 5 0 0 1 10 0v4" />
              </svg>
              <span class="mono">{{ store.defaultCredentials?.ssh_user || '默认凭据' }}</span>
            </button>

            <!-- 2x2 / 3x3 / 4x4 visual grid column switcher -->
            <div class="seg-strip grid-switcher" role="group" aria-label="每行列数">
              <button
                class="grid-icon-btn"
                :class="{ active: store.effectiveGridCols <= 2 }"
                :disabled="2 > store.maxSupportedCols"
                :title="2 > store.maxSupportedCols ? `当前视口宽度仅支持 ${store.maxSupportedCols} 列，拉宽窗口后自动恢复` : '2列视图'"
                @click="selectGridCols(2)"
              >
                <svg width="14" height="14" viewBox="0 0 16 16" fill="currentColor">
                  <rect x="1.5" y="1.5" width="5.5" height="5.5" rx="1.2" />
                  <rect x="9" y="1.5" width="5.5" height="5.5" rx="1.2" />
                  <rect x="1.5" y="9" width="5.5" height="5.5" rx="1.2" />
                  <rect x="9" y="9" width="5.5" height="5.5" rx="1.2" />
                </svg>
              </button>
              <button
                class="grid-icon-btn"
                :class="{ active: store.effectiveGridCols === 3 }"
                :disabled="3 > store.maxSupportedCols"
                :title="3 > store.maxSupportedCols ? `当前视口宽度最多支持 ${store.maxSupportedCols} 列，拉宽窗口后自动恢复` : '3列视图'"
                @click="selectGridCols(3)"
              >
                <svg width="14" height="14" viewBox="0 0 16 16" fill="currentColor">
                  <rect x="1.5" y="1.5" width="3.5" height="3.5" rx="0.8" />
                  <rect x="6.25" y="1.5" width="3.5" height="3.5" rx="0.8" />
                  <rect x="11" y="1.5" width="3.5" height="3.5" rx="0.8" />
                  <rect x="1.5" y="6.25" width="3.5" height="3.5" rx="0.8" />
                  <rect x="6.25" y="6.25" width="3.5" height="3.5" rx="0.8" />
                  <rect x="11" y="6.25" width="3.5" height="3.5" rx="0.8" />
                  <rect x="1.5" y="11" width="3.5" height="3.5" rx="0.8" />
                  <rect x="6.25" y="11" width="3.5" height="3.5" rx="0.8" />
                  <rect x="11" y="11" width="3.5" height="3.5" rx="0.8" />
                </svg>
              </button>
              <button
                class="grid-icon-btn"
                :class="{ active: store.effectiveGridCols === 4 }"
                :disabled="4 > store.maxSupportedCols"
                :title="4 > store.maxSupportedCols ? `当前视口宽度最多支持 ${store.maxSupportedCols} 列，拉宽窗口后自动恢复` : '4列视图'"
                @click="selectGridCols(4)"
              >
                <svg width="14" height="14" viewBox="0 0 16 16" fill="currentColor">
                  <rect x="1" y="1" width="2.6" height="2.6" rx="0.6" />
                  <rect x="4.8" y="1" width="2.6" height="2.6" rx="0.6" />
                  <rect x="8.6" y="1" width="2.6" height="2.6" rx="0.6" />
                  <rect x="12.4" y="1" width="2.6" height="2.6" rx="0.6" />
                  <rect x="1" y="4.8" width="2.6" height="2.6" rx="0.6" />
                  <rect x="4.8" y="4.8" width="2.6" height="2.6" rx="0.6" />
                  <rect x="8.6" y="4.8" width="2.6" height="2.6" rx="0.6" />
                  <rect x="12.4" y="4.8" width="2.6" height="2.6" rx="0.6" />
                  <rect x="1" y="8.6" width="2.6" height="2.6" rx="0.6" />
                  <rect x="4.8" y="8.6" width="2.6" height="2.6" rx="0.6" />
                  <rect x="8.6" y="8.6" width="2.6" height="2.6" rx="0.6" />
                  <rect x="12.4" y="8.6" width="2.6" height="2.6" rx="0.6" />
                  <rect x="1" y="12.4" width="2.6" height="2.6" rx="0.6" />
                  <rect x="4.8" y="12.4" width="2.6" height="2.6" rx="0.6" />
                  <rect x="8.6" y="12.4" width="2.6" height="2.6" rx="0.6" />
                  <rect x="12.4" y="12.4" width="2.6" height="2.6" rx="0.6" />
                </svg>
              </button>
            </div>

            <button
              class="quiet-btn"
              @click="store.setTheme(store.theme === 'dark' ? 'light' : 'dark')"
            >
              {{ store.theme === 'dark' ? '浅色' : '深色' }}
            </button>

            <button class="add-device-btn" aria-haspopup="dialog" @click="openAddDevice">
              <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
                <rect x="3" y="3" width="18" height="18" rx="3" />
                <path d="M3 7h18M10 7v4l2 2 2-2V7M7 17h10M8 21v-4m8 0v4" />
              </svg>
              添加设备
            </button>
          </div>
        </header>

        <div class="workspace">
          <aside class="sidebar" :class="{ collapsed: store.sidebarCollapsed }">
            <nav class="nav-list">
              <button
                class="nav-item"
                :class="{ active: !store.activeControlDeviceId && store.nav === 'overview' }"
                @click="selectNav('overview')"
              >
                <svg class="nav-icon" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
                  <rect x="3" y="3" width="7" height="7" rx="1" />
                  <rect x="14" y="3" width="7" height="7" rx="1" />
                  <rect x="3" y="14" width="7" height="7" rx="1" />
                  <rect x="14" y="14" width="7" height="7" rx="1" />
                </svg>
                <span v-if="!store.sidebarCollapsed">设备总览</span>
              </button>

              <button
                class="nav-item"
                :class="{ active: !store.activeControlDeviceId && store.nav === 'devices' }"
                @click="selectNav('devices')"
              >
                <svg class="nav-icon" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
                  <path d="M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01" />
                </svg>
                <span v-if="!store.sidebarCollapsed">设备与日志</span>
              </button>

              <button
                class="nav-item"
                :class="{ active: !store.activeControlDeviceId && store.nav === 'audit' }"
                @click="selectNav('audit')"
              >
                <svg class="nav-icon" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
                  <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" />
                  <path d="M14 2v6h6M16 13H8M16 17H8" />
                </svg>
                <span v-if="!store.sidebarCollapsed">操作审计</span>
              </button>

              <button
                class="nav-item"
                :class="{ active: !store.activeControlDeviceId && store.nav === 'settings' }"
                @click="selectNav('settings')"
              >
                <svg class="nav-icon" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
                  <circle cx="12" cy="12" r="3" />
                  <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z" />
                </svg>
                <span v-if="!store.sidebarCollapsed">系统与 AI 设置</span>
              </button>
            </nav>

            <div v-if="!store.sidebarCollapsed" class="group-section">
              <div class="group-title">设备分组</div>
              <button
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
        <DiscoveryDrawer @open-subnet-scan="showDiscoveryModal = true" />
        <LogExportDrawer />
        <DeviceFormModal v-model:show="showDeviceModal" :editing="editingDevice" />
        <DiscoveryModal v-model:show="showDiscoveryModal" />
        <HostKeyModal
          :prompt="store.hostKeyPrompt"
          @close="store.closeHostKeyModal()"
          @skip="store.skipCurrentHostKeyPrompt()"
        />
      </div>
    </NMessageProvider>
  </NConfigProvider>
</template>

<style scoped>
.app-shell {
  display: flex;
  flex-direction: column;
  width: 100%;
  height: 100vh;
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
.seg-strip {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 3px;
  border-radius: 8px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
}
.seg-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 4px 9px;
  border-radius: 6px;
  border: none;
  background: transparent;
  color: var(--pc-muted);
  font-size: 12px;
  cursor: pointer;
  transition: color 0.15s, background-color 0.15s;
}
.seg-btn:hover {
  color: var(--pc-text);
}
.seg-btn.active {
  background: var(--pc-surface);
  color: var(--pc-text);
  font-weight: 500;
}
.seg-cnt {
  font-size: var(--pc-fs-meta);
  opacity: 0.85;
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
.dot-amber {
  background: var(--pc-amber);
}
.dot-red {
  background: var(--pc-red);
}
.dot-muted {
  background: var(--pc-muted);
}
.seg-substat {
  font-size: 12px;
  color: var(--pc-muted);
  padding: 0 8px;
  white-space: nowrap;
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
.grid-icon-btn {
  width: 26px;
  height: 24px;
  border-radius: 5px;
  border: none;
  background: transparent;
  color: var(--pc-muted);
  display: grid;
  place-items: center;
  cursor: pointer;
  transition: all 0.15s;
}
.grid-icon-btn:hover:not(:disabled) {
  color: var(--pc-text);
}
.grid-icon-btn:disabled {
  opacity: 0.35;
  cursor: not-allowed;
}
.grid-icon-btn.active {
  background: rgba(52, 211, 153, 0.14);
  color: var(--pc-green);
}
.workspace {
  flex: 1;
  min-height: 0;
  display: flex;
  overflow: hidden;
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
  transition: width 0.15s ease;
}
.sidebar.collapsed {
  width: 54px;
  padding: 12px 7px;
}
.nav-list {
  display: flex;
  flex-direction: column;
  gap: 3px;
}
.nav-item {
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
.nav-item:hover {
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
