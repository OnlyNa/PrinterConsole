<script setup lang="ts">
import { computed, ref } from 'vue'
import { NCheckbox, NInput } from 'naive-ui'
import type { AuthType } from '../types'

const props = withDefaults(
  defineProps<{
    authType: AuthType
    keyPath?: string
    secret?: string
    hasSavedSecret?: boolean
    secretPlaceholder?: string
    secretRequired?: boolean
    showSudoOption?: boolean
    useAsSudo?: boolean
  }>(),
  {
    keyPath: '',
    secret: '',
    hasSavedSecret: false,
    secretPlaceholder: '',
    secretRequired: false,
    showSudoOption: false,
    useAsSudo: false,
  },
)

const emit = defineEmits<{
  (e: 'update:authType', v: AuthType): void
  (e: 'update:keyPath', v: string): void
  (e: 'update:secret', v: string): void
  (e: 'update:useAsSudo', v: boolean): void
}>()

const revealSecret = ref(false)

const options: Array<{ value: AuthType; label: string; desc: string }> = [
  {
    value: 'password',
    label: '密码',
    desc: '使用用户名与本机加密保存的 SSH 密码建立连接。',
  },
  {
    value: 'key',
    label: 'SSH 私钥',
    desc: '使用指定私钥或自动探测 ~/.ssh/id_ed25519 / id_rsa，可按需填写私钥口令。',
  },
  {
    value: 'agent',
    label: 'SSH Agent',
    desc: '使用本机 SSH Agent 已加载的密钥登录（打印机需提前配置对应公钥），无需填写密码。',
  },
]

const currentDesc = computed(
  () => options.find((o) => o.value === props.authType)?.desc || '',
)

function selectAuthType(next: AuthType) {
  if (next === props.authType) return
  revealSecret.value = false
  emit('update:secret', '')
  if (next === 'agent') {
    emit('update:useAsSudo', false)
  }
  emit('update:authType', next)
}

const resolvedSecretPlaceholder = computed(() => {
  if (props.secretPlaceholder) return props.secretPlaceholder
  if (props.authType === 'key') {
    return props.hasSavedSecret ? '已保存口令（留空保持不变）' : '若私钥无密码可留空'
  }
  return props.hasSavedSecret ? '已加密保存（留空保持不变）' : '输入 SSH 登录密码'
})
</script>

<template>
  <div class="auth-selector">
    <div class="auth-seg" role="radiogroup" aria-label="SSH 认证方式">
      <button
        v-for="opt in options"
        :key="opt.value"
        type="button"
        role="radio"
        :aria-checked="authType === opt.value"
        class="auth-seg-btn"
        :class="{ active: authType === opt.value }"
        @click="selectAuthType(opt.value)"
      >
        {{ opt.label }}
      </button>
    </div>

    <div class="auth-desc">{{ currentDesc }}</div>

    <div class="auth-fields-box">
      <template v-if="authType === 'password'">
        <label class="auth-field-label">
          <span>SSH 密码</span>
          <NInput
            :value="secret"
            :type="revealSecret ? 'text' : 'password'"
            size="small"
            show-password-on="click"
            :input-props="{ autocomplete: 'current-password', required: secretRequired || undefined }"
            :placeholder="resolvedSecretPlaceholder"
            @update:value="(v: string) => emit('update:secret', v)"
          />
        </label>
        <div v-if="showSudoOption" class="auth-sudo-row">
          <NCheckbox :checked="useAsSudo" @update:checked="(v: boolean) => emit('update:useAsSudo', v)">
            安装 x11vnc 时将此密码用于 sudo
          </NCheckbox>
        </div>
      </template>

      <template v-else-if="authType === 'key'">
        <label class="auth-field-label">
          <span>私钥路径（可选）</span>
          <NInput
            :value="keyPath"
            size="small"
            placeholder="留空自动查找 ~/.ssh/id_ed25519 或 id_rsa"
            @update:value="(v: string) => emit('update:keyPath', v)"
          />
        </label>
        <label class="auth-field-label">
          <span>私钥口令（可选）</span>
          <NInput
            :value="secret"
            :type="revealSecret ? 'text' : 'password'"
            size="small"
            show-password-on="click"
            :placeholder="resolvedSecretPlaceholder"
            @update:value="(v: string) => emit('update:secret', v)"
          />
        </label>
      </template>

      <div v-else class="auth-agent-note">
        已切换为 SSH Agent 免密认证：无需保存密码，系统将直接向本机 Agent 请求签名。
      </div>
    </div>
  </div>
</template>

<style scoped>
.auth-selector {
  display: flex;
  flex-direction: column;
  gap: 8px;
  width: 100%;
}
.auth-seg {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 6px;
  padding: 3px;
  border-radius: 8px;
  background: var(--pc-surface-alt);
  border: 1px solid var(--pc-border);
}
.auth-seg-btn {
  height: 30px;
  border: 1px solid transparent;
  border-radius: 6px;
  background: transparent;
  color: var(--pc-muted);
  font-size: 13px;
  font-weight: 500;
  cursor: pointer;
  transition: background-color 0.15s, color 0.15s, border-color 0.15s;
}
.auth-seg-btn:hover {
  color: var(--pc-text);
  background: var(--pc-hover);
}
.auth-seg-btn.active {
  background: var(--pc-surface);
  color: var(--pc-text);
  border-color: var(--pc-border-strong);
  font-weight: 600;
}
.auth-desc {
  font-size: 12px;
  line-height: 1.45;
  color: var(--pc-muted);
  min-height: 20px;
}
.auth-fields-box {
  display: flex;
  flex-direction: column;
  gap: 10px;
  min-height: 112px;
  justify-content: flex-start;
}
.auth-field-label {
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 12px;
  color: var(--pc-text);
}
.auth-sudo-row {
  padding-top: 2px;
}
.auth-agent-note {
  padding: 12px;
  border-radius: 8px;
  border: 1px dashed var(--pc-border);
  background: var(--pc-surface-alt);
  font-size: 12px;
  line-height: 1.5;
  color: var(--pc-muted);
}
</style>
