<script setup lang="ts">
import { ref } from 'vue'
import { NButton, NModal, NSpace, useMessage } from 'naive-ui'
import { useConsoleStore } from '../stores/console'

const store = useConsoleStore()
const message = useMessage()
const deleting = ref(false)

async function confirmDelete() {
  const target = store.deleteConfirmTarget
  if (!target || deleting.value) return
  deleting.value = true
  try {
    await store.deleteDevice(target.device.id)
    message.success(`已删除 ${target.device.name}`)
    store.deleteConfirmTarget = null
  } catch (err: any) {
    message.error(err?.message || '删除设备失败')
  } finally {
    deleting.value = false
  }
}
</script>

<template>
  <NModal
    :show="store.deleteConfirmTarget !== null"
    preset="card"
    title="确认删除设备"
    style="width: 440px; max-width: 94vw"
    @update:show="(v: boolean) => { if (!v) store.deleteConfirmTarget = null }"
  >
    <div v-if="store.deleteConfirmTarget">
      确定删除设备 <strong>{{ store.deleteConfirmTarget.device.name }}</strong>（<span class="mono">{{ store.deleteConfirmTarget.device.host }}</span>）吗？会立即断开相关控制与画面连接，历史审计记录仍将保留。
    </div>
    <template #footer>
      <NSpace justify="end">
        <NButton @click="store.deleteConfirmTarget = null">取消</NButton>
        <NButton type="error" :loading="deleting" @click="confirmDelete">确认删除</NButton>
      </NSpace>
    </template>
  </NModal>
</template>
