<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  NAlert,
  NButton,
  NCode,
  NInput,
  NInputNumber,
  NModal,
  NProgress,
  NRadio,
  NRadioGroup,
  NSelect,
  NSpace,
  NSwitch,
  NTag,
  useMessage,
} from 'naive-ui'
import FirmwareCredential from '../components/FirmwareCredential.vue'
import AuthMethodSelector from '../components/AuthMethodSelector.vue'
import { api } from '../api/client'
import { useConsoleStore } from '../stores/console'
import { renderMarkdown } from '../utils/markdown'
import type { SettingsTab } from '../stores/console'
import type {
  DefaultCredentialsConfig,
  DefaultCredentialsImpact,
  DefaultCredentialsSyncMode,
  DiscoveryConfig,
  KnownHostRecord,
  MCPInfo,
  NetworkInterfaceInfo,
} from '../types'

const store = useConsoleStore()
const message = useMessage()
const activeTab = computed<SettingsTab>({
  get: () => store.settingsTab,
  set: (v) => {
    store.settingsTab = v
  },
})

const mcpLoading = ref(false)
const mcpError = ref('')
const hostsLoading = ref(false)
const hostsError = ref('')
const discLoading = ref(false)
const discError = ref('')
const credLoading = ref(false)
const credError = ref('')

const mcpInfo = ref<MCPInfo | null>(null)
const knownHosts = ref<KnownHostRecord[]>([])
const discConfig = ref<DiscoveryConfig | null>(null)
const discBaseline = ref<DiscoveryConfig | null>(null)
const credConfig = ref<DefaultCredentialsConfig | null>(null)
const credBaseline = ref<DefaultCredentialsConfig | null>(null)
const credPassword = ref('')
const credSyncMode = ref<DefaultCredentialsSyncMode>('new_only')
const credImpact = ref<DefaultCredentialsImpact | null>(null)
const update = computed(() => store.updateInfo)
const updateExecutable = ref('')
const startedFromDownloads = computed(() => /[\\/](Downloads|下载)[\\/]/i.test(updateExecutable.value))
const updateBusy = ref(false)
const autoCheckBusy = ref(false)
const updateStatus = ref('')
const updateRestarting = ref(false)
const renderedReleaseNotes = computed(() => renderMarkdown(update.value?.notes || ''))
const hasActiveTasksBeforeRestart = computed(
  () =>
    store.firmwareSummary?.tone === 'running' ||
    Object.keys(store.heldLeases).length > 0 ||
    Boolean(store.activeControlDeviceId),
)
const pendingLeaveTab = ref<SettingsTab | null>(null)
const updateConfirmOpen = ref(false)
const progress = ref<Awaited<ReturnType<typeof api.updateProgress>> | null>(null)
let progressController: AbortController | undefined

const progressLabel = computed(() => {
  switch (progress.value?.stage) {
    case 'downloading': return '正在下载更新'
    case 'verifying': return '正在校验安装包'
    case 'installing': return '正在替换程序文件'
    case 'restarting': return '正在重启服务'
    default: return '正在确认版本'
  }
})
const downloadPercent = computed(() => {
  const p = progress.value
  return p && p.total > 0 ? Math.min(100, Math.floor(p.downloaded * 100 / p.total)) : 0
})

function formatSize(bytes: number) {
  return (bytes / 1024 / 1024).toFixed(1) + ' MiB'
}

function formatCheckedAt(ts?: string) {
  if (!ts) return ''
  const d = new Date(ts)
  if (Number.isNaN(d.getTime())) return ''
  return d.toLocaleString('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false,
  })
}

async function pollUpdateProgress(signal: AbortSignal) {
  while (!signal.aborted) {
    await new Promise((resolve) => setTimeout(resolve, 350))
    if (signal.aborted) return
    try {
      const status = await api.updateProgress(signal)
      if (!signal.aborted && status.stage !== 'idle' && status.stage !== 'failed') progress.value = status
    } catch {
      // The install request reports errors, including a rejected or changed version.
    }
  }
}

async function checkUpdate() {
  updateBusy.value = true
  updateStatus.value = ''
  try {
    const info = await store.refreshUpdate(true)
    if (!info.available) {
      updateStatus.value = info.latest ? '当前没有可用更新' : 'GitHub 尚未发布正式版本'
    }
  } catch (err) {
    message.error(`检查更新失败：${err instanceof Error ? err.message : String(err)}`)
  } finally {
    updateBusy.value = false
  }
}

async function toggleAutoCheck(enabled: boolean) {
  if (autoCheckBusy.value) return
  autoCheckBusy.value = true
  try {
    await store.setUpdateAutoCheck(enabled)
  } catch (err) {
    message.error(`保存自动检查设置失败：${err instanceof Error ? err.message : String(err)}`)
  } finally {
    autoCheckBusy.value = false
  }
}

function requestInstallUpdate() {
  if (!update.value?.latest) return
  updateConfirmOpen.value = true
}

async function waitForRestartAndReload(targetVersion: string) {
  for (let i = 0; i < 25; i++) {
    await new Promise((resolve) => setTimeout(resolve, 800))
    try {
      const info = await api.updateProgress(AbortSignal.timeout(1500))
      if (info.current === targetVersion) {
        updateStatus.value = `已重启至 ${info.current}，正在刷新页面...`
        window.location.reload()
        return
      }
    } catch {
      // Service is still restarting.
    }
  }
  updateStatus.value = '更新已安装，请确认新窗口已启动后手动刷新页面。'
}

async function confirmInstallUpdate() {
  const version = update.value?.latest
  if (!version || updateBusy.value) return
  updateBusy.value = true
  updateStatus.value = ''
  progress.value = null
  progressController = new AbortController()
  void pollUpdateProgress(progressController.signal)
  try {
    await api.installUpdate(version)
    updateRestarting.value = true
    updateStatus.value = '更新已安装，PrinterConsole 正在重启并等待服务恢复...'
    void waitForRestartAndReload(version)
  } catch (err) {
    updateStatus.value = `安装更新失败：${err instanceof Error ? err.message : String(err)}`
    message.error(updateStatus.value)
  } finally {
    updateConfirmOpen.value = false
    progressController.abort()
    progressController = undefined
    updateBusy.value = false
  }
}

function cloneCred(src: DefaultCredentialsConfig): DefaultCredentialsConfig {
  return { ...src }
}

function cloneDisc(src: DiscoveryConfig): DiscoveryConfig {
  return {
    ...src,
    selected_interfaces: [...(src.selected_interfaces ?? [])],
  }
}

const isCredDirty = computed(() => {
  if (!credConfig.value || !credBaseline.value) return false
  if (credPassword.value.length > 0) return true
  return JSON.stringify(credConfig.value) !== JSON.stringify(credBaseline.value)
})

const isDiscDirty = computed(() => {
  if (!discConfig.value || !discBaseline.value) return false
  return JSON.stringify(discConfig.value) !== JSON.stringify(discBaseline.value)
})

watch(
  [isCredDirty, isDiscDirty],
  ([cred, disc]) => {
    store.settingsDirty = cred || disc
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  store.settingsDirty = false
})

function resetCredDraft() {
  if (credBaseline.value) {
    credConfig.value = cloneCred(credBaseline.value)
  }
  credPassword.value = ''
}

function resetDiscDraft() {
  if (discBaseline.value) {
    discConfig.value = cloneDisc(discBaseline.value)
  }
}

function selectSettingsTab(nextTab: SettingsTab) {
  if (nextTab === activeTab.value) return
  const leavingDirty =
    (activeTab.value === 'credentials' && isCredDirty.value) ||
    (activeTab.value === 'discovery' && isDiscDirty.value)
  if (leavingDirty) {
    pendingLeaveTab.value = nextTab
    return
  }
  activeTab.value = nextTab
}

function confirmLeaveDirtyTab() {
  if (!pendingLeaveTab.value) return
  if (activeTab.value === 'credentials') resetCredDraft()
  if (activeTab.value === 'discovery') resetDiscDraft()
  activeTab.value = pendingLeaveTab.value
  pendingLeaveTab.value = null
}
const confirmSyncModalOpen = ref(false)
const savingCred = ref(false)
const interfaces = ref<NetworkInterfaceInfo[]>([])
const savingDisc = ref(false)
const savingMcp = ref(false)
const revealedToken = ref<string | null>(null)
const showToken = computed(() => revealedToken.value !== null)
let revealHideTimer: number | null = null
const mcpMode = ref<'http' | 'stdio'>('http')
const showMcpGuide = ref(false)
const pendingSensitiveCopyKind = ref<'prompt' | 'config' | 'token' | null>(null)
const mcpTokenConfirmAction = ref<'rotate' | 'revoke' | null>(null)
const mutatingToken = ref(false)

onBeforeUnmount(() => {
  progressController?.abort()
  if (revealHideTimer !== null) {
    clearTimeout(revealHideTimer)
    revealHideTimer = null
  }
})

const tabs: { key: SettingsTab; label: string }[] = [
  { key: 'all', label: '全部设置' },
  { key: 'mcp', label: 'AI 与 MCP' },
  { key: 'credentials', label: '全局默认凭据' },
  { key: 'discovery', label: '局域网发现' },
  { key: 'known_hosts', label: 'SSH 主机指纹' },
  { key: 'updates', label: '软件更新' },
]

async function loadMcpModule() {
  mcpLoading.value = true
  mcpError.value = ''
  try {
    mcpInfo.value = await api.getMcpInfo()
  } catch (err: any) {
    mcpError.value = err?.message || '读取 MCP 配置失败'
  } finally {
    mcpLoading.value = false
  }
}

async function loadKnownHostsModule() {
  hostsLoading.value = true
  hostsError.value = ''
  try {
    const kh = await api.listKnownHosts()
    knownHosts.value = kh.known_hosts ?? []
  } catch (err: any) {
    hostsError.value = err?.message || '读取已信任主机指纹失败'
  } finally {
    hostsLoading.value = false
  }
}

async function loadDiscoveryModule() {
  discLoading.value = true
  discError.value = ''
  try {
    const [dc, ifRes, st] = await Promise.all([
      api.getDiscoveryConfig(),
      api.listDiscoveryInterfaces().catch(() => ({ interfaces: [] as NetworkInterfaceInfo[] })),
      api.getDiscoveryStatus().catch(() => null),
    ])
    discBaseline.value = cloneDisc(dc)
    discConfig.value = cloneDisc(dc)
    interfaces.value = ifRes.interfaces ?? []
    if (st) store.discoveryStatus = st
  } catch (err: any) {
    discError.value = err?.message || '读取局域网发现配置失败'
  } finally {
    discLoading.value = false
  }
}

async function loadCredentialsModule() {
  credLoading.value = true
  credError.value = ''
  try {
    const [cc, impact] = await Promise.all([
      api.getDefaultCredentials(),
      api.getDefaultCredentialsImpact().catch(() => null),
    ])
    credBaseline.value = cloneCred(cc)
    credConfig.value = cloneCred(cc)
    store.defaultCredentials = cloneCred(cc)
    credImpact.value = impact
  } catch (err: any) {
    credError.value = err?.message || '读取全局默认凭据失败'
  } finally {
    credLoading.value = false
  }
}

async function load() {
  await Promise.allSettled([
    api.updateProgress().then((status) => {
      updateExecutable.value = status.executable
    }),
    store.updateInfo === null ? store.refreshUpdate(false).catch(() => null) : Promise.resolve(null),
    loadMcpModule(),
    loadKnownHostsModule(),
    loadDiscoveryModule(),
    loadCredentialsModule(),
  ])
}

onMounted(load)

const ifaceOptions = computed(() =>
  interfaces.value
    .filter((i) => i.up && !i.loopback)
    .map((i) => ({
      label: `${i.name} [${i.kind}] ${i.ipv4s.join(', ') || '(无IPv4)'}${i.recommended ? ' ★推荐' : ''}`,
      value: i.name,
    })),
)

async function toggleMcpEnabled(val: boolean) {
  savingMcp.value = true
  try {
    mcpInfo.value = await api.updateMcpEnabled(val)
    message.success(val ? '已允许 AI 客户端通过 MCP 访问' : '已关闭 AI MCP 访问')
  } catch (err: any) {
    message.error(err?.message || '更新 MCP 状态失败')
  } finally {
    savingMcp.value = false
  }
}

async function executeSaveCredentials() {
  if (!credConfig.value) return
  savingCred.value = true
  try {
    const res = await store.saveDefaultCredentials({
      ssh_port: credConfig.value.ssh_port,
      ssh_user: credConfig.value.ssh_user,
      auth_type: credConfig.value.auth_type,
      ssh_key_path: credConfig.value.ssh_key_path,
      password: credPassword.value || undefined,
      vnc_port: credConfig.value.vnc_port,
      x11_display: credConfig.value.x11_display,
      xauthority_path: credConfig.value.xauthority_path,
      use_as_sudo: credConfig.value.use_as_sudo,
      apply_to_existing: credSyncMode.value === 'sync_all_inherited',
      sync_mode: credSyncMode.value,
    })
    credBaseline.value = cloneCred(res)
    credConfig.value = cloneCred(res)
    credPassword.value = ''
    confirmSyncModalOpen.value = false
    credImpact.value = await api.getDefaultCredentialsImpact().catch(() => credImpact.value)
    const suffix =
      credSyncMode.value === 'sync_all_inherited'
        ? '，并已同步至未单独配置凭据的设备'
        : credSyncMode.value === 'retry_auth_failed'
          ? '，并已触发认证失败设备重连'
          : '（未修改或断开已有设备连接）'
    message.success(`全局默认账户凭据已保存${suffix}`)
  } catch (err: any) {
    message.error(err?.message || '保存全局凭据失败')
  } finally {
    savingCred.value = false
  }
}

async function saveCredentialsConfig() {
  if (!credConfig.value) return
  credImpact.value = await api.getDefaultCredentialsImpact().catch(() => credImpact.value)
  if (
    credSyncMode.value === 'sync_all_inherited' &&
    credImpact.value &&
    (credImpact.value.active_streaming_count > 0 || credImpact.value.active_ssh_count > 0)
  ) {
    confirmSyncModalOpen.value = true
    return
  }
  await executeSaveCredentials()
}

async function clearSavedDefaultPassword() {
  if (!credConfig.value) return
  savingCred.value = true
  try {
    const res = await store.saveDefaultCredentials({
      ssh_port: credConfig.value.ssh_port,
      ssh_user: credConfig.value.ssh_user,
      auth_type: credConfig.value.auth_type,
      ssh_key_path: credConfig.value.ssh_key_path,
      clear_password: true,
      vnc_port: credConfig.value.vnc_port,
      x11_display: credConfig.value.x11_display,
      xauthority_path: credConfig.value.xauthority_path,
      use_as_sudo: credConfig.value.use_as_sudo,
      apply_to_existing: false,
      sync_mode: 'new_only',
    })
    credBaseline.value = cloneCred(res)
    credConfig.value = cloneCred(res)
    credPassword.value = ''
    message.info('已清除全局默认密码')
  } finally {
    savingCred.value = false
  }
}

async function saveDiscoveryConfig() {
  if (!discConfig.value) return
  savingDisc.value = true
  try {
    const updated = await api.updateDiscoveryConfig(discConfig.value)
    discBaseline.value = cloneDisc(updated)
    discConfig.value = cloneDisc(updated)
    await loadDiscoveryModule()
    message.success('Moonraker 自动发现配置已保存')
  } catch (err: any) {
    message.error(err?.message || '保存配置失败')
  } finally {
    savingDisc.value = false
  }
}

const hasMcpToken = computed(() => mcpInfo.value?.has_token ?? Boolean(mcpInfo.value?.token_masked || mcpInfo.value?.token))

const maskedToken = computed(() => {
  if (!hasMcpToken.value) return '已撤销（无有效令牌）'
  if (revealedToken.value) return revealedToken.value
  return mcpInfo.value?.token_masked || '••••••••••••'
})

function buildAiSetupPrompt(tok: string) {
  const ep = mcpInfo.value?.endpoint || 'http://127.0.0.1:8080/mcp'
  return `请将 Printer Console 添加为本机的 MCP 服务器（名称 \`printer-console\`，传输方式 Streamable HTTP，Endpoint：\`${ep}\`，请求头 \`Authorization: Bearer ${tok}\`），写入当前 AI 客户端的 MCP 配置，并说明如何重载使其生效。`
}

function buildMcpHttpSnippet(tok: string) {
  const ep = mcpInfo.value?.endpoint || 'http://127.0.0.1:8080/mcp'
  return JSON.stringify(
    {
      mcpServers: {
        'printer-console': {
          url: ep,
          headers: {
            Authorization: `Bearer ${tok}`,
          },
        },
      },
    },
    null,
    2,
  )
}

function buildMcpStdioSnippet(tok: string) {
  const bin = mcpInfo.value?.adapter_path || 'printer-console-mcp-adapter-windows-amd64.exe'
  const srv = mcpInfo.value?.server_url || 'http://127.0.0.1:8080'
  return `"${bin}" --server ${srv} --token ${tok}`
}

const aiSetupPrompt = computed(() => buildAiSetupPrompt(revealedToken.value || '<MCP_TOKEN>'))
const mcpHttpSnippet = computed(() => buildMcpHttpSnippet(revealedToken.value || '<MCP_TOKEN>'))
const mcpStdioSnippet = computed(() => buildMcpStdioSnippet(revealedToken.value || '<MCP_TOKEN>'))

function setRevealedToken(tok: string | null) {
  if (revealHideTimer !== null) {
    clearTimeout(revealHideTimer)
    revealHideTimer = null
  }
  revealedToken.value = tok
  if (tok) {
    revealHideTimer = window.setTimeout(() => {
      revealedToken.value = null
      revealHideTimer = null
    }, 30000)
  }
}

async function toggleRevealToken() {
  if (revealedToken.value) {
    setRevealedToken(null)
    return
  }
  if (!hasMcpToken.value) {
    message.warning('当前没有有效令牌，请先轮换生成新令牌')
    return
  }
  try {
    const res = await api.revealMcpToken()
    setRevealedToken(res.token)
  } catch (err: any) {
    message.error(err?.message || '获取令牌失败')
  }
}

async function copyText(val: string, label: string) {
  try {
    await navigator.clipboard.writeText(val)
    message.success(`已复制${label}`)
  } catch (err: any) {
    message.error(err?.message || `复制${label}失败，请检查浏览器剪贴板权限`)
  }
}

async function executeSensitiveCopy() {
  const kind = pendingSensitiveCopyKind.value
  if (!kind) return
  try {
    let tok = revealedToken.value
    if (!tok) {
      const res = await api.revealMcpToken()
      tok = res.token
    }
    if (!tok) {
      message.warning('当前没有有效令牌')
      return
    }
    if (kind === 'token') {
      await copyText(tok, '完整 MCP 令牌')
    } else if (kind === 'prompt') {
      await copyText(buildAiSetupPrompt(tok), '完整 AI 配置指令（含敏感令牌）')
    } else {
      const content = mcpMode.value === 'http' ? buildMcpHttpSnippet(tok) : buildMcpStdioSnippet(tok)
      await copyText(content, '完整客户端配置（含敏感令牌）')
    }
    pendingSensitiveCopyKind.value = null
  } catch (err: any) {
    message.error(err?.message || '读取或复制令牌失败')
  }
}

async function executeMcpTokenAction() {
  const action = mcpTokenConfirmAction.value
  if (!action) return
  mutatingToken.value = true
  try {
    setRevealedToken(null)
    if (action === 'rotate') {
      mcpInfo.value = await api.rotateMcpToken()
      message.success('MCP 令牌已轮换，旧令牌与旧 AI 控制租约已失效')
    } else {
      mcpInfo.value = await api.revokeMcpToken()
      message.warning('MCP 令牌已撤销，外部 AI 客户端将无法通过 Bearer 认证')
    }
    mcpTokenConfirmAction.value = null
  } catch (err: any) {
    message.error(err?.message || '操作 MCP 令牌失败')
  } finally {
    mutatingToken.value = false
  }
}

async function removeKnownHost(hostPort: string) {
  await api.deleteKnownHost(hostPort)
  knownHosts.value = knownHosts.value.filter((h) => h.host_port !== hostPort)
  message.info(`已移除 ${hostPort} 的信任记录`)
}

function showSection(tab: Exclude<SettingsTab, 'all'>): boolean {
  return activeTab.value === 'all' || activeTab.value === tab
}
</script>

<template>
  <div class="settings-view">
    <!-- Category Switch Bar -->
    <div class="settings-nav-bar">
      <div class="seg-tabs">
        <NButton
          v-for="t in tabs"
          :key="t.key"
          size="tiny"
          :type="activeTab === t.key ? 'primary' : undefined"
          :secondary="activeTab === t.key"
          :quaternary="activeTab !== t.key"
          @click="selectSettingsTab(t.key)"
        >
          <span>{{ t.label }}</span>
          <span v-if="t.key === 'known_hosts' && knownHosts.length" class="seg-count">{{ knownHosts.length }}</span>
          <span v-if="t.key === 'updates' && store.hasAvailableUpdate" class="seg-dot" aria-hidden="true" />
        </NButton>
      </div>
      <NButton
        v-if="store.settingsReturnNav && store.settingsReturnNav !== 'settings'"
        size="tiny"
        quaternary
        @click="store.returnFromSettings()"
      >
        ← 返回上页
      </NButton>
    </div>

    <section v-if="showSection('updates')" class="setting-section">
      <div class="section-head">
        <span class="section-heading">软件更新</span>
        <span class="section-sub">检查并安装正式发布版本</span>
      </div>
      <div class="setting-group">
        <div class="version-banner">
          <div class="version-summary">
            <div class="status-line">
              <span
                class="status-chip"
                :class="update?.available ? 'available' : update?.checked_at ? 'latest' : 'idle'"
              >
                <span class="status-dot" />
                <span>
                  {{
                    updateRestarting
                      ? '正在重启'
                      : updateBusy && update?.available
                        ? '正在更新'
                        : update?.available
                          ? '发现新版本'
                          : update?.checked_at
                            ? '已是最新版本'
                            : '待检查'
                  }}
                </span>
              </span>
              <span v-if="update" class="version-flow mono">
                <template v-if="update.available">
                  <span class="ver-current">{{ update.current }}</span>
                  <span class="ver-arrow">→</span>
                  <span class="ver-target">{{ update.latest }}</span>
                </template>
                <span v-else class="ver-target">{{ update.current }}</span>
              </span>
            </div>
            <div class="meta-line">
              <span v-if="update?.available && update.size > 0">安装包大小：{{ formatSize(update.size) }}</span>
              <span v-if="update?.checked_at">上次检查：{{ formatCheckedAt(update.checked_at) }}</span>
              <span>更新通道：GitHub Releases (正式版)</span>
              <span>SHA-256 自动校验并重启</span>
            </div>
            <div v-if="updateStatus" role="status" class="status-note">{{ updateStatus }}</div>
          </div>

          <div class="banner-actions">
            <NButton
              size="small"
              :loading="updateBusy && !update?.available"
              :disabled="updateBusy || updateRestarting"
              @click="checkUpdate"
            >
              检查更新
            </NButton>
            <NButton
              v-if="update?.available && !updateRestarting"
              size="small"
              type="primary"
              :loading="updateBusy"
              @click="requestInstallUpdate"
            >
              安装 {{ update.latest }}
            </NButton>
          </div>
        </div>

        <NAlert v-if="startedFromDownloads" type="warning" size="small" :bordered="false" style="margin: 0 16px 14px">
          当前程序从下载目录启动。要更新其他目录中的程序，请先退出当前实例，再从目标目录启动。
        </NAlert>

        <div v-if="update?.available" class="notes-section">
          <div class="notes-header">
            <div class="notes-title">
              <span>发布说明</span>
              <span class="section-sub mono">{{ update.latest }}</span>
            </div>
            <a
              class="release-link"
              :href="'https://github.com/OnlyNa/PrinterConsole/releases/tag/' + update.latest"
              target="_blank"
              rel="noopener noreferrer"
            >
              在 GitHub 查看完整 Release ↗
            </a>
          </div>
          <div v-if="renderedReleaseNotes" class="md-body" v-html="renderedReleaseNotes" />
          <div v-else class="row-desc">此版本未提供更新说明。</div>
        </div>

        <div class="setting-row">
          <div class="row-info">
            <div class="row-title">定期自动检查更新</div>
            <div class="row-desc">启动后延迟 30 秒及每 6 小时在后台静默检查正式版，发现新版本时在顶栏提示</div>
          </div>
          <NSwitch
            :value="update?.auto_check ?? true"
            :loading="autoCheckBusy"
            @update:value="toggleAutoCheck"
          />
        </div>
      </div>
    </section>

    <!-- Section 1: AI / MCP -->
    <section v-if="showSection('mcp')" class="setting-section">
      <div class="section-head">
        <span class="section-heading">AI 访问 (MCP)</span>
        <span class="section-sub">控制本地 AI 客户端的只读观察与交互接入权限</span>
      </div>

      <div class="setting-group">
        <NAlert v-if="mcpError" type="warning" size="small" :bordered="false" style="margin: 8px 12px">
          <NSpace align="center" justify="space-between">
            <span>{{ mcpError }}</span>
            <NButton size="tiny" secondary :loading="mcpLoading" @click="loadMcpModule">重试</NButton>
          </NSpace>
        </NAlert>
        <div v-else-if="mcpLoading && !mcpInfo" class="setting-row">
          <div class="row-text"><div class="row-desc">正在加载 MCP 配置...</div></div>
        </div>
        <div class="setting-row">
          <div class="row-text">
            <div class="row-title">允许 AI 客户端访问</div>
            <div class="row-desc">
              本机的 AI 客户端可通过 MCP 查看打印机发现列表、屏幕截图与导出诊断日志。新设备默认仅授予只读权限（<code>READ_ONLY</code>），人工接管控制租约永远优先。
            </div>
          </div>
          <div class="row-control">
            <NButton size="small" secondary @click="showMcpGuide = true">使用说明</NButton>
            <div class="switch-wrap">
              <NSwitch
                v-if="mcpInfo"
                :value="mcpInfo.enabled"
                :loading="savingMcp"
                @update:value="toggleMcpEnabled"
              />
              <span class="switch-state" :class="{ on: mcpInfo?.enabled }">
                {{ mcpInfo?.enabled ? '已开启' : '已关闭' }}
              </span>
            </div>
          </div>
        </div>

        <div v-if="mcpInfo" class="setting-row">
          <div class="row-text">
            <div class="row-title">访问状态</div>
            <div class="row-desc mono">
              {{
                mcpInfo.enabled
                  ? `已监听 ${mcpInfo.endpoint} · 已管理设备 ${store.devices.length} 台`
                  : '未开启，外部 AI 客户端无法连接 MCP'
              }}
            </div>
          </div>
          <div class="row-control">
            <NTag size="small" :type="mcpInfo.enabled ? 'success' : 'default'" :bordered="false">
              {{ mcpInfo.enabled ? '运行中' : '已关闭' }}
            </NTag>
          </div>
        </div>

        <div v-if="mcpInfo" class="setting-block">
          <div class="block-head">
            <div class="row-text">
              <div class="row-title">交给 AI 配置</div>
              <div class="row-desc">预览默认脱敏（使用 &lt;MCP_TOKEN&gt; 占位符），屏幕共享时不会泄露真实令牌。</div>
            </div>
            <NSpace size="small">
              <NButton size="small" secondary @click="copyText(aiSetupPrompt, '脱敏指令预览')">复制脱敏预览</NButton>
              <NButton
                size="small"
                type="primary"
                :disabled="!hasMcpToken"
                @click="pendingSensitiveCopyKind = 'prompt'"
              >
                复制完整配置（含令牌）
              </NButton>
            </NSpace>
          </div>
          <div class="code-well mono">{{ aiSetupPrompt }}</div>
        </div>

        <div v-if="mcpInfo" class="setting-block">
          <div class="block-head">
            <div class="row-text">
              <div class="row-title">客户端配置</div>
              <div class="row-desc">
                支持 Streamable HTTP 直连（推荐）或 <code>printer-console-mcp-adapter</code> stdio 命令；AI 读取期间主程序需保持运行。
              </div>
            </div>
            <NSpace align="center" size="small">
              <NButton size="tiny" quaternary :disabled="!hasMcpToken" @click="toggleRevealToken">
                {{ showToken ? '隐藏令牌' : '显示令牌' }}
              </NButton>
              <NButton size="tiny" secondary :disabled="!hasMcpToken" @click="pendingSensitiveCopyKind = 'token'">
                复制令牌
              </NButton>
              <NButton size="tiny" secondary @click="mcpMode = mcpMode === 'http' ? 'stdio' : 'http'">
                {{ mcpMode === 'http' ? '切换至 Stdio 命令' : '切换至 HTTP JSON' }}
              </NButton>
              <NButton
                size="small"
                secondary
                :disabled="!hasMcpToken"
                @click="pendingSensitiveCopyKind = 'config'"
              >
                复制完整配置
              </NButton>
              <NButton size="tiny" type="warning" secondary @click="mcpTokenConfirmAction = 'rotate'">
                轮换令牌
              </NButton>
              <NButton
                size="tiny"
                type="error"
                secondary
                :disabled="!hasMcpToken"
                @click="mcpTokenConfirmAction = 'revoke'"
              >
                撤销令牌
              </NButton>
            </NSpace>
          </div>
          <div class="token-line mono">
            Endpoint: {{ mcpInfo.endpoint }} · Token: {{ maskedToken }}
            <span v-if="showToken" style="margin-left: 8px; color: var(--pc-amber)">（明文展示中，30 秒后自动隐藏）</span>
          </div>
          <div class="code-well code-pre">
            <NCode
              :code="mcpMode === 'http' ? mcpHttpSnippet : mcpStdioSnippet"
              :language="mcpMode === 'http' ? 'json' : 'bash'"
              word-wrap
            />
          </div>
        </div>
      </div>
    </section>

    <!-- Section 2: Global Default Credentials -->
    <section v-if="showSection('credentials')" class="setting-section">
      <div class="section-head"><span class="section-heading">固件安装密码</span></div>
      <FirmwareCredential />
    </section>
    <section v-if="showSection('credentials')" class="setting-section">
      <div class="section-head">
        <span class="section-heading">全局默认账户与凭据</span>
        <span class="section-sub">自动发现导入设备及新增设备的默认 SSH / VNC 参数，密码经系统凭据库加密存储</span>
      </div>

      <NAlert v-if="credError" type="warning" size="small" :bordered="false">
        <NSpace align="center" justify="space-between">
          <span>{{ credError }}</span>
          <NButton size="tiny" secondary :loading="credLoading" @click="loadCredentialsModule">重试</NButton>
        </NSpace>
      </NAlert>
      <div v-else-if="credLoading && !credConfig" class="setting-group">
        <div class="setting-row"><div class="row-text"><div class="row-desc">正在加载默认凭据配置...</div></div></div>
      </div>

      <div v-if="credConfig" class="setting-group">
        <div class="setting-row">
          <div class="row-text">
            <div class="row-title">SSH 账户与端口</div>
            <div class="row-desc">新建或通过 mDNS 自动授权导入打印机时默认使用的登录用户名和 SSH 端口</div>
          </div>
          <div class="row-control wrap">
            <div class="field-chip">
              <span class="field-label">端口</span>
              <NInputNumber v-model:value="credConfig.ssh_port" size="small" :min="1" :max="65535" style="width: 108px" />
            </div>
            <div class="field-chip">
              <span class="field-label">用户名</span>
              <NInput v-model:value="credConfig.ssh_user" size="small" placeholder="anisoprint" style="width: 180px" />
            </div>
          </div>
        </div>

        <div class="setting-row">
          <div class="row-text">
            <div class="row-title">认证方式与凭据</div>
            <div class="row-desc">统一管理密码、SSH 私钥与 Agent 认证；留空密码提交保留已有加密凭据</div>
            <NSpace v-if="credConfig.has_password" size="small" style="margin-top: 6px">
              <NTag size="small" type="success" :bordered="false">已保存默认密码</NTag>
              <NButton size="tiny" quaternary type="error" @click="clearSavedDefaultPassword">
                清除已保存密码
              </NButton>
            </NSpace>
          </div>
          <div class="row-control" style="flex: 0 1 420px; width: 100%; max-width: 440px">
            <AuthMethodSelector
              v-model:auth-type="credConfig.auth_type"
              v-model:key-path="credConfig.ssh_key_path"
              v-model:secret="credPassword"
              v-model:use-as-sudo="credConfig.use_as_sudo"
              :has-saved-secret="credConfig.has_password"
              :show-sudo-option="true"
            />
          </div>
        </div>

        <div class="setting-row">
          <div class="row-text">
            <div class="row-title">默认 VNC 与 X11 环境</div>
            <div class="row-desc">打印机端 x11vnc 监听端口、DISPLAY 编号与 Xauthority 授权文件路径</div>
          </div>
          <div class="row-control wrap">
            <div class="field-chip">
              <span class="field-label">VNC</span>
              <NInputNumber v-model:value="credConfig.vnc_port" size="small" :min="1" :max="65535" style="width: 108px" />
            </div>
            <div class="field-chip">
              <span class="field-label">Display</span>
              <NInput v-model:value="credConfig.x11_display" size="small" placeholder=":0" style="width: 76px" />
            </div>
            <NInput
              v-model:value="credConfig.xauthority_path"
              size="small"
              placeholder="/home/anisoprint/.Xauthority"
              style="width: 220px"
            />
          </div>
        </div>

        <div v-if="credConfig.auth_type !== 'agent'" class="setting-row">
          <div class="row-text">
            <div class="row-title">安装 x11vnc 时自动复用默认密码</div>
            <div class="row-desc">卡片内授权安装 x11vnc 时留空 sudo 密码即可自动尝试此全局密码</div>
          </div>
          <div class="row-control">
            <div class="switch-wrap">
              <NSwitch v-model:value="credConfig.use_as_sudo" />
              <span class="switch-state" :class="{ on: credConfig.use_as_sudo }">
                {{ credConfig.use_as_sudo ? '已开启' : '已关闭' }}
              </span>
            </div>
          </div>
        </div>

        <div class="setting-footer cred-sync-footer">
          <div class="cred-sync-box">
            <div class="cred-sync-title">保存后对现有设备的影响范围</div>
            <NRadioGroup v-model:value="credSyncMode">
              <NSpace vertical size="small">
                <NRadio value="new_only">
                  仅用于新增设备（默认，不中断任何现有连接与画面）
                </NRadio>
                <NRadio value="retry_auth_failed">
                  仅重试认证失败设备（{{ credImpact?.auth_failed_count ?? 0 }} 台，不触碰正常在线连接）
                </NRadio>
                <NRadio value="sync_all_inherited">
                  更新所有未单独配置凭据的设备（共 {{ credImpact?.inherited_devices ?? 0 }} 台，将断开并重建其当前 SSH/画面）
                </NRadio>
              </NSpace>
            </NRadioGroup>
            <div v-if="credImpact" class="cred-impact-hint">
              当前已管理 {{ credImpact.total_devices }} 台：未单独配置凭据 {{ credImpact.inherited_devices }} 台，
              其中 SSH 已连接 {{ credImpact.active_ssh_count }} 台、正在传输画面 {{ credImpact.active_streaming_count }} 路
              <template v-if="credImpact.active_streaming_names?.length">
                （{{ credImpact.active_streaming_names.slice(0, 4).join('、') }}{{ credImpact.active_streaming_names.length > 4 ? ' 等' : '' }}）
              </template>
            </div>
          </div>
          <NSpace size="small" align="center">
            <NTag v-if="isCredDirty" size="tiny" type="warning" :bordered="false">有未保存修改</NTag>
            <NButton v-if="isCredDirty" size="small" quaternary @click="resetCredDraft">取消修改</NButton>
            <NButton size="small" type="primary" :loading="savingCred" @click="saveCredentialsConfig">
              保存全局默认凭据
            </NButton>
          </NSpace>
        </div>
      </div>

      <NModal
        v-model:show="confirmSyncModalOpen"
        preset="card"
        title="确认同步更新现有设备凭据"
        style="width: 480px; max-width: 94vw"
      >
        <NAlert type="warning" :bordered="false" style="margin-bottom: 10px">
          将更新 <strong>{{ credImpact?.inherited_devices ?? 0 }}</strong> 台未单独配置凭据的设备参数，
          可能中断当前 <strong>{{ credImpact?.active_streaming_count ?? 0 }}</strong> 路实时画面和
          <strong>{{ credImpact?.active_ssh_count ?? 0 }}</strong> 个活跃 SSH 会话。
        </NAlert>
        <div v-if="credImpact?.active_streaming_names?.length" class="cred-impact-hint">
          当前正在传输画面的设备：{{ credImpact.active_streaming_names.join('、') }}
        </div>
        <template #footer>
          <NSpace justify="end">
            <NButton @click="confirmSyncModalOpen = false">取消</NButton>
            <NButton type="warning" :loading="savingCred" @click="executeSaveCredentials">确认更新并重连</NButton>
          </NSpace>
        </template>
      </NModal>
    </section>

    <!-- Section 3: Moonraker mDNS Discovery -->
    <section v-if="showSection('discovery')" class="setting-section">
      <div class="section-head">
        <span class="section-heading">Moonraker 局域网自动发现</span>
        <span class="section-sub mono">_moonraker._tcp.local.</span>
      </div>

      <div class="setting-group">
        <NAlert v-if="discError" type="warning" size="small" :bordered="false" style="margin: 8px 12px">
          <NSpace align="center" justify="space-between">
            <span>{{ discError }}</span>
            <NButton size="tiny" secondary :loading="discLoading" @click="loadDiscoveryModule">重试</NButton>
          </NSpace>
        </NAlert>
        <div v-else-if="discLoading && !discConfig" class="setting-row">
          <div class="row-text"><div class="row-desc">正在加载发现配置...</div></div>
        </div>
        <div v-if="store.discoveryStatus?.warning" class="setting-row warning-row">
          <div class="row-text">
            <div class="row-title">发现服务提示</div>
            <div class="row-desc">{{ store.discoveryStatus.warning }}</div>
          </div>
        </div>

        <div v-if="store.discoveryStatus" class="telemetry-strip">
          <div class="tele-cell">
            <span class="tele-label">服务状态</span>
            <NTag size="tiny" :type="store.discoveryStatus.running ? 'success' : 'warning'" :bordered="false">
              {{ store.discoveryStatus.running ? '运行中' : '未运行' }}
            </NTag>
          </div>
          <div class="tele-cell">
            <span class="tele-label">活跃网卡</span>
            <span class="tele-val mono">{{ store.discoveryStatus.active_interfaces?.join(', ') || '自动选择中' }}</span>
          </div>
          <div class="tele-cell">
            <span class="tele-label">局域网发现</span>
            <span class="tele-val mono">
              发现记录 {{ store.discoveryStatus.discovered_total }} 条 · 待添加 {{ store.discoveryStatus.unmanaged_count }} 条 · 冲突 {{ store.discoveryStatus.conflict_count }} 条
            </span>
          </div>
          <div class="tele-cell">
            <span class="tele-label">最近刷新</span>
            <span class="tele-val mono">
              {{ store.discoveryStatus.last_refresh_at ? new Date(store.discoveryStatus.last_refresh_at).toLocaleTimeString() : '-' }}
            </span>
          </div>
        </div>

        <template v-if="discConfig">
          <div class="setting-row">
            <div class="row-text">
              <div class="row-title">启用自动发现</div>
              <div class="row-desc">启动后持续监听局域网内打印机的 Moonraker Zeroconf 组播通告与 IP 变更</div>
            </div>
            <div class="row-control">
              <div class="switch-wrap">
                <NSwitch v-model:value="discConfig.enabled" />
                <span class="switch-state" :class="{ on: discConfig.enabled }">
                  {{ discConfig.enabled ? '已开启' : '已关闭' }}
                </span>
              </div>
            </div>
          </div>

          <div class="setting-row">
            <div class="row-text">
              <div class="row-title">已授权设备自动恢复 VNC</div>
              <div class="row-desc">打印机上线或更换 DHCP IP 并完成身份校验后自动重建 SSH 与屏幕连接</div>
            </div>
            <div class="row-control">
              <div class="switch-wrap">
                <NSwitch v-model:value="discConfig.auto_connect_authorized" />
                <span class="switch-state" :class="{ on: discConfig.auto_connect_authorized }">
                  {{ discConfig.auto_connect_authorized ? '已开启' : '已关闭' }}
                </span>
              </div>
            </div>
          </div>

          <div class="setting-row">
            <div class="row-text">
              <div class="row-title">发现网络接口</div>
              <div class="row-desc">留空将自动优选可用物理局域网网卡，跳过 WSL / Docker / VPN 虚拟接口</div>
            </div>
            <div class="row-control" style="min-width: 280px; max-width: 420px; flex: 0 1 360px">
              <NSelect
                v-model:value="discConfig.selected_interfaces"
                size="small"
                multiple
                clearable
                :options="ifaceOptions"
                placeholder="自动选择物理局域网接口"
              />
            </div>
          </div>

          <div class="setting-row">
            <div class="row-text">
              <div class="row-title">查询间隔与并发策略</div>
              <div class="row-desc">控制 mDNS 主动探测周期、在线健康检查周期与同时自动恢复 VNC 的最大并发数</div>
            </div>
            <div class="row-control wrap">
              <div class="field-chip">
                <span class="field-label">查询(s)</span>
                <NInputNumber v-model:value="discConfig.query_interval_sec" size="small" :min="5" :max="600" style="width: 96px" />
              </div>
              <div class="field-chip">
                <span class="field-label">健康(s)</span>
                <NInputNumber v-model:value="discConfig.health_check_interval_sec" size="small" :min="3" :max="300" style="width: 96px" />
              </div>
              <div class="field-chip">
                <span class="field-label">并发VNC</span>
                <NInputNumber v-model:value="discConfig.max_concurrent_auto_vnc" size="small" :min="1" :max="32" style="width: 88px" />
              </div>
            </div>
          </div>

          <div class="setting-footer">
            <span class="muted">修改网卡或间隔配置后点击保存立即生效</span>
            <NSpace size="small" align="center">
              <NTag v-if="isDiscDirty" size="tiny" type="warning" :bordered="false">有未保存修改</NTag>
              <NButton v-if="isDiscDirty" size="small" quaternary @click="resetDiscDraft">取消修改</NButton>
              <NButton size="small" secondary @click="store.triggerMoonrakerRefresh()">立即刷新发现</NButton>
              <NButton size="small" type="primary" :loading="savingDisc" @click="saveDiscoveryConfig">保存发现配置</NButton>
            </NSpace>
          </div>
        </template>
      </div>
    </section>

    <!-- Section 4: Trusted SSH Known Hosts -->
    <section v-if="showSection('known_hosts')" class="setting-section">
      <div class="section-head">
        <span class="section-heading">已信任 SSH 主机指纹</span>
        <span class="section-sub mono">known_hosts · 共 {{ knownHosts.length }} 条</span>
      </div>

      <div class="setting-group">
        <NAlert v-if="hostsError" type="warning" size="small" :bordered="false" style="margin: 8px 12px">
          <NSpace align="center" justify="space-between">
            <span>{{ hostsError }}</span>
            <NButton size="tiny" secondary :loading="hostsLoading" @click="loadKnownHostsModule">重试</NButton>
          </NSpace>
        </NAlert>
        <div v-else-if="hostsLoading && knownHosts.length === 0" class="setting-row">
          <div class="row-text"><div class="row-desc">正在加载已信任主机指纹...</div></div>
        </div>
        <div v-else-if="knownHosts.length === 0" class="setting-row">
          <div class="row-text">
            <div class="row-title">暂无已记录的主机指纹</div>
            <div class="row-desc">首次通过 SSH 连接新打印机并确认指纹后，主机公钥指纹将记录在此处用于防篡改校验。</div>
          </div>
        </div>

        <div v-for="kh in knownHosts" :key="kh.host_port" class="setting-row kh-row">
          <div class="kh-host mono">{{ kh.host_port }}</div>
          <NTag size="tiny" :bordered="false" class="kh-alg">{{ kh.key_type }}</NTag>
          <div class="kh-fp mono" :title="kh.fingerprint_sha256">{{ kh.fingerprint_sha256 }}</div>
          <div class="kh-time mono">{{ new Date(kh.trusted_at).toLocaleString() }}</div>
          <NButton size="tiny" type="error" quaternary @click="removeKnownHost(kh.host_port)">撤销</NButton>
        </div>
      </div>
    </section>

    <NModal v-model:show="showMcpGuide" preset="card" title="MCP 客户端接入使用说明" style="width: 540px; max-width: 94vw">
      <div class="guide-list">
        <div class="guide-item">
          <div class="guide-title">第 1 步：保持 Printer Console 在本机运行</div>
          <div class="guide-desc">
            MCP 服务仅在本机回环地址监听，AI 客户端在查询打印机状态、查看发现列表或截图时需保持本程序处于运行状态。
          </div>
        </div>
        <div class="guide-item">
          <div class="guide-title">第 2 步：用「交给 AI 配置」一键写入（推荐）</div>
          <div class="guide-desc">
            点击设置页的「复制指令」并发送给 Antigravity、Claude Code、Cursor 或 Codex，即可由 AI 自动配置；也可以切换 HTTP JSON / Stdio 命令手动粘贴到客户端 MCP 配置文件中。
          </div>
        </div>
        <div class="guide-item">
          <div class="guide-title">第 3 步：安全边界与人工接管权限</div>
          <div class="guide-desc">
            新设备默认 AI 权限为 <code>READ_ONLY</code>（仅读状态、截图与诊断，禁止操作屏幕）。仅当您需要 AI 协助操作测试机时，才可在设备编辑页将其设为 <code>INTERACTIVE</code>；人工在网页点击「人工接管」可随时抢回控制权。
          </div>
        </div>
      </div>
      <template #footer>
        <NSpace justify="end">
          <NButton type="primary" size="small" @click="showMcpGuide = false">知道了</NButton>
        </NSpace>
      </template>
    </NModal>

    <NModal
      :show="pendingSensitiveCopyKind !== null"
      preset="card"
      title="复制含敏感令牌的配置"
      style="width: 440px; max-width: 94vw"
      @update:show="(v: boolean) => { if (!v) pendingSensitiveCopyKind = null }"
    >
      <NAlert type="warning" :bordered="false">
        即将复制到剪贴板的内容包含真实 MCP Bearer 令牌，请勿在屏幕共享或公共聊天窗口粘贴泄露。
      </NAlert>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="pendingSensitiveCopyKind = null">取消</NButton>
          <NButton type="primary" @click="executeSensitiveCopy">确认复制完整内容</NButton>
        </NSpace>
      </template>
    </NModal>

    <NModal
      :show="mcpTokenConfirmAction !== null"
      preset="card"
      :title="mcpTokenConfirmAction === 'rotate' ? '确认轮换 MCP 令牌' : '确认撤销 MCP 令牌'"
      style="width: 460px; max-width: 94vw"
      @update:show="(v: boolean) => { if (!v) mcpTokenConfirmAction = null }"
    >
      <NAlert :type="mcpTokenConfirmAction === 'rotate' ? 'warning' : 'error'" :bordered="false">
        {{
          mcpTokenConfirmAction === 'rotate'
            ? '轮换后会生成全新随机令牌，原有 AI 客户端配置与所有活跃 MCP 控制租约将立即失效。'
            : '撤销后会清除当前令牌并断开所有活跃 MCP 控制租约，直到重新轮换生成新令牌前，所有 MCP 客户端均无法访问。'
        }}
      </NAlert>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="mcpTokenConfirmAction = null">取消</NButton>
          <NButton
            :type="mcpTokenConfirmAction === 'rotate' ? 'warning' : 'error'"
            :loading="mutatingToken"
            @click="executeMcpTokenAction"
          >
            {{ mcpTokenConfirmAction === 'rotate' ? '确认轮换' : '确认撤销' }}
          </NButton>
        </NSpace>
      </template>
    </NModal>

    <NModal
      v-model:show="updateConfirmOpen"
      preset="card"
      :title="updateBusy ? '正在更新至 ' + update?.latest : '确认安装软件更新'"
      :closable="!updateBusy"
      style="width: 440px; max-width: 94vw"
      :mask-closable="!updateBusy"
      :close-on-esc="!updateBusy"
    >
      <div v-if="updateBusy" class="update-progress" role="status">
        <div class="row-title">{{ progressLabel }}</div>
        <NProgress type="line" :percentage="downloadPercent" :show-indicator="false" processing />
        <div v-if="progress && progress.total > 0" class="download-size mono">
          <span>{{ formatSize(progress.downloaded) }} / {{ formatSize(progress.total) }}</span>
          <span>{{ downloadPercent }}%</span>
        </div>
        <div class="row-desc">安装完成后将自动重启，请保持程序运行。</div>
      </div>
      <NAlert v-else type="info" :bordered="false">
        即将安装版本 <strong>{{ update?.latest }}</strong> 并重启 PrinterConsole 服务，期间实时画面会短暂断开。
      </NAlert>
      <NAlert v-if="!updateBusy && hasActiveTasksBeforeRestart" type="warning" :bordered="false" style="margin-top: 10px">
        当前存在进行中的固件升级或设备控制会话，重启将会中断连接。
      </NAlert>
      <div v-if="updateExecutable" class="update-target row-desc">
        将原位更新
        <div class="update-path mono">{{ updateExecutable }}</div>
      </div>
      <template v-if="!updateBusy" #footer>
        <NSpace justify="end">
          <NButton @click="updateConfirmOpen = false">取消</NButton>
          <NButton type="primary" @click="confirmInstallUpdate">确认安装并重启</NButton>
        </NSpace>
      </template>
    </NModal>

    <NModal
      :show="pendingLeaveTab !== null"
      preset="card"
      title="放弃未保存修改？"
      style="width: 420px; max-width: 94vw"
      @update:show="(v: boolean) => { if (!v) pendingLeaveTab = null }"
    >
      <div>当前标签页存在未保存修改，切换标签页将放弃这些变更。</div>
      <template #footer>
        <NSpace justify="end">
          <NButton @click="pendingLeaveTab = null">留在当前页</NButton>
          <NButton type="warning" @click="confirmLeaveDirtyTab">放弃并切换</NButton>
        </NSpace>
      </template>
    </NModal>
  </div>
</template>

<style scoped>
.settings-view {
  max-width: 980px;
  display: flex;
  flex-direction: column;
  gap: 20px;
  padding-bottom: 24px;
}

.settings-nav-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.seg-tabs {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 4px;
  border-radius: 10px;
  background: var(--pc-surface);
  border: 1px solid var(--pc-border);
  flex-wrap: wrap;
}

.seg-tab {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  border: none;
  background: transparent;
  color: var(--pc-muted);
  padding: 5px 12px;
  border-radius: 7px;
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: background 0.15s ease, color 0.15s ease;
}

.seg-tab:hover {
  color: var(--pc-text);
  background: var(--pc-hover);
}

.seg-tab.active {
  background: var(--pc-surface-alt);
  color: var(--pc-text);
  box-shadow: inset 0 0 0 1px var(--pc-border-strong);
}

.seg-count {
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
  font-variant-numeric: tabular-nums;
}

.seg-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--pc-info);
  flex-shrink: 0;
}

.setting-section {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.section-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 12px;
  padding: 0 2px;
  flex-wrap: wrap;
}

.section-heading {
  font-size: 14px;
  font-weight: 600;
  color: var(--pc-text);
}

.section-sub {
  font-size: 12px;
  color: var(--pc-muted);
}

.update-target {
  margin-top: 12px;
}
.update-path {
  font-size: 12px;
  color: var(--pc-text);
  overflow-wrap: anywhere;
  user-select: text;
}
.version-banner {
  padding: 18px 20px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  flex-wrap: wrap;
}
.version-summary {
  display: flex;
  flex-direction: column;
  gap: 8px;
  min-width: 240px;
}
.status-line {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}
.status-chip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 3px 9px;
  border-radius: 999px;
  font-size: 12px;
  font-weight: 600;
}
.status-chip.available {
  background: rgba(59, 130, 246, 0.14);
  color: var(--pc-blue);
}
.status-chip.latest {
  background: rgba(52, 211, 153, 0.12);
  color: var(--pc-green);
}
.status-chip.idle {
  background: var(--pc-hover);
  color: var(--pc-muted);
}
.status-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: currentColor;
}
.version-flow {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  font-size: 15px;
  font-weight: 600;
}
.ver-current {
  color: var(--pc-muted);
  font-weight: 500;
}
.ver-arrow {
  color: var(--pc-muted);
  font-size: 13px;
}
.ver-target {
  color: var(--pc-text);
}
.meta-line {
  display: flex;
  align-items: center;
  gap: 14px;
  font-size: 12px;
  color: var(--pc-muted);
  flex-wrap: wrap;
}
.status-note {
  font-size: 12px;
  color: var(--pc-text-secondary);
}
.banner-actions {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-shrink: 0;
}
.notes-section {
  padding: 18px 20px 20px;
  display: flex;
  flex-direction: column;
  gap: 14px;
}
.notes-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}
.notes-title {
  font-size: 14px;
  font-weight: 600;
  color: var(--pc-text);
  display: flex;
  align-items: center;
  gap: 8px;
}
.release-link {
  font-size: 12px;
  color: var(--pc-green);
  text-decoration: none;
  font-weight: 500;
}
.release-link:hover {
  text-decoration: underline;
}
.md-body {
  font-size: 13.5px;
  line-height: 1.7;
  color: var(--pc-text-secondary);
  overflow-wrap: anywhere;
  user-select: text;
}
.md-body :deep(> *:first-child) {
  margin-top: 0;
}
.md-body :deep(> *:last-child) {
  margin-bottom: 0;
}
.md-body :deep(h1),
.md-body :deep(h2),
.md-body :deep(h3),
.md-body :deep(h4) {
  color: var(--pc-text);
  font-weight: 600;
  margin: 16px 0 8px;
  line-height: 1.35;
}
.md-body :deep(h1) {
  font-size: 17px;
  padding-bottom: 6px;
  border-bottom: 1px solid var(--pc-border);
}
.md-body :deep(h2) {
  font-size: 15px;
  padding-bottom: 5px;
  border-bottom: 1px solid var(--pc-border);
}
.md-body :deep(h3) {
  font-size: 14px;
}
.md-body :deep(p) {
  margin: 8px 0;
}
.md-body :deep(ul),
.md-body :deep(ol) {
  margin: 8px 0;
  padding-left: 20px;
}
.md-body :deep(li) {
  margin: 4px 0;
}
.md-body :deep(li::marker) {
  color: var(--pc-muted);
}
.md-body :deep(strong) {
  color: var(--pc-text);
  font-weight: 600;
}
.md-body :deep(a) {
  color: var(--pc-blue);
  text-decoration: none;
}
.md-body :deep(a:hover) {
  text-decoration: underline;
}
.md-body :deep(code:not(pre code)) {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 12px;
  padding: 2px 6px;
  border-radius: 5px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
  color: var(--pc-text);
}
.md-body :deep(.code-block-wrap) {
  margin: 10px 0;
  border-radius: 8px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  overflow: hidden;
}
.md-body :deep(.code-block-head) {
  padding: 6px 12px;
  border-bottom: 1px solid var(--pc-border);
  font-size: 11px;
  color: var(--pc-muted);
}
.md-body :deep(pre) {
  margin: 0;
  padding: 12px 14px;
  overflow-x: auto;
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 12.5px;
  line-height: 1.55;
  color: var(--pc-text);
}
.md-body :deep(blockquote) {
  margin: 10px 0;
  padding: 8px 14px;
  border-left: 3px solid var(--pc-blue);
  background: rgba(59, 130, 246, 0.1);
  border-radius: 0 6px 6px 0;
  color: var(--pc-text-secondary);
}
.md-body :deep(.table-wrap) {
  margin: 10px 0;
  overflow-x: auto;
  border: 1px solid var(--pc-border);
  border-radius: 8px;
}
.md-body :deep(table) {
  width: 100%;
  border-collapse: collapse;
  font-size: 12.5px;
  text-align: left;
}
.md-body :deep(th) {
  background: var(--pc-surface-alt);
  color: var(--pc-text);
  font-weight: 600;
  padding: 8px 12px;
  border-bottom: 1px solid var(--pc-border);
  white-space: nowrap;
}
.md-body :deep(td) {
  padding: 8px 12px;
  border-top: 1px solid var(--pc-border);
  color: var(--pc-text-secondary);
}
.md-body :deep(tr:hover td) {
  background: var(--pc-hover);
}
.md-body :deep(hr) {
  border: none;
  border-top: 1px solid var(--pc-border);
  margin: 16px 0;
}
.update-progress {
  display: grid;
  gap: 12px;
}
.download-size {
  display: flex;
  justify-content: space-between;
  font-size: 13px;
}

.setting-group {
  border-radius: 12px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  overflow: hidden;
}

.setting-row,
.setting-block {
  padding: 14px 16px;
  display: flex;
  justify-content: space-between;
  gap: 16px;
}

.setting-row {
  align-items: center;
  flex-wrap: wrap;
}

.setting-block {
  flex-direction: column;
  gap: 10px;
}

.setting-group > * + * {
  border-top: 1px solid var(--pc-border);
}

.warning-row {
  background: rgba(245, 158, 11, 0.08);
}

.row-text {
  display: flex;
  flex-direction: column;
  gap: 3px;
  min-width: 220px;
  flex: 1 1 320px;
}

.row-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--pc-text);
}

.row-desc {
  font-size: 12px;
  color: var(--pc-muted);
  line-height: 1.5;
}

.row-control {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-shrink: 0;
}

.row-control.wrap {
  flex-wrap: wrap;
  justify-content: flex-end;
}

.switch-wrap {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.switch-state {
  font-size: 12px;
  color: var(--pc-muted);
  min-width: 38px;
}

.switch-state.on {
  color: var(--pc-green);
  font-weight: 500;
}

.field-chip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.field-label {
  font-size: 12px;
  color: var(--pc-muted);
  white-space: nowrap;
}

.block-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.code-well {
  padding: 10px 12px;
  border-radius: 8px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
  font-size: 12px;
  color: var(--pc-muted);
  line-height: 1.55;
  user-select: all;
}

.code-pre {
  user-select: text;
}

.token-line {
  font-size: 12px;
  color: var(--pc-muted);
}

.telemetry-strip {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(170px, 1fr));
  gap: 12px;
  padding: 12px 16px;
  background: var(--pc-surface-alt);
}

.tele-cell {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.tele-label {
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
}

.tele-val {
  font-size: 12px;
  color: var(--pc-text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.setting-footer {
  padding: 12px 16px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  background: var(--pc-surface-alt);
}

.kh-row {
  padding: 10px 16px;
  display: grid;
  grid-template-columns: 155px auto minmax(160px, 1fr) 155px auto;
  align-items: center;
  gap: 12px;
}

.kh-host {
  font-size: 12px;
  font-weight: 500;
  color: var(--pc-text);
}

.kh-fp {
  font-size: 12px;
  color: var(--pc-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.kh-time {
  font-size: 12px;
  color: var(--pc-muted);
  text-align: right;
}

.muted {
  font-size: 12px;
  color: var(--pc-muted);
}

.guide-list {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.guide-item {
  padding: 12px;
  border-radius: 8px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
}

.guide-title {
  font-weight: 600;
  font-size: 13px;
  margin-bottom: 4px;
}

.guide-desc {
  font-size: 12px;
  color: var(--pc-muted);
  line-height: 1.55;
}

.cred-sync-footer {
  align-items: flex-end;
}

.cred-sync-box {
  display: flex;
  flex-direction: column;
  gap: 8px;
  flex: 1;
  min-width: 280px;
}

.cred-sync-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--pc-text);
}

.cred-impact-hint {
  font-size: 12px;
  color: var(--pc-muted);
  line-height: 1.5;
}

@media (max-width: 780px) {
  .kh-row {
    grid-template-columns: 1fr auto;
  }
  .kh-fp {
    grid-column: 1 / -1;
  }
  .kh-time {
    text-align: left;
  }
}
</style>
