<script setup lang="ts">
import { computed, ref } from 'vue'
import { NAlert, NButton, NCheckbox, NDrawer, NDrawerContent, NEmpty, NInput, NSpace, NTag, useMessage } from 'naive-ui'
import { ApiError } from '../api/client'
import { useConsoleStore } from '../stores/console'
import type { ConflictDeviceSummary, DeviceConflictDetails, DeviceView, DiscoveredDeviceRecord } from '../types'

const emit = defineEmits<{ (e: 'open-subnet-scan'): void }>()

const store = useConsoleStore()
const message = useMessage()
const filterQuery = ref('')
const selectedIds = ref<string[]>([])
const importingBatch = ref(false)
const updatingAddressId = ref<string | null>(null)
const drawerWidth = computed(() => Math.min(580, Math.max(320, Math.floor(store.viewportWidth * 0.94))))
const batchProgress = ref({ done: 0, total: 0, succeeded: 0 })
const batchFailedItems = ref<{ id: string; label: string; reason: string }[]>([])
const batchSummary = ref<{ type: 'success' | 'warning'; text: string } | null>(null)

const managedIndex = computed(() => {
  const byMac = new Map<string, DeviceView[]>()
  const byIp = new Map<string, DeviceView[]>()
  for (const v of store.devices) {
    const d = v.device
    const macs = new Set<string>()
    if (d.mac_address) macs.add(d.mac_address.toLowerCase().trim())
    for (const m of d.known_macs || []) {
      const norm = m?.toLowerCase().trim()
      if (norm) macs.add(norm)
    }
    for (const m of macs) {
      const arr = byMac.get(m)
      if (arr) arr.push(v)
      else byMac.set(m, [v])
    }
    const ips = new Set<string>()
    if (d.host) ips.add(d.host.trim())
    for (const ip of d.known_ips || []) {
      const norm = ip?.trim()
      if (norm) ips.add(norm)
    }
    for (const ip of ips) {
      const arr = byIp.get(ip)
      if (arr) arr.push(v)
      else byIp.set(ip, [v])
    }
  }
  return { byMac, byIp }
})

const matchedDevicesById = computed(() => {
  const { byMac, byIp } = managedIndex.value
  const map = new Map<string, DeviceView[]>()
  for (const rec of visibleItems.value) {
    const mac = (rec.mac_address || '').toLowerCase().trim()
    const ip = (rec.primary_ip || '').trim()
    const macHits = mac ? byMac.get(mac) : undefined
    const ipHits = ip ? byIp.get(ip) : undefined
    if (!macHits && !ipHits) {
      map.set(rec.discovery_id, [])
      continue
    }
    if (macHits && !ipHits) {
      map.set(rec.discovery_id, macHits)
      continue
    }
    if (!macHits && ipHits) {
      map.set(rec.discovery_id, ipHits)
      continue
    }
    const merged: DeviceView[] = [...macHits!]
    const seen = new Set(merged.map((v) => v.device.id))
    for (const v of ipHits!) {
      if (!seen.has(v.device.id)) {
        seen.add(v.device.id)
        merged.push(v)
      }
    }
    map.set(rec.discovery_id, merged)
  }
  return map
})

function findMatchingDevices(rec: DiscoveredDeviceRecord): DeviceView[] {
  return matchedDevicesById.value.get(rec.discovery_id) ?? []
}

function isBlockedRecord(rec: DiscoveredDeviceRecord): boolean {
  return rec.identity_conflict || findMatchingDevices(rec).length > 0
}

const visibleItems = computed(() => {
  const q = filterQuery.value.trim().toLowerCase()
  return store.discoveredDevices.filter((d) => {
    if (d.managed_device_id) return false
    if (!q) return true
    return (
      d.service_name.toLowerCase().includes(q) ||
      d.hostname.toLowerCase().includes(q) ||
      d.primary_ip.toLowerCase().includes(q) ||
      (d.mac_address || '').toLowerCase().includes(q)
    )
  })
})

function toggleSelect(id: string, checked: boolean) {
  if (checked) {
    if (!selectedIds.value.includes(id)) selectedIds.value.push(id)
  } else {
    selectedIds.value = selectedIds.value.filter((x) => x !== id)
  }
}

function toggleSelectAll() {
  const selectable = visibleItems.value.filter((d) => !isBlockedRecord(d)).map((d) => d.discovery_id)
  const allSelected = selectable.length > 0 && selectable.every((id) => selectedIds.value.includes(id))
  if (allSelected) {
    selectedIds.value = selectedIds.value.filter((id) => !selectable.includes(id))
  } else {
    const merged = new Set([...selectedIds.value, ...selectable])
    selectedIds.value = Array.from(merged)
  }
}

async function addOne(rec: DiscoveredDeviceRecord, connectAfter: boolean) {
  try {
    const view = await store.authorizeDiscovered(rec.discovery_id)
    selectedIds.value = selectedIds.value.filter((id) => id !== rec.discovery_id)
    message.success(
      view.device.name === view.device.host
        ? `已添加 ${view.device.name}`
        : `已添加 ${view.device.name} (${view.device.host})`,
    )
    if (connectAfter) {
      await store.connectStream(view.device.id).catch(() => {})
    }
  } catch (err: any) {
    if (err instanceof ApiError && err.code === 'device_conflict') {
      const details = err.details as DeviceConflictDetails | undefined
      const first: ConflictDeviceSummary | undefined = details?.existing_devices?.[0]
      message.warning(
        first
          ? `${err.message}（已有设备：${first.name} / ${first.host}）`
          : err.message,
      )
      return
    }
    message.error(err?.message || '添加设备失败')
  }
}

async function handleUpdateAddress(rec: DiscoveredDeviceRecord, targetDeviceId: string) {
  updatingAddressId.value = rec.discovery_id
  try {
    const view = await store.updateDiscoveredAddress(rec.discovery_id, targetDeviceId)
    selectedIds.value = selectedIds.value.filter((id) => id !== rec.discovery_id)
    message.success(`已更新“${view.device.name}”地址为 ${view.device.host}`)
  } catch (err: any) {
    message.error(err?.message || '更新已有设备地址失败')
  } finally {
    updatingAddressId.value = null
  }
}

async function runBatchImport(targetIds: string[]) {
  if (targetIds.length === 0 || importingBatch.value) return
  importingBatch.value = true
  batchFailedItems.value = []
  batchSummary.value = null
  batchProgress.value = { done: 0, total: targetIds.length, succeeded: 0 }

  let succeeded = 0
  let doneCount = 0
  const failures: { id: string; label: string; reason: string }[] = []

  try {
    let cursor = 0
    const workers = Array.from({ length: Math.min(4, targetIds.length) }, async () => {
      while (cursor < targetIds.length) {
        const id = targetIds[cursor++]
        const rec = store.discoveredDevices.find((d) => d.discovery_id === id)
        const label = rec ? `${rec.service_name || rec.hostname || id} (${rec.primary_ip})` : id
        try {
          await store.authorizeDiscovered(id, undefined, { skipRefresh: true })
          succeeded++
          selectedIds.value = selectedIds.value.filter((x) => x !== id)
        } catch (err: any) {
          const reason = err?.message || '导入失败'
          failures.push({ id, label, reason })
        } finally {
          doneCount++
          batchProgress.value = {
            done: doneCount,
            total: targetIds.length,
            succeeded,
          }
        }
      }
    })
    await Promise.all(workers)

    await store.refreshDevices().catch(() => {})
    batchFailedItems.value = failures

    if (failures.length === 0) {
      batchSummary.value = {
        type: 'success',
        text: `已成功导入 ${succeeded} 台打印机（自动继承全局默认凭据）`,
      }
      message.success(batchSummary.value.text)
    } else {
      selectedIds.value = failures.map((f) => f.id)
      batchSummary.value = {
        type: 'warning',
        text: `批量导入完成：成功 ${succeeded} 台，失败 ${failures.length} 台`,
      }
      message.warning(batchSummary.value.text)
    }
  } finally {
    importingBatch.value = false
  }
}

async function addBatch() {
  await runBatchImport([...selectedIds.value])
}

async function retryFailedBatch() {
  const ids = batchFailedItems.value.map((f) => f.id)
  await runBatchImport(ids)
}
</script>

<template>
  <NDrawer v-model:show="store.discoveryDrawerOpen" :width="drawerWidth" placement="right">
    <NDrawerContent closable>
      <template #header>
        <div class="drawer-head-wrap">
          <div class="drawer-title">局域网新发现打印机 · Moonraker ZeroConf</div>
          <div class="drawer-sub">
            添加时自动继承全局默认凭据
          </div>
        </div>
      </template>

      <div class="drawer-body">
        <NAlert v-if="store.discoveryStatus?.warning" type="warning" size="small" :bordered="false">
          <NSpace align="center" justify="space-between">
            <span>{{ store.discoveryStatus.warning }}</span>
            <NButton
              size="tiny"
              quaternary
              @click="store.discoveryDrawerOpen = false; store.openSettings('discovery')"
            >
              前往发现设置
            </NButton>
          </NSpace>
        </NAlert>

        <div class="drawer-toolbar">
          <NInput
            v-model:value="filterQuery"
            size="small"
            clearable
            placeholder="搜索实例名 / IP / MAC..."
            style="flex: 1; min-width: 180px"
          />
          <NSpace size="small">
            <NButton size="small" secondary :loading="store.discoveryRefreshing" @click="store.triggerMoonrakerRefresh()">
              刷新探测
            </NButton>
            <NButton size="small" quaternary @click="emit('open-subnet-scan')">网段兜底扫描</NButton>
          </NSpace>
        </div>

        <div class="batch-row">
          <span class="muted">
            待添加 {{ store.unmanagedDiscovered.length }} 条
            <template v-if="filterQuery.trim()">· 筛选后 {{ visibleItems.length }} 条</template>
            <template v-if="store.unmanagedConflictCount > 0">· 冲突 {{ store.unmanagedConflictCount }} 条</template>
            <template v-if="store.discoveryStatus?.active_interfaces?.length">
              · 网卡 {{ store.discoveryStatus.active_interfaces.join(', ') }}
            </template>
          </span>
          <NSpace size="small">
            <NButton size="tiny" quaternary @click="toggleSelectAll">全选 / 反选</NButton>
            <NButton
              size="tiny"
              type="primary"
              :disabled="selectedIds.length === 0"
              :loading="importingBatch"
              @click="addBatch"
            >
              批量添加 ({{ selectedIds.length }})
            </NButton>
          </NSpace>
        </div>

        <NAlert
          v-if="importingBatch || batchSummary"
          :type="batchSummary?.type || 'info'"
          size="small"
          :bordered="false"
        >
          <div v-if="importingBatch">
            正在批量导入：{{ batchProgress.done }} / {{ batchProgress.total }}（已成功 {{ batchProgress.succeeded }} 台）
          </div>
          <template v-else-if="batchSummary">
            <div>{{ batchSummary.text }}</div>
            <ul v-if="batchFailedItems.length > 0" class="batch-fail-list">
              <li v-for="item in batchFailedItems" :key="item.id">
                <span class="mono">{{ item.label }}</span>：{{ item.reason }}
              </li>
            </ul>
            <div v-if="batchFailedItems.length > 0" style="margin-top: 6px">
              <NButton size="tiny" type="warning" secondary @click="retryFailedBatch">
                仅重试失败项 ({{ batchFailedItems.length }})
              </NButton>
            </div>
          </template>
        </NAlert>

        <div v-if="visibleItems.length === 0" class="empty-box">
          <NEmpty description="暂无未添加的局域网打印机">
            <template #extra>
              <NButton size="small" secondary @click="store.triggerMoonrakerRefresh()">再次探测</NButton>
            </template>
          </NEmpty>
        </div>

        <div v-else class="disc-list">
          <div v-for="rec in visibleItems" :key="rec.discovery_id" class="disc-item">
            <div class="disc-left">
              <NCheckbox
                :checked="selectedIds.includes(rec.discovery_id)"
                :disabled="isBlockedRecord(rec)"
                @update:checked="(v: boolean) => toggleSelect(rec.discovery_id, v)"
              />
              <div class="disc-meta">
                <div class="disc-name-row">
                  <span class="dot" :class="rec.network_state === 'ONLINE' ? 'dot-ok' : 'dot-err'" />
                  <span class="disc-name">{{ rec.service_name || rec.hostname }}</span>
                  <NTag v-if="rec.moonraker_auth_required" size="tiny" type="warning" :bordered="false">需认证</NTag>
                  <NTag v-if="rec.identity_conflict" size="tiny" type="error" :bordered="false">
                    身份冲突
                  </NTag>
                  <NTag v-else-if="findMatchingDevices(rec).length > 0" size="tiny" type="warning" :bordered="false">
                    地址/标识重合
                  </NTag>
                </div>
                <div class="disc-sub mono">
                  <span>{{ rec.primary_ip }}:{{ rec.port }}</span>
                  <span v-if="rec.mac_address">MAC {{ rec.mac_address }}</span>
                  <span v-if="rec.interface_name">{{ rec.interface_name }}</span>
                </div>
                <div v-if="rec.identity_conflict && rec.conflict_reason" class="disc-conflict-msg">
                  {{ rec.conflict_reason }}
                </div>
                <div v-for="match in findMatchingDevices(rec)" :key="match.device.id" class="disc-match-row">
                  <span>
                    匹配已有设备：<strong>{{ match.device.name }}</strong> ({{ match.device.host }})
                    <template v-if="match.device.known_ips?.length">
                      · 曾用 {{ match.device.known_ips.join(', ') }}
                    </template>
                  </span>
                  <NSpace size="small">
                    <NButton size="tiny" quaternary @click="store.locateExistingDevice(match.device.host)">
                      查看已有设备
                    </NButton>
                    <NButton
                      v-if="match.device.host !== rec.primary_ip"
                      size="tiny"
                      type="warning"
                      secondary
                      :loading="updatingAddressId === rec.discovery_id"
                      @click="handleUpdateAddress(rec, match.device.id)"
                    >
                      更新地址
                    </NButton>
                  </NSpace>
                </div>
              </div>
            </div>

            <NSpace size="small" style="flex-shrink: 0">
              <NButton size="tiny" secondary :disabled="isBlockedRecord(rec)" @click="addOne(rec, false)">添加</NButton>
              <NButton size="tiny" type="primary" :disabled="isBlockedRecord(rec)" @click="addOne(rec, true)">添加并连屏</NButton>
            </NSpace>
          </div>
        </div>
      </div>
    </NDrawerContent>
  </NDrawer>
</template>

<style scoped>
.drawer-head-wrap {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.drawer-title {
  font-size: 14px;
  font-weight: 600;
}
.drawer-sub {
  font-size: 12px;
  font-weight: 400;
  color: var(--pc-muted);
}
.drawer-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.drawer-toolbar {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
.batch-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 10px;
  border-radius: 6px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
  font-size: 12px;
}
.muted {
  color: var(--pc-muted);
}
.batch-fail-list {
  margin: 6px 0 0;
  padding-left: 16px;
  font-size: 12px;
  line-height: 1.45;
}
.empty-box {
  padding: 28px 0;
}
.disc-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.disc-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 10px 12px;
  border-radius: 8px;
  background: var(--pc-surface);
  border: 1px solid var(--pc-border);
}
.disc-item:hover {
  border-color: var(--pc-border-strong);
}
.disc-left {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  min-width: 0;
}
.disc-meta {
  display: flex;
  flex-direction: column;
  gap: 3px;
  min-width: 0;
}
.disc-name-row {
  display: flex;
  align-items: center;
  gap: 6px;
}
.dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  flex-shrink: 0;
}
.dot-ok {
  background: var(--pc-green);
}
.dot-err {
  background: var(--pc-red);
}
.disc-name {
  font-weight: 600;
  font-size: 13px;
}
.disc-sub {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
}
.disc-conflict-msg {
  font-size: 12px;
  color: var(--pc-red);
  line-height: 1.4;
}
.disc-match-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 5px 8px;
  border-radius: 6px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
  font-size: 12px;
  color: var(--pc-text-secondary);
}
</style>
