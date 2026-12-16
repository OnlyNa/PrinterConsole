<script setup lang="ts">
import { ref } from 'vue'
import { NAlert, NButton, NForm, NFormItem, NInput, NModal, NSpace, useMessage } from 'naive-ui'
import { api } from '../api/client'

const props = defineProps<{
  prompt: { deviceId: string; deviceName: string } | null
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'installed', deviceId: string): void
}>()

const message = useMessage()
const sudoPassword = ref('')
const installing = ref(false)

async function handleInstall() {
  if (!props.prompt) return
  installing.value = true
  try {
    await api.installVnc(props.prompt.deviceId, true, sudoPassword.value)
    message.success('x11vnc 安装并启动成功')
    const id = props.prompt.deviceId
    sudoPassword.value = ''
    emit('close')
    emit('installed', id)
  } catch (err: any) {
    message.error(err?.message || '安装 x11vnc 失败')
  } finally {
    installing.value = false
  }
}
</script>

<template>
  <NModal
    :show="!!prompt"
    preset="card"
    title="授权安装 x11vnc"
    style="width: 500px; max-width: 94vw"
    @update:show="(v) => !v && emit('close')"
  >
    <template v-if="prompt">
      <NAlert type="info" style="margin-bottom: 12px" :bordered="false">
        设备 <b>{{ prompt.deviceName }}</b> 尚未安装 <code>x11vnc</code>。平台不会擅自安装软件包；授权后将执行
        <code>apt-get install -y x11vnc</code>，不写入 systemd 自启动，也不修改任何打印业务模块。
      </NAlert>
      <NForm label-placement="top" size="small">
        <NFormItem label="远端 sudo 密码（若远端已配置 NOPASSWD sudo 可留空；仅用于本次安装，不落盘）">
          <NInput v-model:value="sudoPassword" type="password" show-password-on="click" placeholder="输入远端 sudo 密码" />
        </NFormItem>
      </NForm>
    </template>

    <template #footer>
      <NSpace justify="end">
        <NButton @click="emit('close')">取消</NButton>
        <NButton type="primary" :loading="installing" @click="handleInstall">授权安装并连接</NButton>
      </NSpace>
    </template>
  </NModal>
</template>
