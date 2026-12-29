<script setup lang="ts">
import { NButton } from 'naive-ui'

defineProps<{
  count: number
}>()

const emit = defineEmits<{
  (e: 'upgrade'): void
  (e: 'reconnect'): void
  (e: 'move-group'): void
  (e: 'rename'): void
  (e: 'disconnect'): void
  (e: 'clear'): void
}>()
</script>

<template>
  <div v-if="count > 0" class="device-batch-bar" role="region" aria-label="批量设备操作">
    <div class="batch-bar-left">
      <span class="batch-count">已选 {{ count }} 台设备</span>
      <NButton size="tiny" type="primary" @click="emit('upgrade')">升级固件</NButton>
      <NButton size="tiny" secondary @click="emit('reconnect')">重连在线</NButton>
      <NButton size="tiny" secondary @click="emit('move-group')">移动分组</NButton>
      <NButton size="tiny" secondary @click="emit('rename')">批量重命名</NButton>
      <button type="button" class="pc-btn pc-btn-xs pc-btn-danger-soft" @click="emit('disconnect')">
        断开预览
      </button>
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
</style>
