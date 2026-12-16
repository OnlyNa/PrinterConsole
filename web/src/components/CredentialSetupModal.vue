<script setup lang="ts">
import { ref } from 'vue'
import { NButton, NForm, NFormItem, NInput, NInputNumber, NModal, NSpace } from 'naive-ui'
import AuthMethodSelector from './AuthMethodSelector.vue'
import { useConsoleStore } from '../stores/console'
import type { AuthType, DefaultCredentialsConfig } from '../types'

const props = defineProps<{ defaults: DefaultCredentialsConfig }>()
const emit = defineEmits<{ close: [] }>()
const store = useConsoleStore()
const user = ref(props.defaults.ssh_user)
const port = ref<number | null>(props.defaults.ssh_port)
const auth = ref<AuthType>('password')
const password = ref('')
const keyPath = ref('')
const useAsSudo = ref(props.defaults.use_as_sudo)
const saving = ref(false)
const error = ref('')

function skip() {
  localStorage.setItem('pc-credential-setup-skipped', '1')
  emit('close')
}

async function save() {
  if (saving.value) return
  if (!user.value.trim() || !port.value) {
    error.value = '请填写 SSH 用户名和端口'
    return
  }
  if (auth.value === 'password' && !password.value) {
    error.value = '请输入 SSH 密码'
    return
  }
  saving.value = true
  error.value = ''
  try {
    await store.saveDefaultCredentials({
      ssh_user: user.value.trim(),
      ssh_port: port.value,
      auth_type: auth.value,
      password: auth.value === 'password' ? password.value : undefined,
      ssh_key_path: auth.value === 'key' ? keyPath.value.trim() : '',
      use_as_sudo: auth.value === 'password' && useAsSudo.value,
      vnc_port: props.defaults.vnc_port,
      x11_display: props.defaults.x11_display,
      xauthority_path: props.defaults.xauthority_path,
    })
    emit('close')
  } catch (err) {
    error.value = err instanceof Error ? err.message : '保存默认凭据失败，请重试'
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <NModal
    show
    preset="card"
    title="配置默认凭据"
    style="width: 460px; max-width: 94vw; max-height: 92vh"
    :content-style="{ overflowY: 'auto' }"
    :mask-closable="false"
    :closable="!saving"
    :close-on-esc="!saving"
    @update:show="skip"
  >
    <p style="margin: 0 0 18px; color: var(--pc-muted)">
      新增或导入打印机时将使用这组 SSH 凭据。你可以随时在「设置 → 全局默认凭据」中修改。
    </p>
    <NForm id="credential-setup" :disabled="saving" @input="error = ''" @submit.prevent="save">
      <div style="display: grid; grid-template-columns: minmax(0, 1fr) 112px; gap: 12px">
        <NFormItem label="SSH 用户名" required>
          <NInput v-model:value="user" placeholder="输入用户名" :input-props="{ autocomplete: 'username' }" />
        </NFormItem>
        <NFormItem label="端口" required>
          <NInputNumber v-model:value="port" :min="1" :max="65535" :precision="0" placeholder="端口" />
        </NFormItem>
      </div>
      <AuthMethodSelector
        v-model:auth-type="auth"
        v-model:key-path="keyPath"
        v-model:secret="password"
        v-model:use-as-sudo="useAsSudo"
        :show-sudo-option="true"
        @update:auth-type="error = ''"
      />
      <div v-if="error" role="alert" style="margin-top: 12px; color: var(--pc-red)">{{ error }}</div>
    </NForm>
    <template #footer>
      <NSpace justify="end">
        <NButton :disabled="saving" @click="skip">跳过</NButton>
        <NButton type="primary" attr-type="submit" form="credential-setup" :loading="saving">保存并继续</NButton>
      </NSpace>
    </template>
  </NModal>
</template>
