<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { NAlert, NButton, NEmpty, NInput, NPagination, NSelect, NSpace, useMessage } from 'naive-ui'
import PrinterCard from '../components/PrinterCard.vue'
import { useConsoleStore } from '../stores/console'
import type { DeviceView } from '../types'

const emit = defineEmits<{ (e: 'add-device'): void }>()

const store = useConsoleStore()
const message = useMessage()
const overviewRef = ref<HTMLElement | null>(null)
const page = ref(1)
const pageSize = 12
const isFullscreen = ref(false)

function syncFullscreen() {
  isFullscreen.value = document.fullscreenElement === overviewRef.value
}

onMounted(() => document.addEventListener('fullscreenchange', syncFullscreen))
onBeforeUnmount(() => document.removeEventListener('fullscreenchange', syncFullscreen))

const groupOptions = computed(() => [
  { label: `全部分组 (${store.devices.length})`, value: 'ALL' },
  ...store.groups.map((g) => ({ label: `${g.name} (${g.count})`, value: g.name })),
])

const pagedDevices = computed(() => {
  const start = (page.value - 1) * pageSize
  return store.filteredDevices.slice(start, start + pageSize)
})

watch(
  () => store.filteredDevices.length,
  () => {
    const maxPage = Math.max(1, Math.ceil(store.filteredDevices.length / pageSize))
    if (page.value > maxPage) page.value = maxPage
  },
)

async function handleConnect(id: string) {
  try {
    await store.connectStream(id)
  } catch (err: any) {
    message.error(err?.message || '连接设备失败')
  }
}

async function handleDisconnect(id: string) {
  await store.disconnectStream(id)
}

async function handleRevoke(id: string) {
  await store.revokeControl(id)
  message.info('已撤销当前控制权（人工优先接管）')
}

function handleConfirmHostKey(view: DeviceView) {
  if (view.status.host_key_challenge) {
    store.hostKeyPrompt = {
      deviceId: view.device.id,
      deviceName: view.device.name,
      challenge: view.status.host_key_challenge,
    }
  }
}

async function handleInstallVnc(id: string, sudoPassword: string) {
  try {
    await store.startInstallVnc(id, sudoPassword)
    message.info('已开始在对应设备卡片后台安装 x11vnc')
  } catch (err: any) {
    message.error(err?.message || '触发安装 x11vnc 失败')
  }
}

function toggleFullscreen() {
  if (!overviewRef.value) return
  if (document.fullscreenElement) {
    document.exitFullscreen().catch(() => {})
  } else {
    overviewRef.value.requestFullscreen().catch(() => {})
  }
}
</script>

<template>
  <div ref="overviewRef" class="overview-wrap">
    <div class="subbar">
      <div class="subbar-left">
        <NInput
          v-model:value="store.searchQuery"
          size="small"
          clearable
          placeholder="搜索名称 / IP / 分组..."
          style="width: 220px"
        />
        <NSelect
          v-model:value="store.selectedGroup"
          size="small"
          :options="groupOptions"
          style="width: 170px"
        />
        <span class="count-hint">共 {{ store.filteredDevices.length }} 台</span>
      </div>

      <div class="subbar-dock">
        <button class="dock-btn" type="button" @click="store.connectAllFiltered()">
          <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <path d="M21 12a9 9 0 1 1-9-9c2.52 0 4.93 1 6.74 2.74L21 8" />
            <path d="M21 3v5h-5" />
          </svg>
          <span>重连在线</span>
        </button>
        <span class="dock-sep" />
        <button class="dock-btn danger" type="button" @click="store.disconnectAllFiltered()">
          <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <path d="M18.36 6.64a9 9 0 1 1-12.73 0" />
            <line x1="12" y1="2" x2="12" y2="12" />
          </svg>
          <span>全部断开</span>
        </button>
        <span class="dock-sep" />
        <button class="dock-btn" :class="{ active: isFullscreen }" type="button" @click="toggleFullscreen">
          <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
            <polyline points="15 3 21 3 21 9" />
            <polyline points="9 21 3 21 3 15" />
            <line x1="21" y1="3" x2="14" y2="10" />
            <line x1="3" y1="21" x2="10" y2="14" />
          </svg>
          <span>{{ isFullscreen ? '退出全屏' : '全屏' }}</span>
        </button>
      </div>
    </div>

    <NAlert v-if="store.discoveryStatus?.warning" type="warning" size="small" :bordered="false">
      {{ store.discoveryStatus.warning }}
    </NAlert>

    <div v-if="store.filteredDevices.length === 0" class="empty-wrap">
      <NEmpty description="当前筛选下暂无已管理设备，可点击右上角「局域网发现」导入或手动添加">
        <template #extra>
          <NSpace>
            <NButton size="small" secondary @click="store.discoveryDrawerOpen = true">
              查看局域网发现 ({{ store.unmanagedDiscovered.length }})
            </NButton>
            <NButton type="primary" size="small" @click="emit('add-device')">手动添加打印机</NButton>
          </NSpace>
        </template>
      </NEmpty>
    </div>

    <div
      v-else
      class="device-grid"
      :style="{ gridTemplateColumns: `repeat(${store.gridCols}, minmax(0, 1fr))` }"
    >
      <PrinterCard
        v-for="view in pagedDevices"
        :key="view.device.id"
        :view="view"
        :session-id="`${store.tabSessionId}:preview-${view.device.id}`"
        :stream-active="!!store.desiredStreams[view.device.id]"
        @connect="handleConnect"
        @disconnect="handleDisconnect"
        @open-control="(id) => store.openDeviceControl(id)"
        @revoke-control="handleRevoke"
        @confirm-hostkey="handleConfirmHostKey"
        @install-vnc="handleInstallVnc"
        @open-settings="store.nav = 'settings'"
      />
    </div>

    <div v-if="store.filteredDevices.length > pageSize" class="pager-row">
      <NPagination v-model:page="page" :page-size="pageSize" :item-count="store.filteredDevices.length" size="small" />
    </div>
  </div>
</template>

<style scoped>
.overview-wrap {
  display: flex;
  flex-direction: column;
  gap: 14px;
  min-height: 100%;
  background: var(--pc-bg);
}
.subbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px;
}
.subbar-left {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
.count-hint {
  font-size: 12px;
  color: var(--pc-muted);
}
.subbar-dock {
  display: inline-flex;
  align-items: center;
  padding: 3px;
  border-radius: 9px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  gap: 2px;
}
.dock-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 26px;
  padding: 0 10px;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--pc-muted);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: background 0.15s ease, color 0.15s ease;
}
.dock-btn:hover {
  background: var(--pc-hover);
  color: var(--pc-text);
}
.dock-btn.active {
  background: var(--pc-surface-alt);
  color: var(--pc-green);
}
.dock-btn.danger:hover {
  background: rgba(248, 113, 113, 0.12);
  color: var(--pc-red);
}
.dock-sep {
  width: 1px;
  height: 14px;
  background: var(--pc-border);
}
.empty-wrap {
  flex: 1;
  display: grid;
  place-items: center;
  min-height: 360px;
  border: 1px dashed var(--pc-border);
  border-radius: 10px;
  background: var(--pc-surface);
}
.device-grid {
  display: grid;
  gap: 14px;
  align-content: start;
}
@media (max-width: 1080px) {
  .device-grid {
    grid-template-columns: 1fr !important;
  }
}
.pager-row {
  display: flex;
  justify-content: flex-end;
  padding: 4px 0;
}
</style>
