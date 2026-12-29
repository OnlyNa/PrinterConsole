<script setup lang="ts">
import { NButton } from 'naive-ui'

withDefaults(
  defineProps<{
    count: number
    untrustedCount?: number
    mismatchCount?: number
    trusting?: boolean
  }>(),
  {
    untrustedCount: 0,
    mismatchCount: 0,
    trusting: false,
  },
)

const emit = defineEmits<{
  (e: 'trust-hostkeys'): void
  (e: 'upgrade'): void
  (e: 'reconnect'): void
  (e: 'move-group'): void
  (e: 'rename'): void
  (e: 'disconnect'): void
  (e: 'delete'): void
  (e: 'clear'): void
}>()
</script>

<template>
  <div v-if="count > 0" class="device-batch-bar" role="region" aria-label="批量设备操作">
    <div class="batch-bar-left">
      <span class="batch-count">已选 {{ count }} 台设备</span>
      <NButton
        v-if="untrustedCount > 0"
        size="tiny"
        type="warning"
        secondary
        :loading="trusting"
        :title="mismatchCount > 0 ? `将批量信任 ${untrustedCount} 台首次连接设备，跳过 ${mismatchCount} 台高危指纹变更设备` : `批量信任 ${untrustedCount} 台首次连接设备的 SSH 指纹`"
        @click="emit('trust-hostkeys')"
      >
        批量信任指纹 ({{ untrustedCount }})
      </NButton>
      <NButton size="tiny" type="primary" @click="emit('upgrade')">升级固件</NButton>
      <NButton size="tiny" secondary @click="emit('reconnect')">重连在线</NButton>
      <NButton size="tiny" secondary @click="emit('move-group')">移动分组</NButton>
      <NButton size="tiny" secondary @click="emit('rename')">批量重命名</NButton>
      <span class="pc-sep batch-sep" aria-hidden="true" />
      <NButton size="tiny" type="error" secondary @click="emit('disconnect')">断开预览</NButton>
      <NButton size="tiny" type="error" @click="emit('delete')">删除设备 ({{ count }})</NButton>
    </div>
    <div class="batch-bar-right">
      <NButton size="tiny" quaternary @click="emit('clear')">取消选择</NButton>
    </div>
  </div>
</template>

<style scoped>
.device-batch-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
  padding: 7px 12px;
  border-radius: 8px;
  background: var(--pc-primary-soft);
  border: 1px solid var(--pc-primary-border);
}
.batch-bar-left,
.batch-bar-right {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.batch-count {
  font-size: var(--pc-fs-meta);
  font-weight: 600;
  color: var(--pc-primary);
  margin-right: 4px;
}
.batch-sep {
  height: 14px;
}
</style>
