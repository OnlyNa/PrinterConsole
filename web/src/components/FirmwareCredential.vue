<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { NButton, NInput, NPopconfirm, NSpace, useMessage } from 'naive-ui'
import { firmware } from '../api/firmware'

const emit = defineEmits<{ (event: 'ready', value: boolean): void }>()
const message = useMessage()
const password = ref('')
const editing = ref(false)
const busy = ref(false)
const status = ref({ saved: false, pending: false })

async function update(method: 'GET' | 'PUT' | 'DELETE') {
  if (busy.value) return
  busy.value = true
  try {
    status.value = await firmware.credential(method, method === 'PUT' ? password.value : undefined)
    editing.value = false
    emit('ready', status.value.saved || status.value.pending)
  } catch (e: any) {
    message.error(e.message)
  } finally {
    password.value = ''
    busy.value = false
  }
}
onMounted(() => update('GET'))
</script>

<template>
  <NSpace align="center" size="small">
    <span style="color:var(--pc-muted);font-size:13px">
      {{ status.pending ? '新密码将在组件验证通过后加密保存' : status.saved ? '已保存固件安装密码' : '首次升级请输入固件安装密码，校验后自动保存' }}
    </span>
    <template v-if="editing || !(status.saved || status.pending)">
      <NInput v-model:value="password" type="password" size="small" placeholder="安装密码（非 SSH 密码）"
        autocomplete="new-password" :disabled="busy" style="width:220px" @keyup.enter="password && update('PUT')" />
      <NButton size="small" secondary :disabled="!password" :loading="busy" @click="update('PUT')">使用此密码</NButton>
      <NButton v-if="editing" text @click="editing = false; password = ''">取消</NButton>
    </template>
    <template v-else>
      <NButton size="small" text type="primary" @click="editing = true">修改</NButton>
      <NPopconfirm @positive-click="update('DELETE')">
        <template #trigger><NButton size="small" text type="error">清除</NButton></template>
        确认清除保存的固件密码？下次升级需重新输入。
      </NPopconfirm>
    </template>
  </NSpace>
</template>
