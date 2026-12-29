<script setup lang="ts">
import { computed, ref } from 'vue'
import { NAlert, NButton, NModal, NSpace, useMessage } from 'naive-ui'
import { useConsoleStore } from '../stores/console'

const store = useConsoleStore()
const message = useMessage()
const deleting = ref(false)

const targets = computed(() => {
  if (store.deleteConfirmTargets.length > 0) return store.deleteConfirmTargets
  return store.deleteConfirmTarget ? [store.deleteConfirmTarget] : []
})

const isBatch = computed(() => targets.value.length > 1)

async function confirmDelete() {
  if (targets.value.length === 0 || deleting.value) return
  deleting.value = true
  try {
    if (targets.value.length === 1) {
      const target = targets.value[0]
      await store.deleteDevice(target.device.id)
      message.success(`已删除 ${target.device.name}`)
    } else {
      const ids = targets.value.map((v) => v.device.id)
      const res = await store.deleteDevices(ids)
      if (res.failed.length > 0) {
        message.warning(`批量删除完成：成功 ${res.succeeded} 台，失败 ${res.failed.length} 台`)
      } else {
        message.success(`已批量删除 ${res.succeeded} 台设备`)
      }
    }
    store.clearDeleteConfirm()
  } catch (err: any) {
    message.error(err?.message || '删除设备失败')
  } finally {
    deleting.value = false
  }
}
</script>

<template>
  <NModal
    :show="targets.length > 0"
    preset="card"
    :title="isBatch ? `确认批量删除 ${targets.length} 台设备` : '确认删除设备'"
    style="width: 480px; max-width: 94vw"
    :mask-closable="!deleting"
    :close-on-esc="!deleting"
    @update:show="(v: boolean) => { if (!v && !deleting) store.clearDeleteConfirm() }"
  >
    <div v-if="targets.length === 1" class="del-single">
      确定删除设备 <strong>{{ targets[0].device.name }}</strong>（<span class="mono">{{ targets[0].device.host }}</span>）吗？会立即断开相关控制与画面连接，历史审计记录仍将保留。
    </div>
    <div v-else-if="isBatch" class="del-batch">
      <NAlert type="error" size="small" :bordered="false">
        即将永久删除以下 <strong>{{ targets.length }}</strong> 台设备，会立即断开相关控制与画面连接，并同步清理待确认指纹队列；历史审计记录仍将保留。
      </NAlert>
      <div class="del-list">
        <div v-for="v in targets" :key="v.device.id" class="del-row">
          <strong class="del-name">{{ v.device.name }}</strong>
          <span class="mono del-meta">{{ v.device.host }} · {{ v.device.group_name || '默认分组' }}</span>
        </div>
      </div>
    </div>
    <template #footer>
      <NSpace justify="end">
        <NButton :disabled="deleting" @click="store.clearDeleteConfirm()">取消</NButton>
        <NButton type="error" :loading="deleting" @click="confirmDelete">
          {{ isBatch ? `确认删除 (${targets.length} 台)` : '确认删除' }}
        </NButton>
      </NSpace>
    </template>
  </NModal>
</template>

<style scoped>
.del-single {
  font-size: 13px;
  line-height: 1.6;
}
.del-batch {
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.del-list {
  max-height: 220px;
  overflow-y: auto;
  border: 1px solid var(--pc-border);
  border-radius: 7px;
  padding: 8px 10px;
  background: var(--pc-surface-alt);
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.del-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  font-size: 12px;
}
.del-name {
  color: var(--pc-text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.del-meta {
  color: var(--pc-muted);
  flex-shrink: 0;
}
</style>
