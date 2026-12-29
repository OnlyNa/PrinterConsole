<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { NAlert, NButton, NCheckbox, NDescriptions, NDescriptionsItem, NModal, NSpace, NTag, useMessage } from 'naive-ui'
import { api } from '../api/client'
import { useConsoleStore } from '../stores/console'
import type { HostKeyChallenge } from '../types'

const props = defineProps<{
  prompt: { deviceId: string; deviceName: string; challenge: HostKeyChallenge } | null
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'skip'): void
  (e: 'trusted', deviceId: string): void
}>()

const store = useConsoleStore()
const message = useMessage()
const loading = ref(false)
const mismatchConfirmed = ref(false)

watch(
  () => props.prompt?.deviceId + ':' + (props.prompt?.challenge.fingerprint_sha256 || ''),
  () => {
    mismatchConfirmed.value = false
  },
)

const queueCount = computed(() =>
  props.prompt?.challenge.mismatch ? store.hostKeyMismatches.length : store.hostKeyQueue.length,
)

async function copyFingerprint(fp: string, label: string) {
  try {
    await navigator.clipboard.writeText(fp)
    message.success(`已复制${label}`)
  } catch {
    message.error('复制失败，请手动选中复制')
  }
}

function handleDeleteFromPrompt() {
  if (!props.prompt) return
  const target = store.devices.find((v) => v.device.id === props.prompt?.deviceId)
  emit('close')
  if (target) {
    store.openDeleteConfirm([target])
  }
}

async function handleTrust() {
  if (!props.prompt) return
  if (props.prompt.challenge.mismatch && !mismatchConfirmed.value) return
  const ch = props.prompt.challenge
  const id = props.prompt.deviceId
  loading.value = true
  try {
    await api.trustHostKey({
      host_port: ch.host_port,
      key_type: ch.key_type,
      fingerprint_sha256: ch.fingerprint_sha256,
      public_key_base64: ch.public_key_base64,
    })
    message.success(`已信任 ${ch.host_port} 的主机指纹`)
    store.resolveHostKeyPrompt(id)
    emit('trusted', id)
    try {
      await store.connectStream(id)
    } catch (connErr: any) {
      message.error(`已信任指纹，但连接设备失败：${connErr?.message || '请检查设备状态'}`)
    }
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
    :title="prompt?.challenge.mismatch ? '高危警报：SSH 主机指纹发生变化' : '确认未知 SSH 主机指纹'"
    style="width: 580px; max-width: 94vw"
    @update:show="(v) => !v && emit('close')"
  >
    <template v-if="prompt">
      <div class="hk-head-meta">
        <NTag :type="prompt.challenge.mismatch ? 'error' : 'warning'" size="small" :bordered="false">
          {{ prompt.challenge.mismatch ? '指纹冲突（需逐台人工核实）' : '首次信任' }}
        </NTag>
        <span v-if="queueCount > 1" class="hk-queue-badge">
          {{ prompt.challenge.mismatch ? `高危警报队列：待处理 ${queueCount} 台` : `首次信任队列：剩余 ${queueCount} 台` }}
        </span>
      </div>

      <NAlert
        :type="prompt.challenge.mismatch ? 'error' : 'warning'"
        style="margin-bottom: 12px"
        :bordered="false"
      >
        <template v-if="prompt.challenge.mismatch">
          设备 <strong>{{ prompt.deviceName }}</strong> ({{ prompt.challenge.host_port }}) 返回的公钥指纹与此前已信任记录不一致！请先确认是否重装系统或更换硬件，谨防中间人攻击或 IP 冲突。
        </template>
        <template v-else>
          首次连接设备 <strong>{{ prompt.deviceName }}</strong> ({{ prompt.challenge.host_port }})，请核对设备真实 SHA-256 指纹后再信任。
        </template>
      </NAlert>

      <NDescriptions :column="1" bordered size="small">
        <NDescriptionsItem label="设备名称">{{ prompt.deviceName }}</NDescriptionsItem>
        <NDescriptionsItem label="主机地址">{{ prompt.challenge.host_port }}</NDescriptionsItem>
        <NDescriptionsItem label="密钥类型">{{ prompt.challenge.key_type }}</NDescriptionsItem>
        <NDescriptionsItem v-if="prompt.challenge.expected_fingerprint" label="原信任指纹">
          <div class="fp-row">
            <span class="mono fp-old">{{ prompt.challenge.expected_fingerprint }}</span>
            <NButton size="tiny" quaternary @click="copyFingerprint(prompt.challenge.expected_fingerprint!, '原指纹')">复制</NButton>
          </div>
        </NDescriptionsItem>
        <NDescriptionsItem :label="prompt.challenge.mismatch ? '当前新指纹' : 'SHA-256 指纹'">
          <div class="fp-row">
            <span class="mono" :class="{ 'fp-new': prompt.challenge.mismatch }">{{ prompt.challenge.fingerprint_sha256 }}</span>
            <NButton size="tiny" quaternary @click="copyFingerprint(prompt.challenge.fingerprint_sha256, '当前指纹')">复制</NButton>
          </div>
        </NDescriptionsItem>
      </NDescriptions>

      <div v-if="prompt.challenge.mismatch" class="mismatch-confirm-box">
        <NCheckbox v-model:checked="mismatchConfirmed">
          我已核实该设备确系重装系统、更换主板/SD 卡或主动变更主机密钥，确认覆盖原信任指纹
        </NCheckbox>
      </div>
    </template>

    <template #footer>
      <NSpace justify="space-between">
        <NSpace size="small">
          <NButton size="medium" type="error" secondary @click="handleDeleteFromPrompt">
            删除此设备
          </NButton>
          <NButton v-if="queueCount > 1" size="medium" quaternary @click="emit('skip')">跳过此台</NButton>
          <NButton
            size="medium"
            quaternary
            @click="emit('close'); store.openSettings('known_hosts')"
          >
            已信任指纹
          </NButton>
        </NSpace>
        <NSpace>
          <NButton size="medium" @click="emit('close')">暂不处理</NButton>
          <NButton
            size="medium"
            :type="prompt?.challenge.mismatch ? 'error' : 'primary'"
            :loading="loading"
            :disabled="Boolean(prompt?.challenge.mismatch && !mismatchConfirmed)"
            @click="handleTrust"
          >
            {{
              prompt?.challenge.mismatch
                ? '确认覆盖并信任新指纹'
                : queueCount > 1
                  ? '信任并继续下一台'
                  : '信任此指纹并继续'
            }}
          </NButton>
        </NSpace>
      </NSpace>
    </template>
  </NModal>
</template>

<style scoped>
.hk-head-meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 10px;
}
.hk-queue-badge {
  font-size: 12px;
  color: var(--pc-muted);
}
.fp-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.mono {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 12px;
  word-break: break-all;
}
.fp-old {
  color: var(--pc-muted);
  text-decoration: line-through;
}
.fp-new {
  color: var(--pc-red);
  font-weight: 600;
}
.mismatch-confirm-box {
  margin-top: 12px;
  padding: 10px 12px;
  border-radius: 8px;
  border: 1px solid rgba(248, 113, 113, 0.35);
  background: rgba(248, 113, 113, 0.08);
}
</style>
