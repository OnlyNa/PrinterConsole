<script setup lang="ts">
import { computed, ref } from 'vue'
import { NButton, NInput, NInputNumber, NModal, NRadio, NRadioGroup, NSpace, useMessage } from 'naive-ui'
import { useConsoleStore } from '../stores/console'

const props = defineProps<{
  show: boolean
  deviceIds: string[]
}>()

const emit = defineEmits<{
  (e: 'update:show', value: boolean): void
  (e: 'renamed'): void
}>()

const store = useConsoleStore()
const message = useMessage()

const renameMode = ref<'sequence' | 'ip_last'>('sequence')
const renamePrefix = ref('东区-')
const renameStart = ref(1)
const renameSuffix = ref('号机')
const renaming = ref(false)

const targetDevices = computed(() => {
  const keySet = new Set(props.deviceIds)
  return store.devices.filter((v) => keySet.has(v.device.id))
})

const previewList = computed(() =>
  targetDevices.value.map((v, idx) => {
    const token =
      renameMode.value === 'sequence'
        ? String(renameStart.value + idx).padStart(2, '0')
        : v.device.host.split('.').pop() || String(idx + 1)
    return {
      id: v.device.id,
      host: v.device.host,
      oldName: v.device.name,
      newName: `${renamePrefix.value}${token}${renameSuffix.value}`.trim(),
    }
  }),
)

async function applyRename() {
  renaming.value = true
  let ok = 0
  let fail = 0
  try {
    const items = previewList.value.filter((item) => Boolean(item.newName))
    let cursor = 0
    const workers = Array.from({ length: Math.min(4, items.length) }, async () => {
      while (cursor < items.length) {
        const item = items[cursor++]
        try {
          await store.renameDevice(item.id, item.newName)
          ok++
        } catch {
          fail++
        }
      }
    })
    await Promise.all(workers)
    if (fail > 0) {
      message.warning(`批量重命名完成：成功 ${ok} 台，失败 ${fail} 台`)
    } else {
      message.success(`已批量重命名 ${ok} 台设备`)
    }
    emit('update:show', false)
    emit('renamed')
  } finally {
    renaming.value = false
  }
}
</script>

<template>
  <NModal
    :show="show"
    preset="card"
    title="批量规范命名"
    style="width: 540px; max-width: 94vw"
    @update:show="(v: boolean) => emit('update:show', v)"
  >
    <div class="rename-modal-body">
      <NRadioGroup v-model:value="renameMode">
        <NSpace>
          <NRadio value="sequence">按工位序号递增（如 东区-01号机）</NRadio>
          <NRadio value="ip_last">按 IP 末段编号（如 东区-197号机）</NRadio>
        </NSpace>
      </NRadioGroup>
      <NSpace align="center" wrap>
        <NInput v-model:value="renamePrefix" size="small" placeholder="前缀，如 东区-" style="width: 150px" />
        <NInputNumber v-if="renameMode === 'sequence'" v-model:value="renameStart" size="small" :min="1" style="width: 96px" />
        <NInput v-model:value="renameSuffix" size="small" placeholder="后缀，如 号机" style="width: 120px" />
      </NSpace>
      <div class="rename-preview-list">
        <div v-for="item in previewList" :key="item.id" class="rename-preview-row mono">
          <span>{{ item.oldName }} ({{ item.host }})</span>
          <span>→</span>
          <strong>{{ item.newName }}</strong>
        </div>
      </div>
    </div>
    <template #footer>
      <NSpace justify="end">
        <NButton @click="emit('update:show', false)">取消</NButton>
        <NButton type="primary" :loading="renaming" :disabled="previewList.length === 0" @click="applyRename">
          确认重命名 ({{ previewList.length }} 台)
        </NButton>
      </NSpace>
    </template>
  </NModal>
</template>

<style scoped>
.rename-modal-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.rename-preview-list {
  max-height: 220px;
  overflow-y: auto;
  border: 1px solid var(--pc-border);
  border-radius: 8px;
  padding: 8px 10px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.rename-preview-row {
  display: grid;
  grid-template-columns: 1fr auto 1fr;
  gap: 8px;
  font-size: 12px;
}
</style>
