<script setup lang="ts">
import { computed, nextTick, reactive, ref, watch } from 'vue'
import { NModal, useMessage } from 'naive-ui'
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
const tab = ref(0)
const tabs = ['设备信息', 'SSH 认证', '高级设置']
const authLabels: Record<AuthType, string> = { password: '密码认证', key: 'SSH 私钥', agent: 'SSH Agent' }
const conflictError = ref<DeviceConflictDetails | null>(null)
const hostError = ref('')

function onTabKeydown(e: KeyboardEvent, idx: number) {
  if (e.key === 'ArrowRight') {
    e.preventDefault()
    tab.value = (idx + 1) % tabs.length
  } else if (e.key === 'ArrowLeft') {
    e.preventDefault()
    tab.value = (idx + tabs.length - 1) % tabs.length
  }
}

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
    tab.value = 0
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
      form.group_name = d.group_name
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
      form.group_name = '默认分组'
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

const existingGroupNames = computed(() => {
  const names = new Set<string>(['默认分组'])
  for (const g of store.groups) {
    if (g.name.trim()) names.add(g.name.trim())
  }
  return Array.from(names)
})

function inspectExisting(host: string) {
  emit('update:show', false)
  store.locateExistingDevice(host)
}

async function handleSubmit(event: SubmitEvent) {
  if (saving.value) return
  hostError.value = ''
  const hostTrimmed = form.host.trim()
  if (!hostTrimmed || /[\s/]/.test(hostTrimmed)) {
    tab.value = 0
    hostError.value = !hostTrimmed ? '请填写打印机 IP 地址或主机名' : 'IP 地址或主机名不能包含空格或斜杠'
    await nextTick()
    ;(event.currentTarget as HTMLFormElement).querySelector<HTMLInputElement>('#device-host-input')?.focus()
    return
  }
  const invalid = (event.currentTarget as HTMLFormElement).querySelector<HTMLInputElement>('input:invalid')
  if (invalid) {
    tab.value = Number(invalid.closest('section')!.dataset.tab)
    await nextTick()
    invalid.reportValidity()
    return
  }

  saving.value = true
  conflictError.value = null
  try {
    const input = {
      ...form,
      name: form.name.trim() || form.host.trim(),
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
        <h3 :title="form.name.trim() || form.host.trim()">{{ form.name.trim() || form.host.trim() || '新打印机' }}</h3>
        <div class="mono" :title="form.host">{{ form.host.trim() || '等待输入地址' }}</div>
        <dl>
          <div><dt>分组</dt><dd :title="form.group_name">{{ form.group_name.trim() || '默认分组' }}</dd></div>
          <div><dt>SSH 认证</dt><dd>{{ authLabels[form.auth_type] }}</dd></div>
          <div><dt>自动重连</dt><dd>{{ form.auto_connect ? '开启' : '关闭' }}</dd></div>
        </dl>
      </aside>

      <form autocomplete="off" novalidate @submit.prevent="handleSubmit">
        <header>
          <h2 id="device-title">{{ editing ? '编辑设备' : '添加设备' }}</h2>
          <button type="button" class="icon" aria-label="关闭" :disabled="saving" @click="emit('update:show', false)">
            <svg viewBox="0 0 24 24"><path d="M6 6l12 12M18 6 6 18" /></svg>
          </button>
        </header>
        <div class="tabs" role="tablist" aria-label="设备配置">
          <button
            v-for="(label, i) in tabs" :key="label" type="button"
            role="tab"
            :aria-selected="tab === i"
            :tabindex="tab === i ? 0 : -1"
            @click="tab = i"
            @keydown="onTabKeydown($event, i)"
          >{{ label }}</button>
        </div>

        <section v-show="tab === 0" data-tab="0" aria-label="设备信息">
          <label>设备名称（留空默认使用 IP 地址）
            <input v-model="form.name" placeholder="留空默认使用 IP，如：192.168.1.100" />
          </label>
          <div v-if="duplicateNameMatches.length" class="dup-alert" role="status">
            <div>已有 {{ duplicateNameMatches.length }} 台设备使用同名“{{ form.name.trim() }}”，建议补充工位或编号以便巡检区分。</div>
            <div class="dup-actions">
              <button type="button" class="dup-link" @click="form.name = suggestedUniqueName">
                采用建议名称：{{ suggestedUniqueName }}
              </button>
            </div>
          </div>
          <label>分组
            <span class="box">
              <svg viewBox="0 0 24 24"><path d="M2 7V5a1 1 0 0 1 1-1h6l3 3h8a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2ZM2 10h20" /></svg>
              <input v-model="form.group_name" list="pc-existing-groups" placeholder="默认分组" />
              <datalist id="pc-existing-groups">
                <option v-for="g in existingGroupNames" :key="g" :value="g" />
              </datalist>
            </span>
          </label>
          <div v-if="existingGroupNames.length > 0" class="group-quick-chips" role="group" aria-label="已有分组快捷选择">
            <button
              v-for="g in existingGroupNames"
              :key="g"
              type="button"
              class="group-quick-chip"
              :class="{ active: (form.group_name.trim() || '默认分组') === g }"
              @click="form.group_name = g"
            >
              {{ g }}
            </button>
          </div>
          <label>IP 地址或主机名 <span class="required">*</span>
            <span class="box">
              <svg viewBox="0 0 24 24">
                <rect x="9" y="2.5" width="6" height="5.5" rx="1" />
                <rect x="2" y="16" width="6" height="5.5" rx="1" />
                <rect x="16" y="16" width="6" height="5.5" rx="1" />
                <path d="M12 8v4M5 16v-4h14v4" />
              </svg>
              <input
                id="device-host-input"
                v-model="form.host"
                required
                pattern="[^\s\/]+"
                placeholder="192.168.1.100 或 printer.local"
                spellcheck="false"
                autocapitalize="off"
                :aria-invalid="Boolean(hostError)"
                aria-describedby="device-host-err"
                @input="hostError = ''"
              />
            </span>
            <span v-if="hostError" id="device-host-err" role="alert" style="font-size: 12px; color: var(--pc-red); margin-top: 4px">
              {{ hostError }}
            </span>
          </label>
          <div v-if="duplicateHostMatches.length || conflictError" class="dup-alert" role="alert">
            <div>
              {{ conflictError?.conflict_reason || `已有设备使用此地址或曾用地址：${duplicateHostMatches.map((m) => `${m.device.name} (${m.device.host})`).join('、')}` }}
            </div>
            <div class="dup-actions">
              <button
                v-for="m in duplicateHostMatches"
                :key="m.device.id"
                type="button"
                class="dup-link"
                @click="inspectExisting(m.device.host)"
              >
                查看已有设备（{{ m.device.name }}）
              </button>
              <button
                v-for="m in (conflictError?.existing_devices || [])"
                :key="'c-' + m.id"
                type="button"
                class="dup-link"
                @click="inspectExisting(m.host)"
              >
                查看 {{ m.name }} ({{ m.host }})
              </button>
            </div>
          </div>
          <label class="switch">
            <svg viewBox="0 0 24 24"><path d="M3 11a9 9 0 0 1 15-6l3 3m0-6v6h-6m6 5a9 9 0 0 1-15 6l-3-3m0 6v-6h6" /></svg>
            断开后自动重连
            <input v-model="form.auto_connect" type="checkbox" role="switch" />
          </label>
        </section>

        <section v-show="tab === 1" data-tab="1" aria-label="SSH 认证">
          <div class="pair">
            <label>SSH 用户名<input v-model="form.ssh_user" placeholder="anisoprint" autocomplete="username" /></label>
            <label>SSH 端口<input v-model="form.ssh_port" type="number" required min="1" max="65535" /></label>
          </div>
          <AuthMethodSelector
            v-model:auth-type="form.auth_type"
            v-model:key-path="form.ssh_key_path"
            v-model:secret="form.password"
            :has-saved-secret="Boolean(editing?.has_credential || store.defaultCredentials?.has_password)"
            :secret-placeholder="editing?.has_credential ? '留空保留已保存的凭据' : store.defaultCredentials?.has_password ? '留空沿用默认凭据' : '留空不保存凭据'"
          />
          <p v-if="form.auth_type !== 'agent'">新输入的凭据仅用于这台设备，在本机加密保存。</p>
        </section>

        <section v-show="tab === 2" data-tab="2" aria-label="高级设置">
          <div class="pair">
            <label>VNC 端口<input v-model="form.vnc_port" type="number" required min="1" max="65535" /></label>
            <label>Display<input v-model="form.x11_display" placeholder=":0" /></label>
          </div>
          <label>Xauthority 路径<input v-model="form.xauthority_path" placeholder="/home/anisoprint/.Xauthority" /></label>
          <label class="switch">启用 -noxdamage（兼容模式，仅画面不刷新时开启）<input v-model="form.use_noxdamage" type="checkbox" role="switch" /></label>
          <label>AI 访问权限
            <select v-model="form.ai_mode">
              <option value="READ_ONLY">只读 · 查看状态与截图</option>
              <option value="DISABLED">禁用 AI 访问</option>
              <option value="INTERACTIVE">交互 · 允许操作屏幕</option>
            </select>
          </label>
          <p v-if="form.ai_mode === 'INTERACTIVE'" role="alert">屏幕操作可能触发真实运动或加热，仅限已获授权且有安全措施的测试设备。</p>
          <label>备注<textarea v-model="form.notes" rows="2" placeholder="机型、测试用途或工位"></textarea></label>
        </section>

        <footer>
          <button type="button" :disabled="saving" @click="emit('update:show', false)">取消</button>
          <button type="submit" class="primary" :disabled="saving">
            <svg v-if="!editing && !saving" viewBox="0 0 24 24"><path d="M5 12h14M12 5v14" /></svg>
            {{ saving ? '保存中…' : editing ? '保存修改' : '添加设备' }}
          </button>
        </footer>
      </form>
    </div>
  </NModal>
</template>

<style scoped>
.device-dialog {
  --muted: #a8aeb9;
  --field: #101217;
  color-scheme: dark;
  display: flex;
  width: min(770px, calc(100vw - 32px));
  height: min(610px, calc(100dvh - 32px));
  overflow: hidden;
  border: 1px solid var(--pc-border-strong);
  border-radius: 14px;
  color: var(--pc-text);
  background: #171a20;
  box-shadow: 0 24px 80px #0004;
  font-size: 14px;
  line-height: 1.55;
}
html[data-theme='light'] .device-dialog {
  --muted: #576275;
  --field: #fff;
  background: var(--pc-surface);
  color-scheme: light;
}
svg {
  width: 17px;
  height: 17px;
  flex: none;
  fill: none;
  stroke: currentColor;
  stroke-width: 1.75;
  stroke-linecap: round;
  stroke-linejoin: round;
}
.rail {
  position: relative;
  display: flex;
  flex-direction: column;
  width: 258px;
  padding: 28px 24px;
  color: var(--pc-blue);
  border-right: 1px solid var(--pc-border);
  background: linear-gradient(157deg, color-mix(in srgb, var(--pc-blue) 10%, var(--pc-sidebar)), var(--pc-sidebar) 76%);
}
.rail::before {
  content: '';
  position: absolute;
  inset: 0;
  pointer-events: none;
  background-image: linear-gradient(currentColor 1px, transparent 1px), linear-gradient(90deg, currentColor 1px, transparent 1px);
  background-size: 22px 22px;
  opacity: .095;
  mask-image: linear-gradient(#000 15%, transparent 77%);
}
.printer {
  width: 100%;
  height: auto;
  min-height: 0;
  flex: 1;
  max-height: 230px;
  margin: 4px 0 23px;
  stroke-width: 1.35;
}
h2, h3 { margin: 0; font-size: 20px; font-weight: 600; }
h3, dd, .mono { overflow: hidden; white-space: nowrap; text-overflow: ellipsis; }
h3 { color: var(--pc-text); font-size: 19px; }
.mono { margin: 6px 0 22px; color: var(--muted); font-size: 13px; }
dl {
  display: grid;
  gap: 12px;
  margin: auto 0 0;
  border-top: 1px solid var(--pc-border);
  padding-top: 16px;
  font-size: 13px;
  color: var(--muted);
  grid-template-columns: minmax(0, 1fr);
}
dl div, header, footer, .switch, .tabs, button { display: flex; align-items: center; }
dt { flex: none; }
dd { margin: 0 0 0 auto; padding-left: 12px; color: var(--pc-text); }
form { display: flex; flex-direction: column; flex: 1; min-width: 0; }
header { justify-content: space-between; padding: 23px 25px 13px; }
button {
  font: inherit;
  border: none;
  background: transparent;
  color: inherit;
  cursor: pointer;
  transition: background-color .15s, color .15s, border-color .15s;
}
button:disabled { cursor: wait; opacity: .6; }
button:hover { background: var(--pc-hover); }
button:focus-visible, .choices label:has(:focus-visible), .switch input:focus-visible {
  outline: 2px solid var(--pc-blue);
  outline-offset: 2px;
}
.icon { width: 34px; height: 34px; justify-content: center; color: var(--muted); border-radius: 7px; }
header .icon { margin-right: -7px; }
header .icon svg { width: 19px; height: 19px; }
.tabs { gap: 24px; border-bottom: 1px solid var(--pc-border); margin: 0 25px; }
.tabs button {
  padding: 0 0 9px;
  min-height: 40px;
  color: var(--muted);
  border-bottom: 2px solid transparent;
}
.tabs button:hover { background: transparent; color: var(--pc-text); }
.tabs button[aria-selected=true] { color: var(--pc-blue); border-color: currentColor; font-weight: 600; }
section {
  flex: 1;
  overflow-y: auto;
  overscroll-behavior: contain;
  scrollbar-width: thin;
  scrollbar-color: var(--pc-border-strong) transparent;
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  align-content: start;
  gap: 16px;
  padding: 21px 25px;
  font-size: 13px;
  animation: reveal .18s ease-out;
}
@keyframes reveal { from { opacity: .4; transform: translateX(5px); } }
section[data-tab="1"] { gap: 13px; }
.required, [role=alert] { color: var(--pc-red); }
.box { display: block; position: relative; }
.box > svg { position: absolute; top: 12px; left: 12px; color: var(--muted); pointer-events: none; }
.box > svg + input { padding-left: 39px; }
#device-secret { padding-right: 43px; }
.box .icon { position: absolute; right: 4px; top: 3px; }
input:not([type=checkbox],[type=radio]), select, textarea {
  display: block;
  background: var(--field);
  border: 1px solid var(--pc-border-strong);
  border-radius: 7px;
  outline: none;
  height: 41px;
  width: 100%;
  margin-top: 7px;
  padding: 0 12px;
  font: inherit;
  font-size: 14px;
  color: var(--pc-text);
  transition: border-color .15s, box-shadow .15s;
}
textarea { min-height: 70px; padding-top: 8px; resize: vertical; }
input::placeholder, textarea::placeholder { color: var(--pc-muted); }
input:not([type=checkbox],[type=radio]):focus, select:focus, textarea:focus {
  border-color: var(--pc-blue);
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--pc-blue) 11%, transparent);
}
.pair { display: grid; grid-template-columns: minmax(0, 1fr) 116px; gap: 14px; }
.switch { gap: 9px; cursor: pointer; font-size: 14px; }
.switch svg { color: var(--muted); }
.switch input {
  appearance: none;
  width: 35px;
  height: 20px;
  margin: 0 0 0 auto;
  background: var(--pc-muted);
  border-radius: 20px;
  padding: 3px;
  cursor: pointer;
  transition: background-color .15s;
}
.switch input:checked { background: #336fea; }
.switch input::before {
  content: '';
  pointer-events: none;
  display: block;
  width: 14px;
  height: 14px;
  border-radius: 50%;
  background: white;
  transition: transform .16s;
}
.switch input:checked::before { transform: translateX(15px); }
section:first-of-type .switch { margin-top: 7px; }
.choices {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 3px;
  padding: 3px;
  margin-top: 7px;
  background: var(--field);
  border: 1px solid var(--pc-border);
  border-radius: 7px;
}
.choices label { display: grid; place-items: center; min-height: 33px; border-radius: 4px; color: var(--muted); cursor: pointer; }
.choices input { position: absolute; width: 1px; height: 1px; opacity: 0; }
.choices label:has(:checked) { color: var(--pc-blue); background: color-mix(in srgb, var(--pc-blue) 12%, var(--field)); }
p { margin: 0; font-size: 12px; color: var(--muted); }
footer { justify-content: flex-end; gap: 9px; padding: 17px 25px 19px; border-top: 1px solid var(--pc-border); }
footer button { padding: 0 17px; border-radius: 7px; border: 1px solid var(--pc-border-strong); min-height: 39px; }
.primary { gap: 7px; justify-content: center; min-width: 108px; font-weight: 600; color: white; background: #336fea; border-color: transparent; }
.primary:hover { background: #2563d8; }
@media (max-width: 800px) {
  .rail { display: none; }
  .device-dialog { width: min(520px, calc(100vw - 22px)); }
}
@media (max-width: 575px), (max-height: 600px) {
  header, footer { padding: 13px 17px; }
  .tabs { margin: 0 17px; gap: 20px; }
  section { padding: 16px 17px; gap: 13px; }
  .pair { grid-template-columns: minmax(0, 1fr) 94px; gap: 10px; }
}
@media (max-height: 410px) {
  .rail { display: none; }
}
.dup-alert {
  padding: 8px 10px;
  border-radius: 8px;
  border: 1px solid rgba(245, 158, 11, 0.45);
  background: rgba(245, 158, 11, 0.12);
  color: var(--pc-amber, #f59e0b);
  font-size: 12px;
  line-height: 1.45;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.dup-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
.dup-link {
  border: 1px solid currentColor;
  background: transparent;
  color: inherit;
  border-radius: 6px;
  padding: 2px 8px;
  font-size: 12px;
  cursor: pointer;
}
.group-quick-chips {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-top: -6px;
}
.group-quick-chip {
  height: 24px;
  padding: 0 9px;
  border-radius: 999px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  color: var(--pc-muted);
  font-size: var(--pc-fs-meta);
  cursor: pointer;
  transition: border-color 0.15s ease, color 0.15s ease, background-color 0.15s ease;
}
.group-quick-chip:hover {
  border-color: var(--pc-border-strong);
  color: var(--pc-text);
}
.group-quick-chip.active {
  border-color: var(--pc-blue);
  background: color-mix(in srgb, var(--pc-blue) 12%, var(--pc-surface));
  color: var(--pc-blue);
  font-weight: 600;
}
</style>
