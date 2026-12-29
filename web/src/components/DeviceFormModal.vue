<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import {
  NAlert,
  NButton,
  NInput,
  NInputNumber,
  NModal,
  NSelect,
  NSpace,
  NSwitch,
  NTabPane,
  NTabs,
  useMessage,
} from 'naive-ui'
import AuthMethodSelector from './AuthMethodSelector.vue'
import { ApiError } from '../api/client'
import { useConsoleStore } from '../stores/console'
import type { AuthType, Device, DeviceConflictDetails, DeviceInput } from '../types'

const store = useConsoleStore()
const props = defineProps<{
  show: boolean
  editing: Device | null
}>()
const emit = defineEmits<{ 'update:show': [value: boolean] }>()

const message = useMessage()
const saving = ref(false)
const activeTab = ref<'basic' | 'ssh' | 'advanced'>('basic')
const RESERVED_AUTO_GROUP = '自动发现'
const authLabels: Record<AuthType, string> = { password: '密码认证', key: 'SSH 私钥', agent: 'SSH Agent' }
const conflictError = ref<DeviceConflictDetails | null>(null)
const hostError = ref('')

const aiModeOptions = [
  { label: '只读 · 查看状态与截图', value: 'READ_ONLY' },
  { label: '禁用 AI 访问', value: 'DISABLED' },
  { label: '交互 · 允许操作屏幕', value: 'INTERACTIVE' },
]

const form = reactive<DeviceInput>({
  name: '',
  host: '',
  ssh_port: 22,
  ssh_user: 'anisoprint',
  auth_type: 'key',
  ssh_key_path: '',
  password: '',
  clear_credential: false,
  vnc_port: 5900,
  x11_display: ':0',
  xauthority_path: '/home/anisoprint/.Xauthority',
  use_noxdamage: false,
  group_name: '默认分组',
  notes: '',
  sort_order: 0,
  ai_mode: 'READ_ONLY',
  auto_connect: true,
})

watch(
  () => [props.show, props.editing],
  () => {
    if (!props.show) return
    activeTab.value = 'basic'
    conflictError.value = null
    hostError.value = ''
    const d = props.editing
    if (d) {
      form.name = d.name
      form.host = d.host
      form.ssh_port = d.ssh_port
      form.ssh_user = d.ssh_user
      form.auth_type = d.auth_type
      form.ssh_key_path = d.ssh_key_path
      form.password = ''
      form.clear_credential = false
      form.vnc_port = d.vnc_port
      form.x11_display = d.x11_display
      form.xauthority_path = d.xauthority_path
      form.use_noxdamage = d.use_noxdamage
      form.group_name = d.group_name || '默认分组'
      form.notes = d.notes
      form.sort_order = d.sort_order
      form.ai_mode = d.ai_mode
      form.auto_connect = d.auto_connect
    } else {
      const def = store.defaultCredentials
      form.name = ''
      form.host = ''
      form.ssh_port = def?.ssh_port || 22
      form.ssh_user = def?.ssh_user || 'anisoprint'
      form.auth_type = def?.auth_type || 'key'
      form.ssh_key_path = def?.ssh_key_path || ''
      form.password = ''
      form.clear_credential = false
      form.vnc_port = def?.vnc_port || 5900
      form.x11_display = def?.x11_display || ':0'
      form.xauthority_path = def?.xauthority_path || '/home/anisoprint/.Xauthority'
      form.use_noxdamage = false
      form.group_name =
        store.selectedGroup !== 'ALL' && store.selectedGroup !== RESERVED_AUTO_GROUP
          ? store.selectedGroup
          : '默认分组'
      form.notes = ''
      form.sort_order = 0
      form.ai_mode = 'READ_ONLY'
      form.auto_connect = true
    }
  },
  { immediate: true },
)

const duplicateHostMatches = computed(() => {
  if (props.editing) return []
  const h = form.host.trim()
  if (!h) return []
  return store.devices.filter(
    (v) => v.device.ssh_port === form.ssh_port && (v.device.host === h || (v.device.known_ips || []).includes(h)),
  )
})

const duplicateNameMatches = computed(() => {
  const n = form.name.trim().toLowerCase()
  if (!n) return []
  return store.devices.filter((v) => v.device.id !== props.editing?.id && v.device.name.trim().toLowerCase() === n)
})

const suggestedUniqueName = computed(() => {
  const base = form.name.trim() || form.host.trim() || 'Printer'
  const used = new Set(store.devices.map((v) => v.device.name.trim().toLowerCase()))
  for (let i = 2; i <= 99; i++) {
    const candidate = `${base}-${String(i).padStart(2, '0')}`
    if (!used.has(candidate.toLowerCase())) return candidate
  }
  const lastOctet = form.host.trim().split('.').pop() || 'new'
  return `${base}-${lastOctet}`
})

const groupOptions = computed(() => {
  const names = new Set<string>(['默认分组'])
  for (const g of store.groups) {
    const trimmed = g.name.trim()
    if (trimmed && trimmed !== RESERVED_AUTO_GROUP) names.add(trimmed)
  }
  const current = (form.group_name || '').trim()
  const isEditingAutoGroup = Boolean(props.editing && props.editing.group_name === RESERVED_AUTO_GROUP)
  if (current && (current !== RESERVED_AUTO_GROUP || isEditingAutoGroup)) {
    names.add(current)
  }
  return Array.from(names).map((g) => ({ label: g, value: g }))
})

function inspectExisting(host: string) {
  emit('update:show', false)
  store.locateExistingDevice(host)
}

async function handleSubmit() {
  if (saving.value) return
  hostError.value = ''
  const hostTrimmed = form.host.trim()
  if (!hostTrimmed || /[\s/]/.test(hostTrimmed)) {
    activeTab.value = 'basic'
    hostError.value = !hostTrimmed ? '请填写打印机 IP 地址或主机名' : 'IP 地址或主机名不能包含空格或斜杠'
    return
  }
  if (!form.ssh_port || form.ssh_port < 1 || form.ssh_port > 65535) {
    activeTab.value = 'ssh'
    message.warning('SSH 端口需在 1 ~ 65535 之间')
    return
  }
  if (!form.vnc_port || form.vnc_port < 1 || form.vnc_port > 65535) {
    activeTab.value = 'advanced'
    message.warning('VNC 端口需在 1 ~ 65535 之间')
    return
  }

  const groupTrimmed = (form.group_name || '').trim() || '默认分组'
  const isEditingAutoGroup = Boolean(props.editing && props.editing.group_name === RESERVED_AUTO_GROUP)
  if (groupTrimmed === RESERVED_AUTO_GROUP && !isEditingAutoGroup) {
    activeTab.value = 'basic'
    message.warning(`「${RESERVED_AUTO_GROUP}」为局域网自动发现专用分组，请改选或新建其他分组`)
    return
  }

  saving.value = true
  conflictError.value = null
  try {
    const input: DeviceInput = {
      ...form,
      name: form.name.trim() || hostTrimmed,
      host: hostTrimmed,
      group_name: groupTrimmed,
      ssh_key_path: form.auth_type === 'key' ? form.ssh_key_path : '',
    }
    if (props.editing) {
      await store.updateDevice(props.editing.id, input)
    } else {
      await store.createDevice(input)
    }
    emit('update:show', false)
  } catch (err) {
    if (err instanceof ApiError && err.code === 'device_conflict') {
      conflictError.value = (err.details as DeviceConflictDetails) || {
        conflict_type: 'duplicate_device',
        conflict_reason: err.message,
        existing_devices: [],
      }
      message.warning(err.message)
      return
    }
    message.error(err instanceof Error ? err.message : '保存失败')
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <NModal
    :show="show"
    :mask-closable="!saving"
    :close-on-esc="!saving"
    @update:show="emit('update:show', $event)"
  >
    <div class="device-dialog" role="dialog" aria-modal="true" aria-labelledby="device-title">
      <aside class="rail">
        <svg class="printer" viewBox="0 0 220 220" aria-label="3D 打印机结构示意图">
          <g opacity=".4" stroke-width=".85" stroke-dasharray="3 4"><path d="M5 155l117 55 93-48M13 68l107-53 89 41M111 2v216M6 109l106 51 101-50"/></g>
          <g fill="currentColor" fill-opacity=".07" stroke-linejoin="round">
            <path d="M28 55 106 20l86 33v116l-78 37-86-36z"/><path d="M28 55l86 34 78-36M114 89v117M28 68l86 34 78-36M28 150l86 36 78-37"/>
            <path d="M38 72v74l66 28V98Zm86 26v76l58-29V71Z" fill-opacity=".025"/>
            <path d="M38 129l64-29 80 29-65 32zM38 129v6l79 33 65-32v-7m-65 32v7"/>
            <path d="M51 129l52-24 65 24-51 25zM106 33l59 22-51 23-59-23Z" fill-opacity=".16"/>
            <path d="M40 90l64 26v7L40 97Zm84 27 57-27v7l-57 27zM70 101l57-29 18 7-57 29z"/>
            <path d="M68 95l13-6 20 8-13 7zM68 95v21l20 8 13-6V97m-13 7v20m-12-5 4 8 4-5"/>
            <path d="M75 173l29 12v12l-29-12zM36 158l14 6m-14 0 14 6M134 184l30-14m-30 19 30-14"/>
          </g>
          <g opacity=".6" stroke-width="1"><path d="M13 55v115m-4-115h9M9 170h9M196 44l-86-33m-2 4 4-8m82 41 4-8M26 182l85 36m-87-32 4-8m81 42 4-6"/></g>
        </svg>
        <h3 class="rail-title" :title="form.name.trim() || form.host.trim()">
          {{ form.name.trim() || form.host.trim() || '新打印机' }}
        </h3>
        <div class="rail-host mono" :title="form.host">{{ form.host.trim() || '等待输入地址' }}</div>
        <dl class="rail-meta">
          <div><dt>分组</dt><dd :title="form.group_name">{{ (form.group_name || '').trim() || '默认分组' }}</dd></div>
          <div><dt>SSH 认证</dt><dd>{{ authLabels[form.auth_type] }}</dd></div>
          <div><dt>自动重连</dt><dd>{{ form.auto_connect ? '开启' : '关闭' }}</dd></div>
        </dl>
      </aside>

      <form class="dialog-main" autocomplete="off" novalidate @submit.prevent="handleSubmit">
        <header class="dialog-header">
          <h2 id="device-title" class="dialog-title">{{ editing ? '编辑设备' : '添加设备' }}</h2>
          <NButton
            size="small"
            quaternary
            class="pc-icon-btn"
            aria-label="关闭"
            :disabled="saving"
            @click="emit('update:show', false)"
          >
            <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round">
              <path d="M6 6l12 12M18 6 6 18" />
            </svg>
          </NButton>
        </header>

        <div class="dialog-tabs-wrap">
          <NTabs v-model:value="activeTab" type="line" size="small" animated>
            <NTabPane name="basic" tab="设备信息">
              <div class="form-stack">
                <div class="form-field">
                  <label class="field-label">设备名称（留空默认使用 IP 地址）</label>
                  <NInput
                    v-model:value="form.name"
                    clearable
                    placeholder="留空默认使用 IP，如：192.168.1.100"
                  />
                </div>

                <NAlert v-if="duplicateNameMatches.length" type="warning" size="small" :bordered="false">
                  <div class="alert-col">
                    <span>已有 {{ duplicateNameMatches.length }} 台设备使用同名“{{ form.name.trim() }}”，建议补充工位或编号以便巡检区分。</span>
                    <div>
                      <NButton size="tiny" type="warning" secondary @click="form.name = suggestedUniqueName">
                        采用建议名称：{{ suggestedUniqueName }}
                      </NButton>
                    </div>
                  </div>
                </NAlert>

                <div class="form-field">
                  <label class="field-label">分组（可下拉选择，或直接输入新分组名回车）</label>
                  <NSelect
                    v-model:value="form.group_name"
                    filterable
                    tag
                    :options="groupOptions"
                    placeholder="选择已有分组或输入新分组名"
                  />
                </div>

                <div class="form-field">
                  <label class="field-label">
                    IP 地址或主机名 <span class="required">*</span>
                  </label>
                  <NInput
                    v-model:value="form.host"
                    clearable
                    :status="hostError ? 'error' : undefined"
                    placeholder="192.168.1.100 或 printer.local"
                    :input-props="{ id: 'device-host-input', spellcheck: false, autocapitalize: 'off' }"
                    @update:value="hostError = ''"
                  />
                  <span v-if="hostError" role="alert" class="field-err">{{ hostError }}</span>
                </div>

                <NAlert v-if="duplicateHostMatches.length || conflictError" type="warning" size="small" :bordered="false">
                  <div class="alert-col">
                    <span>
                      {{ conflictError?.conflict_reason || `已有设备使用此地址或曾用地址：${duplicateHostMatches.map((m) => `${m.device.name} (${m.device.host})`).join('、')}` }}
                    </span>
                    <NSpace size="small">
                      <NButton
                        v-for="m in duplicateHostMatches"
                        :key="m.device.id"
                        size="tiny"
                        secondary
                        @click="inspectExisting(m.device.host)"
                      >
                        查看已有设备（{{ m.device.name }}）
                      </NButton>
                      <NButton
                        v-for="m in (conflictError?.existing_devices || [])"
                        :key="'c-' + m.id"
                        size="tiny"
                        secondary
                        @click="inspectExisting(m.host)"
                      >
                        查看 {{ m.name }} ({{ m.host }})
                      </NButton>
                    </NSpace>
                  </div>
                </NAlert>

                <div class="switch-row">
                  <span class="switch-label">断开后自动重连</span>
                  <NSwitch v-model:value="form.auto_connect" />
                </div>
              </div>
            </NTabPane>

            <NTabPane name="ssh" tab="SSH 认证">
              <div class="form-stack">
                <div class="field-pair">
                  <div class="form-field">
                    <label class="field-label">SSH 用户名</label>
                    <NInput
                      v-model:value="form.ssh_user"
                      placeholder="anisoprint"
                      :input-props="{ autocomplete: 'username' }"
                    />
                  </div>
                  <div class="form-field">
                    <label class="field-label">SSH 端口</label>
                    <NInputNumber
                      v-model:value="form.ssh_port"
                      :min="1"
                      :max="65535"
                      :show-button="false"
                      style="width: 100%"
                    />
                  </div>
                </div>

                <AuthMethodSelector
                  v-model:auth-type="form.auth_type"
                  v-model:key-path="form.ssh_key_path"
                  v-model:secret="form.password"
                  :has-saved-secret="Boolean(editing?.has_credential || store.defaultCredentials?.has_password)"
                  :secret-placeholder="editing?.has_credential ? '留空保留已保存的凭据' : store.defaultCredentials?.has_password ? '留空沿用默认凭据' : '留空不保存凭据'"
                />

                <p v-if="form.auth_type !== 'agent'" class="field-hint">
                  新输入的凭据仅用于这台设备，在本机加密保存。
                </p>
              </div>
            </NTabPane>

            <NTabPane name="advanced" tab="高级设置">
              <div class="form-stack">
                <div class="field-pair">
                  <div class="form-field">
                    <label class="field-label">VNC 端口</label>
                    <NInputNumber
                      v-model:value="form.vnc_port"
                      :min="1"
                      :max="65535"
                      :show-button="false"
                      style="width: 100%"
                    />
                  </div>
                  <div class="form-field">
                    <label class="field-label">Display</label>
                    <NInput v-model:value="form.x11_display" placeholder=":0" />
                  </div>
                </div>

                <div class="form-field">
                  <label class="field-label">Xauthority 路径</label>
                  <NInput v-model:value="form.xauthority_path" placeholder="/home/anisoprint/.Xauthority" />
                </div>

                <div class="switch-row">
                  <span class="switch-label">启用 -noxdamage（兼容模式，仅画面不刷新时开启）</span>
                  <NSwitch v-model:value="form.use_noxdamage" />
                </div>

                <div class="form-field">
                  <label class="field-label">AI 访问权限</label>
                  <NSelect v-model:value="form.ai_mode" :options="aiModeOptions" />
                </div>

                <NAlert v-if="form.ai_mode === 'INTERACTIVE'" type="warning" size="small" :bordered="false">
                  屏幕操作可能触发真实运动或加热，仅限已获授权且有安全措施的测试设备。
                </NAlert>

                <div class="form-field">
                  <label class="field-label">备注</label>
                  <NInput
                    v-model:value="form.notes"
                    type="textarea"
                    :autosize="{ minRows: 2, maxRows: 4 }"
                    placeholder="机型、测试用途或工位"
                    @keydown.enter.stop
                  />
                </div>
              </div>
            </NTabPane>
          </NTabs>
        </div>

        <footer class="dialog-footer">
          <NSpace justify="end" size="small">
            <NButton size="medium" secondary :disabled="saving" @click="emit('update:show', false)">
              取消
            </NButton>
            <NButton size="medium" type="primary" attr-type="submit" :loading="saving" :disabled="saving">
              <svg v-if="!editing && !saving" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round">
                <path d="M5 12h14M12 5v14" />
              </svg>
              <span>{{ saving ? '保存中…' : editing ? '保存修改' : '添加设备' }}</span>
            </NButton>
          </NSpace>
        </footer>
      </form>
    </div>
  </NModal>
</template>

<style scoped>
.device-dialog {
  display: flex;
  width: min(760px, calc(100vw - 32px));
  height: min(600px, calc(100dvh - 32px));
  overflow: hidden;
  border: 1px solid var(--pc-border-strong);
  border-radius: 12px;
  color: var(--pc-text);
  background: var(--pc-sidebar);
  box-shadow: 0 24px 80px rgba(0, 0, 0, 0.35);
  font-size: 14px;
  line-height: 1.5;
}
.rail {
  position: relative;
  display: flex;
  flex-direction: column;
  width: 248px;
  padding: 24px 22px;
  color: var(--pc-primary);
  border-right: 1px solid var(--pc-border);
  background: linear-gradient(157deg, var(--pc-primary-soft), var(--pc-sidebar) 76%);
}
.rail::before {
  content: '';
  position: absolute;
  inset: 0;
  pointer-events: none;
  background-image: linear-gradient(currentColor 1px, transparent 1px), linear-gradient(90deg, currentColor 1px, transparent 1px);
  background-size: 22px 22px;
  opacity: 0.08;
  mask-image: linear-gradient(#000 15%, transparent 77%);
}
.printer {
  width: 100%;
  height: auto;
  min-height: 0;
  flex: 1;
  max-height: 215px;
  margin: 4px 0 20px;
  fill: none;
  stroke: currentColor;
  stroke-width: 1.35;
  stroke-linecap: round;
  stroke-linejoin: round;
}
.rail-title {
  margin: 0;
  font-size: 18px;
  font-weight: 600;
  color: var(--pc-text);
  overflow: hidden;
  white-space: nowrap;
  text-overflow: ellipsis;
}
.rail-host {
  margin: 4px 0 20px;
  color: var(--pc-muted);
  font-size: 13px;
  overflow: hidden;
  white-space: nowrap;
  text-overflow: ellipsis;
}
.rail-meta {
  display: grid;
  gap: 10px;
  margin: auto 0 0;
  border-top: 1px solid var(--pc-border);
  padding-top: 14px;
  font-size: 13px;
  color: var(--pc-muted);
}
.rail-meta > div {
  display: flex;
  align-items: center;
}
.rail-meta dt {
  flex: none;
}
.rail-meta dd {
  margin: 0 0 0 auto;
  padding-left: 12px;
  color: var(--pc-text);
  overflow: hidden;
  white-space: nowrap;
  text-overflow: ellipsis;
}
.dialog-main {
  display: flex;
  flex-direction: column;
  flex: 1;
  min-width: 0;
  background: var(--pc-surface);
}
.dialog-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 18px 22px 10px;
}
.dialog-title {
  margin: 0;
  font-size: 18px;
  font-weight: 600;
}
.dialog-tabs-wrap {
  flex: 1;
  min-height: 0;
  padding: 0 22px;
  display: flex;
  flex-direction: column;
  overflow-y: auto;
}
.form-stack {
  display: flex;
  flex-direction: column;
  gap: 14px;
  padding: 8px 0 14px;
}
.form-field {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.field-label {
  font-size: 12.5px;
  color: var(--pc-text-secondary);
  font-weight: 500;
}
.field-pair {
  display: grid;
  grid-template-columns: minmax(0, 1fr) 128px;
  gap: 12px;
}
.required {
  color: var(--pc-red);
}
.field-err {
  font-size: 12px;
  color: var(--pc-red);
}
.field-hint {
  margin: 0;
  font-size: 12px;
  color: var(--pc-muted);
}
.alert-col {
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: 12px;
}
.switch-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 6px 0;
}
.switch-label {
  font-size: 13px;
  color: var(--pc-text);
}
.dialog-footer {
  padding: 14px 22px;
  border-top: 1px solid var(--pc-border);
  background: var(--pc-sidebar);
}
@media (max-width: 800px) {
  .rail {
    display: none;
  }
  .device-dialog {
    width: min(520px, calc(100vw - 24px));
  }
}
@media (max-height: 410px) {
  .rail {
    display: none;
  }
}
</style>
