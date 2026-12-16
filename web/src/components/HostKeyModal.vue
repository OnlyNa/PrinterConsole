<script setup lang="ts">
import { ref } from 'vue'
import { NAlert, NButton, NDescriptions, NDescriptionsItem, NModal, NSpace, useMessage } from 'naive-ui'
import { api } from '../api/client'
import type { HostKeyChallenge } from '../types'

const props = defineProps<{
  prompt: { deviceId: string; deviceName: string; challenge: HostKeyChallenge } | null
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'trusted', deviceId: string): void
}>()

const message = useMessage()
const loading = ref(false)

async function handleTrust() {
  if (!props.prompt) return
  const ch = props.prompt.challenge
  loading.value = true
  try {
    await api.trustHostKey({
      host_port: ch.host_port,
      key_type: ch.key_type,
      fingerprint_sha256: ch.fingerprint_sha256,
      public_key_base64: ch.public_key_base64,
    })
    message.success(`已信任 ${ch.host_port} 的主机指纹`)
    const id = props.prompt.deviceId
    emit('close')
    emit('trusted', id)
  } catch (err: any) {
    message.error(err?.message || '保存主机指纹失败')
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <NModal
    :show="!!prompt"
    preset="card"
    :title="prompt?.challenge.mismatch ? '警告：SSH 主机指纹发生变化' : '确认未知 SSH 主机指纹'"
    style="width: 560px; max-width: 94vw"
    @update:show="(v) => !v && emit('close')"
  >
    <template v-if="prompt">
      <NAlert
        :type="prompt.challenge.mismatch ? 'error' : 'warning'"
        style="margin-bottom: 12px"
        :bordered="false"
      >
        <template v-if="prompt.challenge.mismatch">
          设备 {{ prompt.deviceName }} ({{ prompt.challenge.host_port }}) 返回的公钥指纹与此前已信任的记录不一致！请确认是否为重装系统或更换设备，谨防中间人攻击。
        </template>
        <template v-else>
          首次连接设备 {{ prompt.deviceName }} ({{ prompt.challenge.host_port }})，请核对设备真实 SHA-256 指纹后再信任。
        </template>
      </NAlert>

      <NDescriptions :column="1" bordered size="small">
        <NDescriptionsItem label="主机地址">{{ prompt.challenge.host_port }}</NDescriptionsItem>
        <NDescriptionsItem label="密钥类型">{{ prompt.challenge.key_type }}</NDescriptionsItem>
        <NDescriptionsItem v-if="prompt.challenge.expected_fingerprint" label="原信任指纹">
          <span class="mono">{{ prompt.challenge.expected_fingerprint }}</span>
        </NDescriptionsItem>
        <NDescriptionsItem label="当前指纹">
          <span class="mono">{{ prompt.challenge.fingerprint_sha256 }}</span>
        </NDescriptionsItem>
      </NDescriptions>
    </template>

    <template #footer>
      <NSpace justify="end">
        <NButton @click="emit('close')">拒绝连接</NButton>
        <NButton :type="prompt?.challenge.mismatch ? 'error' : 'primary'" :loading="loading" @click="handleTrust">
          {{ prompt?.challenge.mismatch ? '确认覆盖并信任新指纹' : '信任此指纹并继续' }}
        </NButton>
      </NSpace>
    </template>
  </NModal>
</template>

<style scoped>
.mono {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 12px;
  word-break: break-all;
}
</style>
