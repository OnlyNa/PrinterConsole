<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { NButton, NInput, NModal, NSpace, useMessage } from 'naive-ui'
import { useConsoleStore } from '../stores/console'

const props = defineProps<{
  show: boolean
  deviceIds: string[]
}>()

const emit = defineEmits<{
  (e: 'update:show', value: boolean): void
  (e: 'moved', groupName: string): void
}>()

const store = useConsoleStore()
const message = useMessage()
const targetGroup = ref('')
const moving = ref(false)

const targetDevices = computed(() => {
  const idSet = new Set(props.deviceIds)
  return store.devices.filter((v) => idSet.has(v.device.id))
})

const modalTitle = computed(() =>
  targetDevices.value.length <= 1 ? '移动设备分组' : `批量移动分组（${targetDevices.value.length} 台）`,
)

const existingGroups = computed(() => {
  const names = new Map<string, number>()
  for (const g of store.groups) {
    names.set(g.name, g.count)
  }
  if (!names.has('默认分组')) {
    names.set('默认分组', 0)
  }
  return Array.from(names.entries()).map(([name, count]) => ({ name, count }))
})

const normalizedTarget = computed(() => targetGroup.value.trim() || '默认分组')

watch(
  () => props.show,
  (open) => {
    if (!open) return
    if (targetDevices.value.length === 1) {
      targetGroup.value = targetDevices.value[0].device.group_name || '默认分组'
    } else {
      targetGroup.value = ''
    }
  },
)

function selectExistingGroup(name: string) {
  targetGroup.value = name
}

async function handleConfirm() {
  if (props.deviceIds.length === 0 || moving.value) return
  moving.value = true
  try {
    const res = await store.batchMoveDevicesToGroup(props.deviceIds, normalizedTarget.value)
    if (res.failed.length > 0) {
      message.warning(`已移动 ${res.succeeded} 台到「${res.targetGroup}」，失败 ${res.failed.length} 台`)
    } else if (props.deviceIds.length === 1) {
      message.success(`已将 ${targetDevices.value[0]?.device.name || '设备'} 移至「${res.targetGroup}」`)
    } else {
      message.success(`已将 ${res.succeeded} 台设备移至「${res.targetGroup}」`)
    }
    emit('moved', res.targetGroup)
    emit('update:show', false)
  } catch (err: any) {
    message.error(err?.message || '移动分组失败')
  } finally {
    moving.value = false
  }
}
</script>

<template>
  <NModal
    :show="show"
    preset="card"
    :title="modalTitle"
    style="width: 460px; max-width: 94vw"
    :mask-closable="!moving"
    :close-on-esc="!moving"
    @update:show="(v: boolean) => emit('update:show', v)"
  >
    <div class="group-move-body">
      <div v-if="targetDevices.length > 0" class="group-target-summary">
        <template v-if="targetDevices.length === 1">
          设备：<strong>{{ targetDevices[0].device.name }}</strong>
          <span class="mono muted">（{{ targetDevices[0].device.host }}）</span>
          · 当前分组：<strong>{{ targetDevices[0].device.group_name || '默认分组' }}</strong>
        </template>
        <template v-else>
          目标设备：{{ targetDevices.slice(0, 5).map((v) => v.device.name).join('、') }}
          <template v-if="targetDevices.length > 5">等 {{ targetDevices.length }} 台</template>
        </template>
      </div>

      <div class="group-field">
        <label class="group-label" for="group-move-input">选择或输入目标分组</label>
        <NInput
          v-model:value="targetGroup"
          :input-props="{ id: 'group-move-input' }"
          size="small"
          clearable
          placeholder="输入新分组名称，或点击下方已有分组"
          @keydown.enter.prevent="handleConfirm"
        />
      </div>

      <div class="group-chips-section">
        <div class="group-chips-label">已有分组</div>
        <div class="group-chips">
          <button
            v-for="g in existingGroups"
            :key="g.name"
            type="button"
            class="group-chip"
            :class="{ active: normalizedTarget === g.name && targetGroup.trim() !== '' }"
            @click="selectExistingGroup(g.name)"
          >
            <span>{{ g.name }}</span>
            <span class="mono chip-cnt">{{ g.count }}</span>
          </button>
        </div>
      </div>
    </div>

    <template #footer>
      <NSpace justify="end">
        <NButton :disabled="moving" @click="emit('update:show', false)">取消</NButton>
        <NButton type="primary" :loading="moving" :disabled="deviceIds.length === 0" @click="handleConfirm">
          移至「{{ normalizedTarget }}」
        </NButton>
      </NSpace>
    </template>
  </NModal>
</template>

<style scoped>
.group-move-body {
  display: flex;
  flex-direction: column;
  gap: 14px;
}
.group-target-summary {
  font-size: 13px;
  color: var(--pc-text-secondary);
  line-height: 1.5;
}
.muted {
  color: var(--pc-muted);
}
.group-field {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.group-label,
.group-chips-label {
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
  font-weight: 500;
}
.group-chips-section {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.group-chips {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
.group-chip {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 26px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  color: var(--pc-text-secondary);
  font-size: var(--pc-fs-meta);
  cursor: pointer;
  transition: border-color 0.15s ease, background-color 0.15s ease, color 0.15s ease;
}
.group-chip:hover {
  border-color: var(--pc-border-strong);
  color: var(--pc-text);
  background: var(--pc-hover);
}
.group-chip.active {
  border-color: var(--pc-blue);
  background: color-mix(in srgb, var(--pc-blue) 12%, var(--pc-surface));
  color: var(--pc-blue);
  font-weight: 600;
}
.chip-cnt {
  opacity: 0.75;
}
</style>
