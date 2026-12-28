<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { NCheckbox, NInput, NModal, NRadioButton, NRadioGroup, NSelect, NSwitch, useMessage } from 'naive-ui'
import { ApiError, api } from '../api/client'
import { BUILTIN_GCODE_QUICK_ACTIONS, STANDARD_GCODES, assessPrintingRisk } from '../data/standardGcodes'
import {
  buildMacroCommand,
  compileConsoleFilterMatcher,
  getDefaultConsoleFilterConfig,
  loadConsoleFilterConfig,
  saveConsoleFilterConfig,
  validateFilterPattern,
  type ConsoleFilterConfig,
  type ConsoleFilterMatchType,
  type ConsoleFilterRule,
} from '../utils/gcodeFilters'
import type {
  DeviceView,
  GcodeCommandSpec,
  GcodeConsoleState,
  GcodeMacroSpec,
  GcodePreset,
  GcodeStoreEntry,
} from '../types'

interface ConsoleDisplayItem {
  key: string
  time: number
  kind: 'command' | 'response' | 'error' | 'meta'
  text: string
  durationMs?: number
}

interface AutocompleteCandidate {
  key: string
  label: string
  insertText: string
  source: 'preset' | 'macro' | 'firmware' | 'standard'
  description: string
}

const MAX_HISTORY = 100
const STORE_POLL_INTERVAL_MS = 2500
const timeFormatter = new Intl.DateTimeFormat(undefined, {
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
  hour12: false,
})

const props = defineProps<{
  devView: DeviceView
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'switch-mode', mode: 'terminal' | 'camera'): void
}>()

const message = useMessage()

const loadingState = ref(false)
const executing = ref(false)
const consoleState = ref<GcodeConsoleState | null>(null)
const storeEntries = ref<GcodeStoreEntry[]>([])
const localNotices = ref<ConsoleDisplayItem[]>([])
const clearedWatermark = ref(0)

const presets = ref<GcodePreset[]>([])
const loadingPresets = ref(false)

const commandInput = ref('')
const history = ref<string[]>([])
const historyIndex = ref(-1)
const draftBeforeHistory = ref('')

const followScroll = ref(true)
const outputRef = ref<HTMLElement | null>(null)
const inputRef = ref<HTMLTextAreaElement | null>(null)

// Autocomplete state
const autocompleteDismissed = ref(false)
const autocompleteIndex = ref(0)

// Modals
const showCatalogModal = ref(false)
const catalogFilter = ref<'all' | 'macro' | 'firmware' | 'standard'>('all')
const catalogQuery = ref('')

const showPresetModal = ref(false)
const savingPreset = ref(false)
const editingPresetId = ref<string | null>(null)
const presetFormName = ref('')
const presetFormScript = ref('')
const presetFormDescription = ref('')
const presetFormScope = ref<'device' | 'global'>('device')

const showPrintingRiskModal = ref(false)
const pendingRiskScript = ref('')
const pendingRiskCommands = ref<string[]>([])

const showEmergencyModal = ref(false)
const emergencyStopping = ref(false)

// Macro panel state
const showMacroPanel = ref(localStorage.getItem('pc-gcode-macro-panel-open') === '1')
const showInternalMacros = ref(false)
const macroSearch = ref('')
const showMacroParamModal = ref(false)
const activeMacroSpec = ref<GcodeMacroSpec | null>(null)
const macroParamValues = ref<Record<string, string>>({})

watch(showMacroPanel, (open) => {
  try {
    localStorage.setItem('pc-gcode-macro-panel-open', open ? '1' : '0')
  } catch {
    // ignore storage errors
  }
})

// Console output spam filter state
const filterConfig = ref<ConsoleFilterConfig>(loadConsoleFilterConfig())
const showFilterModal = ref(false)
const newFilterName = ref('')
const newFilterType = ref<ConsoleFilterMatchType>('contains')
const newFilterPattern = ref('')
const newFilterError = ref('')

const FILTER_TYPE_OPTIONS = [
  { label: '包含', value: 'contains' },
  { label: '前缀', value: 'starts_with' },
  { label: '正则', value: 'regex' },
]

watch(
  filterConfig,
  (next) => {
    saveConsoleFilterConfig(next)
  },
  { deep: true },
)

const activeFilterMatcher = computed(() => compileConsoleFilterMatcher(filterConfig.value))

let pollTimer: number | null = null
let pollingStore = false
let noticeSeq = 0

const isPrinting = computed(() => {
  const st = (props.devView.status.print_job?.state || '').trim().toLowerCase()
  return st === 'printing'
})

const isAIControlling = computed(() => props.devView.status.control_mode === 'AI_CONTROL')

const klippyBadge = computed(() => {
  if (loadingState.value && !consoleState.value) {
    return { label: '连接中', cls: 'connecting' }
  }
  if (!consoleState.value) {
    return { label: '未就绪', cls: 'muted' }
  }
  if (consoleState.value.auth_required) {
    return { label: '需认证', cls: 'error' }
  }
  if (!consoleState.value.reachable) {
    return { label: '不可达', cls: 'error' }
  }
  const st = (consoleState.value.klippy_state || 'ready').toLowerCase()
  if (st === 'ready') return { label: 'ready', cls: 'ready' }
  if (st === 'startup') return { label: 'startup', cls: 'connecting' }
  return { label: st || 'error', cls: 'error' }
})

const endpointLabel = computed(() => {
  if (consoleState.value?.endpoint) {
    return consoleState.value.endpoint.replace(/^https?:\/\//, '')
  }
  const port = props.devView.device.moonraker_port || 7125
  return `${props.devView.device.host}:${port}`
})

const displayLines = computed<ConsoleDisplayItem[]>(() => {
  const items: ConsoleDisplayItem[] = []
  storeEntries.value.forEach((entry, idx) => {
    if (entry.time && entry.time <= clearedWatermark.value) {
      return
    }
    const msg = (entry.message || '').trimEnd()
    if (!msg) return
    let kind: ConsoleDisplayItem['kind'] = entry.type === 'command' ? 'command' : 'response'
    if (kind === 'response' && msg.startsWith('!!')) {
      kind = 'error'
    }
    items.push({
      key: `mr-${entry.time}-${idx}`,
      time: entry.time,
      kind,
      text: msg,
    })
  })
  for (const notice of localNotices.value) {
    if (notice.time > clearedWatermark.value) {
      items.push(notice)
    }
  }
  items.sort((a, b) => a.time - b.time)
  return items
})

const filteredDisplayLines = computed<ConsoleDisplayItem[]>(() => {
  const match = activeFilterMatcher.value
  return displayLines.value.filter((item) => {
    // Never hide error lines or local meta notices.
    if (item.kind === 'error' || item.kind === 'meta') {
      return true
    }
    return !match(item.text)
  })
})

const hiddenLineCount = computed(() => Math.max(0, displayLines.value.length - filteredDisplayLines.value.length))

const macroCatalog = computed<GcodeMacroSpec[]>(() => {
  const details = consoleState.value?.macro_details
  if (Array.isArray(details) && details.length > 0) {
    return details
  }
  const helpMap = new Map<string, string>()
  for (const cmd of consoleState.value?.commands ?? []) {
    if (cmd.is_macro && cmd.help) {
      helpMap.set(cmd.name.toUpperCase(), cmd.help)
    }
  }
  return (consoleState.value?.macros ?? []).map((name) => ({
    name,
    description: helpMap.get(name.toUpperCase()) || '',
    internal: name.startsWith('_'),
    params: [],
  }))
})

const visibleMacros = computed<GcodeMacroSpec[]>(() => {
  const q = macroSearch.value.trim().toLowerCase()
  return macroCatalog.value.filter((m) => {
    if (!showInternalMacros.value && m.internal) return false
    if (!q) return true
    return (
      m.name.toLowerCase().includes(q) ||
      (m.description && m.description.toLowerCase().includes(q))
    )
  })
})

const publicMacroCount = computed(() => macroCatalog.value.filter((m) => !m.internal).length)

const macroPreviewCommand = computed(() => {
  if (!activeMacroSpec.value) return ''
  return buildMacroCommand(activeMacroSpec.value.name, macroParamValues.value)
})

function handleMacroButtonClick(macro: GcodeMacroSpec, ev: MouseEvent) {
  if (ev.shiftKey) {
    fillInput(macro.name)
    return
  }
  if (macro.params && macro.params.length > 0) {
    activeMacroSpec.value = macro
    const init: Record<string, string> = {}
    for (const p of macro.params) {
      init[p.name] = p.default_value || ''
    }
    macroParamValues.value = init
    showMacroParamModal.value = true
    return
  }
  requestSendScript(macro.name)
}

function fillActiveMacroCommand() {
  const cmd = macroPreviewCommand.value.trim()
  if (!cmd) return
  showMacroParamModal.value = false
  fillInput(cmd)
}

function executeActiveMacroCommand() {
  const cmd = macroPreviewCommand.value.trim()
  if (!cmd) return
  showMacroParamModal.value = false
  requestSendScript(cmd)
}

function addCustomFilterRule() {
  const err = validateFilterPattern(newFilterType.value, newFilterPattern.value)
  if (err) {
    newFilterError.value = err
    return
  }
  newFilterError.value = ''
  const pattern = newFilterPattern.value.trim()
  const name = newFilterName.value.trim() || pattern
  const rule: ConsoleFilterRule = {
    id: `custom-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`,
    name,
    type: newFilterType.value,
    pattern,
    enabled: true,
    builtin: false,
  }
  filterConfig.value = {
    ...filterConfig.value,
    rules: [...filterConfig.value.rules, rule],
  }
  newFilterName.value = ''
  newFilterPattern.value = ''
}

function deleteCustomFilterRule(id: string) {
  filterConfig.value = {
    ...filterConfig.value,
    rules: filterConfig.value.rules.filter((r) => r.id !== id),
  }
}

function resetFilterRules() {
  filterConfig.value = getDefaultConsoleFilterConfig()
  newFilterError.value = ''
}

const mergedCatalog = computed<
  Array<{ name: string; source: 'macro' | 'firmware' | 'standard'; description: string; syntax?: string }>
>(() => {
  const map = new Map<
    string,
    { name: string; source: 'macro' | 'firmware' | 'standard'; description: string; syntax?: string }
  >()

  for (const std of STANDARD_GCODES) {
    map.set(std.name.toUpperCase(), {
      name: std.name,
      source: 'standard',
      syntax: std.syntax,
      description: std.description,
    })
  }

  for (const cmd of consoleState.value?.commands ?? []) {
    const key = cmd.name.toUpperCase()
    const prev = map.get(key)
    const src: 'macro' | 'firmware' = cmd.is_macro ? 'macro' : 'firmware'
    map.set(key, {
      name: cmd.name,
      source: src,
      syntax: prev?.syntax,
      description: cmd.help?.trim() || prev?.description || (cmd.is_macro ? '自定义 Klipper 宏' : 'Klipper 固件指令'),
    })
  }

  for (const macroName of consoleState.value?.macros ?? []) {
    const key = macroName.toUpperCase()
    if (!map.has(key)) {
      map.set(key, {
        name: macroName,
        source: 'macro',
        description: '自定义 Klipper 宏',
      })
    }
  }

  return Array.from(map.values()).sort((a, b) => a.name.localeCompare(b.name))
})

const filteredCatalog = computed(() => {
  const q = catalogQuery.value.trim().toLowerCase()
  return mergedCatalog.value.filter((item) => {
    if (catalogFilter.value !== 'all' && item.source !== catalogFilter.value) {
      return false
    }
    if (!q) return true
    return (
      item.name.toLowerCase().includes(q) ||
      item.description.toLowerCase().includes(q) ||
      (item.syntax && item.syntax.toLowerCase().includes(q))
    )
  })
})

const autocompleteCandidates = computed<AutocompleteCandidate[]>(() => {
  if (autocompleteDismissed.value) return []
  const raw = commandInput.value
  if (!raw || raw.includes('\n')) return []
  const trimmed = raw.trimStart()
  if (!trimmed || /\s/.test(trimmed)) return []
  const needle = trimmed.toLowerCase()

  const list: AutocompleteCandidate[] = []
  const seen = new Set<string>()

  // 1. Saved presets first
  for (const p of presets.value) {
    if (p.name.toLowerCase().includes(needle) || p.script.toLowerCase().startsWith(needle)) {
      const k = `preset:${p.id}`
      if (!seen.has(k)) {
        seen.add(k)
        list.push({
          key: k,
          label: `${p.name} (${p.script.split('\n')[0]})`,
          insertText: p.script,
          source: 'preset',
          description: p.description || (p.device_id ? '本机常用指令' : '全局常用指令'),
        })
      }
    }
  }

  // 2. Macros & Firmware & Standard commands
  const rankWeight = { macro: 0, firmware: 1, standard: 2 }
  const cmdMatches = mergedCatalog.value
    .filter((c) => c.name.toLowerCase().startsWith(needle))
    .sort((a, b) => rankWeight[a.source] - rankWeight[b.source] || a.name.localeCompare(b.name))

  for (const c of cmdMatches) {
    const k = `cmd:${c.name.toUpperCase()}`
    if (!seen.has(k)) {
      seen.add(k)
      list.push({
        key: k,
        label: c.name,
        insertText: c.name,
        source: c.source,
        description: c.description,
      })
    }
    if (list.length >= 8) break
  }

  return list.slice(0, 8)
})

watch(autocompleteCandidates, (next) => {
  if (autocompleteIndex.value >= next.length) {
    autocompleteIndex.value = 0
  }
})

function historyStorageKey(deviceId: string): string {
  return `pc-gcode-history:${deviceId}`
}

function loadHistory(deviceId: string) {
  historyIndex.value = -1
  draftBeforeHistory.value = ''
  try {
    const raw = localStorage.getItem(historyStorageKey(deviceId))
    const parsed = raw ? JSON.parse(raw) : []
    history.value = Array.isArray(parsed)
      ? parsed.filter((x): x is string => typeof x === 'string' && x.trim().length > 0).slice(0, MAX_HISTORY)
      : []
  } catch {
    history.value = []
  }
}

function pushHistory(script: string) {
  const clean = script.trim()
  if (!clean) return
  const deduped = [clean, ...history.value.filter((item) => item !== clean)].slice(0, MAX_HISTORY)
  history.value = deduped
  historyIndex.value = -1
  draftBeforeHistory.value = ''
  try {
    localStorage.setItem(historyStorageKey(props.devView.device.id), JSON.stringify(deduped))
  } catch {
    // ignore storage quota errors
  }
}

function formatTime(unixSec: number): string {
  if (!unixSec || !Number.isFinite(unixSec)) return '--:--:--'
  return timeFormatter.format(unixSec * 1000)
}

function scrollToBottom(force = false) {
  if (!force && !followScroll.value) return
  nextTick(() => {
    const el = outputRef.value
    if (el) {
      el.scrollTop = el.scrollHeight
    }
  })
}

function handleOutputScroll() {
  const el = outputRef.value
  if (!el) return
  const distanceFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight
  followScroll.value = distanceFromBottom <= 28
}

function appendNotice(kind: ConsoleDisplayItem['kind'], text: string, durationMs?: number) {
  const nowSec = Date.now() / 1000
  localNotices.value.push({
    key: `loc-${++noticeSeq}-${Date.now()}`,
    time: nowSec,
    kind,
    text,
    durationMs,
  })
  if (localNotices.value.length > 100) {
    localNotices.value = localNotices.value.slice(-100)
  }
  scrollToBottom()
}

async function loadConsole(silent = false) {
  const id = props.devView.device.id
  if (!silent) loadingState.value = true
  try {
    const st = await api.getGcodeConsole(id)
    if (props.devView.device.id !== id) return
    consoleState.value = st
    if (Array.isArray(st.store)) {
      storeEntries.value = st.store
    }
    scrollToBottom()
  } catch (err: any) {
    if (!silent) {
      appendNotice('error', err?.message || '读取 G-code 控制台状态失败')
    }
  } finally {
    if (!silent) loadingState.value = false
  }
}

async function pollStore() {
  const id = props.devView.device.id
  if (pollingStore || document.hidden || !consoleState.value?.reachable) return
  pollingStore = true
  try {
    const res = await api.getGcodeStore(id, 120)
    if (props.devView.device.id !== id) return
    const next = res.store ?? []
    const prev = storeEntries.value
    const prevFirst = prev.length > 0 ? prev[0] : null
    const nextFirst = next.length > 0 ? next[0] : null
    const prevLast = prev.length > 0 ? prev[prev.length - 1] : null
    const nextLast = next.length > 0 ? next[next.length - 1] : null
    if (
      next.length === prev.length &&
      prevFirst?.time === nextFirst?.time &&
      prevLast?.time === nextLast?.time &&
      prevLast?.message === nextLast?.message
    ) {
      return
    }
    storeEntries.value = next
    scrollToBottom()
  } catch {
    // Ignore transient polling errors; explicit actions or manual refresh surface details.
  } finally {
    pollingStore = false
  }
}

async function loadPresets() {
  const id = props.devView.device.id
  loadingPresets.value = true
  try {
    const res = await api.listGcodePresets(id)
    if (props.devView.device.id !== id) return
    presets.value = res.presets ?? []
  } catch (err: any) {
    message.warning(err?.message || '读取常用指令失败')
  } finally {
    loadingPresets.value = false
  }
}

function startPolling() {
  stopPolling()
  pollTimer = window.setInterval(() => {
    void pollStore()
  }, STORE_POLL_INTERVAL_MS)
}

function stopPolling() {
  if (pollTimer !== null) {
    window.clearInterval(pollTimer)
    pollTimer = null
  }
}

function requestSendScript(rawScript?: string) {
  const script = (rawScript ?? commandInput.value).trim()
  if (!script || executing.value) return

  // Per UX rule: ONLY confirm high-risk commands when actively printing.
  const risk = assessPrintingRisk(script, isPrinting.value)
  if (risk.risky) {
    pendingRiskScript.value = script
    pendingRiskCommands.value = risk.matchedCommands
    showPrintingRiskModal.value = true
    return
  }

  void executeScriptNow(script, rawScript === undefined)
}

async function confirmRiskSend() {
  const script = pendingRiskScript.value
  const clearInput = script === commandInput.value.trim()
  showPrintingRiskModal.value = false
  pendingRiskScript.value = ''
  pendingRiskCommands.value = []
  if (script) {
    await executeScriptNow(script, clearInput)
  }
}

async function executeScriptNow(script: string, clearInputAfter: boolean) {
  const id = props.devView.device.id
  executing.value = true
  pushHistory(script)
  if (clearInputAfter) {
    commandInput.value = ''
  }
  autocompleteDismissed.value = false

  try {
    const res = await api.executeGcode(id, script)
    appendNotice('meta', `已发送 (${res.duration_ms}ms): ${script.replace(/\n+/g, ' ; ')}`, res.duration_ms)
    await pollStore()
    if (props.devView.device.id === id && consoleState.value && !consoleState.value.reachable) {
      await loadConsole(true)
    }
  } catch (err: any) {
    const errText = err instanceof ApiError ? err.message : err?.message || 'G-code 执行失败'
    appendNotice('error', `${script.split('\n')[0]} -> ${errText}`)
    await pollStore()
  } finally {
    executing.value = false
    nextTick(() => inputRef.value?.focus())
  }
}

async function handleEmergencyStopConfirm() {
  if (emergencyStopping.value) return
  emergencyStopping.value = true
  try {
    await api.emergencyStopGcode(props.devView.device.id)
    showEmergencyModal.value = false
    message.warning('已触发急停 (M112)')
    appendNotice('error', '已执行紧急停机 (M112 / emergency_stop)')
    await loadConsole(true)
  } catch (err: any) {
    message.error(err?.message || '急停请求失败')
  } finally {
    emergencyStopping.value = false
  }
}

function handleQuickActionClick(script: string, ev: MouseEvent) {
  if (ev.shiftKey) {
    fillInput(script)
    return
  }
  requestSendScript(script)
}

function fillInput(script: string) {
  commandInput.value = script
  autocompleteDismissed.value = true
  nextTick(() => {
    inputRef.value?.focus()
    autoResizeTextarea()
  })
}

function applyAutocomplete(cand: AutocompleteCandidate) {
  commandInput.value = cand.insertText + (cand.insertText.includes('\n') ? '' : ' ')
  autocompleteDismissed.value = true
  nextTick(() => {
    inputRef.value?.focus()
    autoResizeTextarea()
  })
}

function clearConsoleView() {
  const latestStoreTime = storeEntries.value.reduce((mx, e) => Math.max(mx, e.time || 0), 0)
  const latestLocalTime = localNotices.value.reduce((mx, e) => Math.max(mx, e.time || 0), 0)
  clearedWatermark.value = Math.max(clearedWatermark.value, latestStoreTime, latestLocalTime, Date.now() / 1000)
  localNotices.value = []
}

function openCreatePresetModal(initialScript = '') {
  editingPresetId.value = null
  presetFormName.value = ''
  presetFormScript.value = initialScript.trim()
  presetFormDescription.value = ''
  presetFormScope.value = 'device'
  showPresetModal.value = true
}

function openEditPresetModal(preset: GcodePreset) {
  editingPresetId.value = preset.id
  presetFormName.value = preset.name
  presetFormScript.value = preset.script
  presetFormDescription.value = preset.description || ''
  presetFormScope.value = preset.device_id ? 'device' : 'global'
  showPresetModal.value = true
}

async function savePresetModal() {
  const name = presetFormName.value.trim()
  const script = presetFormScript.value.trim()
  if (!name || !script) {
    message.warning('请填写常用指令名称和 G-code 内容')
    return
  }
  savingPreset.value = true
  const payload = {
    device_id: presetFormScope.value === 'device' ? props.devView.device.id : '',
    name,
    script,
    description: presetFormDescription.value.trim(),
  }
  try {
    if (editingPresetId.value) {
      await api.updateGcodePreset(editingPresetId.value, payload)
      message.success('已更新常用指令')
    } else {
      await api.createGcodePreset(payload)
      message.success('已收藏为常用指令')
    }
    showPresetModal.value = false
    await loadPresets()
  } catch (err: any) {
    message.error(err?.message || '保存常用指令失败')
  } finally {
    savingPreset.value = false
  }
}

async function deleteEditingPreset() {
  if (!editingPresetId.value || savingPreset.value) return
  savingPreset.value = true
  try {
    await api.deleteGcodePreset(editingPresetId.value)
    message.success('已删除常用指令')
    showPresetModal.value = false
    await loadPresets()
  } catch (err: any) {
    message.error(err?.message || '删除失败')
  } finally {
    savingPreset.value = false
  }
}

function autoResizeTextarea() {
  const el = inputRef.value
  if (!el) return
  el.style.height = 'auto'
  const nextHeight = Math.min(96, Math.max(28, el.scrollHeight + el.offsetHeight - el.clientHeight))
  el.style.height = `${nextHeight}px`
}

function handleInput() {
  autocompleteDismissed.value = false
  autoResizeTextarea()
}

function handleInputKeydown(ev: KeyboardEvent) {
  const cands = autocompleteCandidates.value
  if (cands.length > 0) {
    if (ev.key === 'Tab') {
      ev.preventDefault()
      applyAutocomplete(cands[autocompleteIndex.value] || cands[0])
      return
    }
    if (ev.key === 'ArrowDown') {
      ev.preventDefault()
      autocompleteIndex.value = (autocompleteIndex.value + 1) % cands.length
      return
    }
    if (ev.key === 'ArrowUp') {
      ev.preventDefault()
      autocompleteIndex.value = (autocompleteIndex.value - 1 + cands.length) % cands.length
      return
    }
    if (ev.key === 'Escape') {
      ev.preventDefault()
      autocompleteDismissed.value = true
      return
    }
  }

  if (ev.key === 'Enter' && !ev.shiftKey) {
    ev.preventDefault()
    requestSendScript()
    return
  }

  if (ev.ctrlKey && (ev.key === 'l' || ev.key === 'L')) {
    ev.preventDefault()
    clearConsoleView()
    return
  }

  // History navigation only when input is empty or single-line
  if (!commandInput.value.includes('\n')) {
    if (ev.key === 'ArrowUp' && history.value.length > 0) {
      ev.preventDefault()
      if (historyIndex.value === -1) {
        draftBeforeHistory.value = commandInput.value
      }
      const nextIdx = Math.min(history.value.length - 1, historyIndex.value + 1)
      historyIndex.value = nextIdx
      commandInput.value = history.value[nextIdx]
      autocompleteDismissed.value = true
      nextTick(autoResizeTextarea)
      return
    }
    if (ev.key === 'ArrowDown' && historyIndex.value !== -1) {
      ev.preventDefault()
      const nextIdx = historyIndex.value - 1
      historyIndex.value = nextIdx
      commandInput.value = nextIdx >= 0 ? history.value[nextIdx] : draftBeforeHistory.value
      autocompleteDismissed.value = true
      nextTick(autoResizeTextarea)
    }
  }
}

watch(
  () => props.devView.device.id,
  (id) => {
    consoleState.value = null
    storeEntries.value = []
    localNotices.value = []
    clearedWatermark.value = 0
    commandInput.value = ''
    followScroll.value = true
    loadHistory(id)
    void loadConsole(false)
    void loadPresets()
  },
)

onMounted(() => {
  loadHistory(props.devView.device.id)
  void loadConsole(false)
  void loadPresets()
  startPolling()
})

onBeforeUnmount(() => {
  stopPolling()
})
</script>

<template>
  <aside class="gcode-panel" aria-label="G-code 指令控制台">
    <div class="gcode-head">
      <div class="gcode-head-left">
        <span class="gcode-dot" :class="klippyBadge.cls" />
        <div class="pane-tabs" role="tablist" aria-label="右侧调试面板切换">
          <button type="button" role="tab" aria-selected="true" class="pane-tab active">G-code</button>
          <button type="button" role="tab" aria-selected="false" class="pane-tab" @click="emit('switch-mode', 'terminal')">
            SSH 终端
          </button>
          <button type="button" role="tab" aria-selected="false" class="pane-tab" @click="emit('switch-mode', 'camera')">
            摄像头
          </button>
        </div>
        <span class="gcode-host mono truncate" :title="endpointLabel">{{ endpointLabel }}</span>
        <span class="klippy-pill" :class="klippyBadge.cls">{{ klippyBadge.label }}</span>
      </div>

      <div class="gcode-head-actions">
        <button
          type="button"
          class="gcode-icon-btn"
          :class="{ active: filterConfig.enabled && hiddenLineCount > 0 }"
          title="配置控制台刷屏输出过滤规则"
          @click="showFilterModal = true"
        >
          {{ hiddenLineCount > 0 ? `过滤 (-${hiddenLineCount})` : '过滤' }}
        </button>
        <button type="button" class="gcode-icon-btn" title="刷新状态与记录" @click="loadConsole(false)">刷新</button>
        <button type="button" class="gcode-icon-btn" title="清空当前视图 (Ctrl+L)" @click="clearConsoleView">清屏</button>
        <button
          type="button"
          class="gcode-estop-btn"
          title="紧急停机 (M112)"
          @click="showEmergencyModal = true"
        >
          急停
        </button>
        <button type="button" class="gcode-icon-btn" title="收起面板" @click="emit('close')">关闭</button>
      </div>
    </div>

    <div v-if="isPrinting" class="gcode-banner warn">
      <span>正在打印 {{ devView.status.print_job?.filename || '' }}：发送运动、温控或重启等高危指令前将弹窗确认</span>
    </div>

    <div v-if="isAIControlling" class="gcode-banner info">
      <span>当前设备正处于 AI 屏幕控制中，请留意协同操作冲突</span>
    </div>

    <div v-if="consoleState && (!consoleState.reachable || consoleState.auth_required || consoleState.error)" class="gcode-banner err">
      <span class="truncate">{{ consoleState.error || 'Moonraker 连接异常' }}</span>
      <button type="button" class="gcode-retry-btn" @click="loadConsole(false)">重试</button>
    </div>

    <div class="gcode-presets-bar">
      <button
        v-for="preset in presets"
        :key="preset.id"
        type="button"
        class="preset-chip saved"
        :title="`${preset.script}\n${preset.device_id ? '仅当前设备' : '全局常用'} · 左键执行 · Shift+左键填入`"
        @click="handleQuickActionClick(preset.script, $event)"
        @contextmenu.prevent="openEditPresetModal(preset)"
      >
        <span class="preset-star">★</span>
        <span class="truncate">{{ preset.name }}</span>
        <span
          class="preset-edit-hit"
          title="编辑或删除此常用指令"
          @click.stop="openEditPresetModal(preset)"
        >
          ✎
        </span>
      </button>

      <button
        v-for="item in BUILTIN_GCODE_QUICK_ACTIONS"
        :key="item.label"
        type="button"
        class="preset-chip"
        :title="`${item.hint}\n左键执行 · Shift+左键填入`"
        @click="handleQuickActionClick(item.script, $event)"
      >
        {{ item.label }}
      </button>

      <button
        type="button"
        class="preset-chip utility"
        :class="{ active: showMacroPanel }"
        title="展开或收起 Klipper 自定义宏快捷按钮面板"
        @click="showMacroPanel = !showMacroPanel"
      >
        宏面板 ({{ publicMacroCount }}) {{ showMacroPanel ? '▴' : '▾' }}
      </button>
      <button
        type="button"
        class="preset-chip utility"
        title="查看设备支持的 Klipper 指令、自定义宏与标准 G/M 码"
        @click="showCatalogModal = true"
      >
        指令/宏 ({{ mergedCatalog.length }})
      </button>
      <button
        type="button"
        class="preset-chip utility"
        title="将指令收藏为常用"
        @click="openCreatePresetModal(commandInput)"
      >
        + 常用
      </button>
    </div>

    <div v-if="showMacroPanel" class="gcode-macro-drawer">
      <div class="macro-drawer-head">
        <input
          v-model="macroSearch"
          type="text"
          class="macro-search-input"
          placeholder="筛选宏名称或说明..."
          aria-label="筛选宏"
        />
        <label class="macro-internal-toggle">
          <NCheckbox v-model:checked="showInternalMacros" size="small" />
          <span>显示内部宏 (_)</span>
        </label>
      </div>
      <div v-if="visibleMacros.length === 0" class="macro-drawer-empty">
        {{ macroCatalog.length === 0 ? '未检测到自定义 Klipper 宏' : '无匹配的宏' }}
      </div>
      <div v-else class="macro-grid">
        <button
          v-for="macro in visibleMacros"
          :key="macro.name"
          type="button"
          class="macro-btn"
          :class="{ internal: macro.internal, parameterized: (macro.params?.length ?? 0) > 0 }"
          :title="`${macro.name}${macro.description ? `\n${macro.description}` : ''}${macro.params?.length ? `\n参数: ${macro.params.map((p) => p.name).join(', ')}` : ''}\n左键执行 · Shift+左键填入 · 右键收藏`"
          @click="handleMacroButtonClick(macro, $event)"
          @contextmenu.prevent="openCreatePresetModal(macro.name)"
        >
          <span class="macro-btn-name mono truncate">{{ macro.name }}</span>
          <span v-if="macro.params && macro.params.length > 0" class="macro-param-badge">
            {{ macro.params.length }}参
          </span>
        </button>
      </div>
    </div>

    <div ref="outputRef" class="gcode-output mono" @scroll="handleOutputScroll">
      <div v-if="filteredDisplayLines.length === 0" class="gcode-empty">
        <template v-if="hiddenLineCount > 0">
          <div>当前共有 {{ hiddenLineCount }} 条输出被刷屏过滤规则隐藏。</div>
          <div class="gcode-empty-sub">
            <button type="button" class="gcode-inline-link" @click="filterConfig.enabled = false">临时显示全部输出</button>
            ·
            <button type="button" class="gcode-inline-link" @click="showFilterModal = true">管理过滤规则</button>
          </div>
        </template>
        <template v-else>
          <div>已就绪，输入 G-code 后按 Enter 发送（Shift+Enter 换行，↑/↓ 翻历史，Tab 自动补全）。</div>
          <div class="gcode-empty-sub">
            非打印状态下指令直接下发不弹窗；仅在打印中发送高危指令时弹出确认。
          </div>
        </template>
      </div>

      <div v-for="item in filteredDisplayLines" :key="item.key" class="gcode-row" :class="item.kind">
        <span class="gcode-time">{{ formatTime(item.time) }}</span>
        <span v-if="item.kind === 'command'" class="gcode-sign">&gt;</span>
        <span class="gcode-msg">{{ item.text }}</span>
        <button
          v-if="item.kind === 'command'"
          type="button"
          class="row-fav-btn"
          title="收藏为常用指令"
          @click="openCreatePresetModal(item.text)"
        >
          ★
        </button>
      </div>

      <div v-if="executing" class="gcode-row meta">
        <span class="gcode-time">...</span>
        <span class="gcode-msg">正在等待 Klipper 执行完成...</span>
      </div>
    </div>

    <button
      v-if="!followScroll && filteredDisplayLines.length > 0"
      type="button"
      class="scroll-bottom-pill"
      @click="followScroll = true; scrollToBottom(true)"
    >
      回到底部 ↓
    </button>

    <div class="gcode-input-wrap">
      <div v-if="autocompleteCandidates.length > 0" class="autocomplete-menu" role="listbox">
        <button
          v-for="(cand, idx) in autocompleteCandidates"
          :key="cand.key"
          type="button"
          class="autocomplete-item"
          :class="{ active: idx === autocompleteIndex }"
          @mousedown.prevent="applyAutocomplete(cand)"
        >
          <span class="ac-name mono">{{ cand.label }}</span>
          <span class="ac-tag" :class="cand.source">
            {{ cand.source === 'preset' ? '常用' : cand.source === 'macro' ? '宏' : cand.source === 'firmware' ? '固件' : '标准' }}
          </span>
          <span class="ac-desc truncate">{{ cand.description }}</span>
        </button>
      </div>

      <div class="gcode-input-bar">
        <span class="gcode-prompt mono">G&gt;</span>
        <textarea
          ref="inputRef"
          v-model="commandInput"
          rows="1"
          class="gcode-input mono"
          placeholder="输入 G-code，Enter 发送"
          title="Enter 发送，Shift+Enter 换行，Tab 补全"
          autocomplete="off"
          spellcheck="false"
          @input="handleInput"
          @keydown="handleInputKeydown"
        />
        <button
          type="button"
          class="gcode-send-btn"
          :disabled="executing || !commandInput.trim()"
          @click="requestSendScript()"
        >
          {{ executing ? '发送中' : '发送' }}
        </button>
      </div>
    </div>

    <NModal v-model:show="showCatalogModal" preset="card" title="打印机指令与宏列表" style="width: 640px; max-width: 94vw">
      <div class="catalog-toolbar">
        <NInput v-model:value="catalogQuery" placeholder="搜索指令名、宏名或说明..." clearable size="small" />
        <div class="catalog-tabs">
          <button type="button" class="cat-tab" :class="{ active: catalogFilter === 'all' }" @click="catalogFilter = 'all'">
            全部
          </button>
          <button type="button" class="cat-tab" :class="{ active: catalogFilter === 'macro' }" @click="catalogFilter = 'macro'">
            自定义宏 ({{ consoleState?.macros?.length ?? 0 }})
          </button>
          <button type="button" class="cat-tab" :class="{ active: catalogFilter === 'firmware' }" @click="catalogFilter = 'firmware'">
            固件指令
          </button>
          <button type="button" class="cat-tab" :class="{ active: catalogFilter === 'standard' }" @click="catalogFilter = 'standard'">
            标准 G/M 码
          </button>
        </div>
      </div>

      <div class="catalog-list">
        <div v-if="filteredCatalog.length === 0" class="catalog-empty">未找到匹配的指令</div>
        <div v-for="item in filteredCatalog" :key="`${item.source}-${item.name}`" class="catalog-row">
          <div class="catalog-row-main">
            <div class="catalog-row-head">
              <span class="mono catalog-cmd">{{ item.syntax || item.name }}</span>
              <span class="ac-tag" :class="item.source">
                {{ item.source === 'macro' ? '宏' : item.source === 'firmware' ? '固件' : '标准' }}
              </span>
            </div>
            <div class="catalog-desc">{{ item.description }}</div>
          </div>
          <div class="catalog-row-actions">
            <button
              type="button"
              class="gcode-icon-btn"
              @click="fillInput(item.name); showCatalogModal = false"
            >
              填入
            </button>
            <button
              type="button"
              class="gcode-icon-btn"
              @click="showCatalogModal = false; requestSendScript(item.name)"
            >
              执行
            </button>
          </div>
        </div>
      </div>
    </NModal>

    <NModal
      v-model:show="showPresetModal"
      preset="card"
      :title="editingPresetId ? '编辑常用指令' : '收藏常用指令'"
      style="width: 460px; max-width: 92vw"
    >
      <div class="preset-form">
        <label class="pf-field">
          <span>名称</span>
          <NInput v-model:value="presetFormName" placeholder="例如：PLA 预热 / 查看位置" maxlength="64" />
        </label>
        <label class="pf-field">
          <span>G-code 脚本（支持多行）</span>
          <NInput
            v-model:value="presetFormScript"
            type="textarea"
            :autosize="{ minRows: 3, maxRows: 8 }"
            placeholder="例如：&#10;M104 S200&#10;M140 S60"
          />
        </label>
        <label class="pf-field">
          <span>备注说明（可选）</span>
          <NInput v-model:value="presetFormDescription" placeholder="简短描述用途" maxlength="240" />
        </label>
        <div class="pf-field">
          <span>生效范围</span>
          <NRadioGroup v-model:value="presetFormScope" size="small">
            <NRadioButton value="device">仅当前设备</NRadioButton>
            <NRadioButton value="global">全局共用</NRadioButton>
          </NRadioGroup>
        </div>
      </div>
      <template #footer>
        <div class="modal-footer-row">
          <button
            v-if="editingPresetId"
            type="button"
            class="gcode-estop-btn"
            :disabled="savingPreset"
            @click="deleteEditingPreset"
          >
            删除
          </button>
          <div style="flex: 1" />
          <button type="button" class="gcode-icon-btn" @click="showPresetModal = false">取消</button>
          <button type="button" class="gcode-send-btn" :disabled="savingPreset" @click="savePresetModal">
            {{ savingPreset ? '保存中...' : '保存' }}
          </button>
        </div>
      </template>
    </NModal>

    <NModal v-model:show="showPrintingRiskModal" preset="card" title="打印中高危指令确认" style="width: 440px; max-width: 92vw">
      <div class="risk-modal-body">
        <p>
          当前设备正在打印中，继续发送以下指令可能导致撞机、温度突变或打印中断：
        </p>
        <div class="risk-tags mono">{{ pendingRiskCommands.join(', ') }}</div>
        <pre class="risk-script mono">{{ pendingRiskScript }}</pre>
      </div>
      <template #footer>
        <div class="modal-footer-row">
          <div style="flex: 1" />
          <button type="button" class="gcode-icon-btn" @click="showPrintingRiskModal = false">取消</button>
          <button type="button" class="gcode-estop-btn" @click="confirmRiskSend">确认继续发送</button>
        </div>
      </template>
    </NModal>

    <NModal v-model:show="showEmergencyModal" preset="card" title="确认触发紧急停机 (M112)" style="width: 420px; max-width: 92vw">
      <div class="risk-modal-body">
        <p>急停将立即切断电机与加热器并使 Klipper 进入 Shutdown 状态，当前打印任务会立即中止且无法恢复。</p>
      </div>
      <template #footer>
        <div class="modal-footer-row">
          <div style="flex: 1" />
          <button type="button" class="gcode-icon-btn" @click="showEmergencyModal = false">取消</button>
          <button type="button" class="gcode-estop-btn" :disabled="emergencyStopping" @click="handleEmergencyStopConfirm">
            {{ emergencyStopping ? '执行中...' : '确认急停 (M112)' }}
          </button>
        </div>
      </template>
    </NModal>

    <NModal
      v-model:show="showMacroParamModal"
      preset="card"
      :title="`执行宏: ${activeMacroSpec?.name || ''}`"
      style="width: 460px; max-width: 92vw"
    >
      <div v-if="activeMacroSpec" class="macro-param-form">
        <div v-if="activeMacroSpec.description" class="macro-param-desc">{{ activeMacroSpec.description }}</div>
        <div class="macro-param-list">
          <label v-for="param in activeMacroSpec.params || []" :key="param.name" class="pf-field">
            <span class="mono">{{ param.name }}</span>
            <NInput
              v-model:value="macroParamValues[param.name]"
              size="small"
              :placeholder="param.default_value ? `默认: ${param.default_value}` : '留空则使用宏默认值'"
              clearable
            />
          </label>
        </div>
        <div class="macro-preview-box">
          <span class="macro-preview-label">将发送的指令</span>
          <pre class="risk-script mono">{{ macroPreviewCommand }}</pre>
        </div>
      </div>
      <template #footer>
        <div class="modal-footer-row">
          <button type="button" class="gcode-icon-btn" @click="fillActiveMacroCommand">填入输入框</button>
          <div style="flex: 1" />
          <button type="button" class="gcode-icon-btn" @click="showMacroParamModal = false">取消</button>
          <button type="button" class="gcode-send-btn" :disabled="executing" @click="executeActiveMacroCommand">
            立即执行
          </button>
        </div>
      </template>
    </NModal>

    <NModal v-model:show="showFilterModal" preset="card" title="控制台输出刷屏过滤" style="width: 540px; max-width: 94vw">
      <div class="filter-modal-body">
        <div class="filter-top-bar">
          <div class="filter-master-toggle">
            <NSwitch v-model:value="filterConfig.enabled" size="small" />
            <span>启用输出过滤（当前已隐藏 {{ hiddenLineCount }} 条，错误行始终保留）</span>
          </div>
          <button type="button" class="gcode-icon-btn" @click="resetFilterRules">恢复默认</button>
        </div>

        <div class="filter-rule-list">
          <div v-for="rule in filterConfig.rules" :key="rule.id" class="filter-rule-row">
            <NCheckbox v-model:checked="rule.enabled" size="small" />
            <div class="filter-rule-main">
              <div class="filter-rule-head">
                <span class="filter-rule-name">{{ rule.name }}</span>
                <span class="ac-tag" :class="rule.builtin ? 'firmware' : 'preset'">
                  {{ rule.type === 'regex' ? '正则' : rule.type === 'starts_with' ? '前缀' : '包含' }}
                </span>
              </div>
              <div class="filter-rule-pattern mono truncate" :title="rule.pattern">{{ rule.pattern }}</div>
            </div>
            <button
              v-if="!rule.builtin"
              type="button"
              class="gcode-icon-btn"
              title="删除此规则"
              @click="deleteCustomFilterRule(rule.id)"
            >
              删除
            </button>
          </div>
        </div>

        <div class="filter-add-box">
          <div class="filter-add-title">添加自定义过滤规则</div>
          <div class="filter-add-grid">
            <NInput v-model:value="newFilterName" size="small" placeholder="规则名称（可选）" />
            <NSelect v-model:value="newFilterType" size="small" :options="FILTER_TYPE_OPTIONS" />
          </div>
          <div class="filter-add-row">
            <NInput
              v-model:value="newFilterPattern"
              size="small"
              placeholder="匹配关键词、前缀或正则表达式..."
              @keydown.enter.prevent="addCustomFilterRule"
            />
            <button type="button" class="gcode-send-btn" @click="addCustomFilterRule">添加</button>
          </div>
          <div v-if="newFilterError" class="filter-add-error">{{ newFilterError }}</div>
        </div>
      </div>
    </NModal>
  </aside>
</template>

<style scoped>
.gcode-panel {
  position: relative;
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
  min-width: 0;
  border: 1px solid var(--pc-border);
  border-radius: 10px;
  background: var(--pc-surface);
  overflow: hidden;
}

.gcode-head {
  flex-wrap: wrap;
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 7px 10px;
  border-bottom: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
}

.gcode-head-left {
  container-type: inline-size;
  flex: 1 1 235px;
  display: flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
}

.gcode-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  flex-shrink: 0;
  background: var(--pc-muted);
}
.gcode-dot.ready {
  background: var(--pc-green);
}
.gcode-dot.connecting {
  background: var(--pc-amber);
}
.gcode-dot.error {
  background: var(--pc-red);
}

.pane-tabs {
  display: inline-flex;
  align-items: center;
  padding: 2px;
  border-radius: 6px;
  border: 1px solid var(--pc-border);
  background: var(--pc-bg);
  gap: 2px;
  flex-shrink: 0;
}
.pane-tab {
  height: 20px;
  padding: 0 8px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: var(--pc-muted);
  font-size: var(--pc-fs-meta);
  font-weight: 600;
  cursor: pointer;
}
.pane-tab.active {
  background: var(--pc-surface);
  color: var(--pc-text);
}

@container (max-width: 287px) {
  .gcode-host {
    display: none;
  }
}

.gcode-host {
  font-size: var(--pc-fs-meta);
  color: var(--pc-muted);
}

.klippy-pill {
  flex-shrink: 0;
  padding: 1px 6px;
  border-radius: 999px;
  font-size: var(--pc-fs-meta);
  font-weight: 500;
  border: 1px solid var(--pc-border);
  color: var(--pc-muted);
}
.klippy-pill.ready {
  color: var(--pc-green);
  border-color: rgba(52, 211, 153, 0.35);
  background: rgba(52, 211, 153, 0.1);
}
.klippy-pill.connecting {
  color: var(--pc-amber);
  border-color: rgba(245, 158, 11, 0.35);
}
.klippy-pill.error {
  color: var(--pc-red);
  border-color: rgba(248, 113, 113, 0.35);
  background: rgba(248, 113, 113, 0.12);
}

.gcode-head-actions {
  margin-left: auto;
  display: flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

.gcode-icon-btn {
  height: 22px;
  padding: 0 7px;
  border-radius: 5px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  color: var(--pc-muted);
  font-size: var(--pc-fs-meta);
  cursor: pointer;
}
.gcode-icon-btn:hover {
  color: var(--pc-text);
  border-color: var(--pc-border-strong);
  background: var(--pc-hover);
}

.gcode-estop-btn {
  height: 22px;
  padding: 0 8px;
  border-radius: 5px;
  border: 1px solid rgba(248, 113, 113, 0.5);
  background: rgba(248, 113, 113, 0.18);
  color: var(--pc-red);
  font-size: var(--pc-fs-meta);
  font-weight: 600;
  cursor: pointer;
}
.gcode-estop-btn:hover:not(:disabled) {
  background: rgba(248, 113, 113, 0.28);
}
.gcode-estop-btn:disabled {
  opacity: 0.5;
  cursor: not-allowed;
}

.gcode-banner {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 5px 10px;
  font-size: 12px;
  border-bottom: 1px solid var(--pc-border);
}
.gcode-banner.warn {
  background: rgba(245, 158, 11, 0.12);
  color: var(--pc-amber);
}
.gcode-banner.info {
  background: rgba(56, 189, 248, 0.1);
  color: #38bdf8;
}
.gcode-banner.err {
  background: rgba(248, 113, 113, 0.12);
  color: var(--pc-red);
}
.gcode-retry-btn {
  flex-shrink: 0;
  height: 20px;
  padding: 0 7px;
  border-radius: 4px;
  border: 1px solid currentColor;
  background: transparent;
  color: inherit;
  font-size: var(--pc-fs-meta);
  cursor: pointer;
}

:is(.gcode-presets-bar, .gcode-output, .gcode-input, .autocomplete-menu) {
  scrollbar-width: thin;
  scrollbar-color: rgba(132, 144, 163, 0.5) transparent;
}

.gcode-presets-bar {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 6px 10px;
  border-bottom: 1px solid var(--pc-border);
  flex-wrap: wrap;
  max-height: 91px;
  overflow: hidden auto;
}

.preset-chip {
  max-width: 100%;
  flex-shrink: 0;
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 22px;
  padding: 0 8px;
  border-radius: 999px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  color: var(--pc-muted);
  font-size: var(--pc-fs-meta);
  cursor: pointer;
}
.preset-chip:hover {
  color: var(--pc-text);
  border-color: var(--pc-border-strong);
  background: var(--pc-hover);
}
.preset-chip.saved {
  color: var(--pc-text);
  border-color: rgba(59, 130, 246, 0.35);
  background: rgba(59, 130, 246, 0.1);
}
.preset-chip.utility {
  border-style: dashed;
}
.preset-star {
  color: var(--pc-amber);
  font-size: var(--pc-fs-meta);
}
.preset-edit-hit {
  margin-left: 2px;
  opacity: 0.65;
  font-size: var(--pc-fs-meta);
}
.preset-edit-hit:hover {
  opacity: 1;
}

.gcode-output {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 10px 12px;
  background: #090b10;
  color: #e4e7ec;
  font-size: 12px;
  line-height: 1.5;
}
.gcode-empty {
  color: #8e94a0;
  font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, 'PingFang SC', 'Microsoft YaHei', sans-serif;
  font-size: 12px;
  line-height: 1.6;
}
.gcode-empty-sub {
  margin-top: 4px;
  font-size: var(--pc-fs-meta);
  opacity: 0.85;
}

.gcode-row {
  display: flex;
  align-items: baseline;
  gap: 6px;
  padding: 2px 0;
  word-break: break-word;
}
.gcode-row.command {
  color: #f4f4f5;
  font-weight: 600;
  margin-top: 4px;
}
.gcode-row.response {
  color: #b7becb;
  white-space: pre-wrap;
}
.gcode-row.error {
  color: #fca5a5;
  white-space: pre-wrap;
}
.gcode-row.meta {
  color: #fbbf24;
  font-size: var(--pc-fs-meta);
}
.gcode-time {
  color: #6b7280;
  font-size: var(--pc-fs-meta);
  flex-shrink: 0;
}
.gcode-sign {
  color: #34d399;
  flex-shrink: 0;
}
.gcode-msg {
  overflow-wrap: anywhere;
  flex: 1;
  min-width: 0;
}
.row-fav-btn {
  opacity: 0;
  border: none;
  background: transparent;
  color: var(--pc-amber);
  cursor: pointer;
  font-size: 12px;
  padding: 0 3px;
}
.gcode-row:hover .row-fav-btn {
  opacity: 0.85;
}
.row-fav-btn:hover {
  opacity: 1 !important;
}

.scroll-bottom-pill {
  position: absolute;
  right: 14px;
  bottom: 54px;
  height: 24px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid rgba(255, 255, 255, 0.2);
  background: rgba(19, 22, 28, 0.92);
  color: #f4f4f5;
  font-size: var(--pc-fs-meta);
  cursor: pointer;
}

.gcode-input-wrap {
  position: relative;
  flex-shrink: 0;
}

.autocomplete-menu {
  position: absolute;
  left: 8px;
  right: 8px;
  bottom: calc(100% + 4px);
  z-index: 10;
  max-height: 220px;
  overflow-y: auto;
  border: 1px solid var(--pc-border-strong);
  border-radius: 8px;
  background: var(--pc-surface);
  box-shadow: 0 8px 24px rgba(0, 0, 0, 0.28);
  padding: 4px;
}
.autocomplete-item {
  width: 100%;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 5px 8px;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--pc-text);
  font-size: 12px;
  text-align: left;
  cursor: pointer;
}
.autocomplete-item.active,
.autocomplete-item:hover {
  background: var(--pc-hover);
}
.ac-name {
  font-weight: 600;
  flex-shrink: 0;
}
.ac-tag {
  flex-shrink: 0;
  padding: 1px 5px;
  border-radius: 4px;
  font-size: var(--pc-fs-meta);
  font-weight: 600;
  background: var(--pc-surface-alt);
  color: var(--pc-muted);
}
.ac-tag.preset {
  color: var(--pc-amber);
  background: rgba(245, 158, 11, 0.14);
}
.ac-tag.macro {
  color: var(--pc-green);
  background: rgba(52, 211, 153, 0.14);
}
.ac-tag.firmware {
  color: #38bdf8;
  background: rgba(56, 189, 248, 0.14);
}
.ac-desc {
  flex: 1;
  color: var(--pc-muted);
  font-size: var(--pc-fs-meta);
}

.gcode-input-bar {
  display: flex;
  align-items: flex-end;
  gap: 6px;
  padding: 8px 10px;
  border-top: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
}
.gcode-prompt {
  line-height: 28px;
  font-size: var(--pc-fs-meta);
  color: var(--pc-green);
  flex-shrink: 0;
}
.gcode-input {
  flex: 1;
  min-width: 0;
  min-height: 29px;
  max-height: 96px;
  resize: none;
  padding: 5px 8px;
  border-radius: 6px;
  border: 1px solid var(--pc-border);
  background: var(--pc-bg);
  color: var(--pc-text);
  font-size: 12px;
  line-height: 1.4;
  outline: none;
}
.gcode-input:focus {
  border-color: var(--pc-border-strong);
}

.gcode-send-btn {
  flex-shrink: 0;
  height: 28px;
  padding: 0 12px;
  border-radius: 6px;
  border: none;
  background: var(--pc-accent);
  color: var(--pc-accent-fg);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
}
.gcode-send-btn:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}

.truncate {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.catalog-toolbar {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-bottom: 10px;
}
.catalog-tabs {
  display: flex;
  gap: 6px;
  flex-wrap: wrap;
}
.cat-tab {
  height: 24px;
  padding: 0 10px;
  border-radius: 999px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  color: var(--pc-muted);
  font-size: 12px;
  cursor: pointer;
}
.cat-tab.active {
  color: var(--pc-text);
  border-color: var(--pc-border-strong);
  background: var(--pc-hover);
}
.catalog-list {
  max-height: 360px;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.catalog-empty {
  text-align: center;
  color: var(--pc-muted);
  padding: 24px 0;
}
.catalog-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 8px 10px;
  border: 1px solid var(--pc-border);
  border-radius: 8px;
  background: var(--pc-surface-alt);
}
.catalog-row-main {
  min-width: 0;
  flex: 1;
}
.catalog-row-head {
  display: flex;
  align-items: center;
  gap: 6px;
}
.catalog-cmd {
  font-size: 12px;
  font-weight: 600;
}
.catalog-desc {
  margin-top: 2px;
  font-size: 12px;
  color: var(--pc-muted);
}
.catalog-row-actions {
  display: flex;
  gap: 4px;
  flex-shrink: 0;
}

.preset-form {
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.pf-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 12px;
  color: var(--pc-text-secondary);
}
.modal-footer-row {
  display: flex;
  align-items: center;
  gap: 8px;
}

.risk-modal-body {
  font-size: 13px;
  color: var(--pc-text-secondary);
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.risk-modal-body p {
  margin: 0;
}
.risk-tags {
  color: var(--pc-amber);
  font-weight: 600;
}
.risk-script {
  margin: 0;
  padding: 8px 10px;
  border-radius: 6px;
  border: 1px solid var(--pc-border);
  background: var(--pc-bg);
  color: var(--pc-text);
  font-size: 12px;
  max-height: 160px;
  overflow-y: auto;
}

.gcode-icon-btn.active,
.preset-chip.utility.active {
  border-color: var(--pc-accent);
  color: var(--pc-accent);
  background: color-mix(in srgb, var(--pc-accent) 12%, transparent);
}

.gcode-macro-drawer {
  flex-shrink: 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 10px;
  border-bottom: 1px solid var(--pc-border);
  background: var(--pc-surface-alt);
  max-height: 190px;
  overflow: hidden;
}

.macro-drawer-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.macro-search-input {
  flex: 1;
  min-width: 0;
  height: 24px;
  padding: 0 8px;
  border-radius: 6px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  color: var(--pc-text);
  font-size: 12px;
  outline: none;
}
.macro-search-input:focus {
  border-color: var(--pc-accent);
}

.macro-internal-toggle {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 11px;
  color: var(--pc-muted);
  white-space: nowrap;
  cursor: pointer;
}

.macro-drawer-empty {
  font-size: 11px;
  color: var(--pc-muted);
  text-align: center;
  padding: 8px 0;
}

.macro-grid {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
  overflow-y: auto;
  padding-right: 2px;
}

.macro-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  max-width: 100%;
  height: 24px;
  padding: 0 8px;
  border-radius: 6px;
  border: 1px solid var(--pc-border);
  background: var(--pc-surface);
  color: var(--pc-text);
  font-size: 11px;
  cursor: pointer;
  transition: border-color 0.15s, color 0.15s;
}
.macro-btn:hover {
  border-color: var(--pc-accent);
  color: var(--pc-accent);
}
.macro-btn.internal {
  opacity: 0.72;
  border-style: dashed;
}

.macro-btn-name {
  max-width: 180px;
}

.macro-param-badge {
  font-size: 10px;
  padding: 0 4px;
  border-radius: 4px;
  background: color-mix(in srgb, var(--pc-accent) 14%, transparent);
  color: var(--pc-accent);
  flex-shrink: 0;
}

.gcode-inline-link {
  border: none;
  background: transparent;
  color: var(--pc-accent);
  font-size: inherit;
  cursor: pointer;
  padding: 0 2px;
  text-decoration: underline;
}

.macro-param-form {
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.macro-param-desc {
  font-size: 12px;
  color: var(--pc-muted);
}
.macro-param-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  max-height: 260px;
  overflow-y: auto;
}
.macro-preview-box {
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.macro-preview-label {
  font-size: 11px;
  color: var(--pc-muted);
}

.filter-modal-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.filter-top-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12px;
}
.filter-master-toggle {
  display: flex;
  align-items: center;
  gap: 8px;
  color: var(--pc-text);
}
.filter-rule-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  max-height: 220px;
  overflow-y: auto;
}
.filter-rule-row {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 6px 8px;
  border: 1px solid var(--pc-border);
  border-radius: 6px;
  background: var(--pc-surface-alt);
}
.filter-rule-main {
  flex: 1;
  min-width: 0;
}
.filter-rule-head {
  display: flex;
  align-items: center;
  gap: 6px;
}
.filter-rule-name {
  font-size: 12px;
  font-weight: 500;
  color: var(--pc-text);
}
.filter-rule-pattern {
  font-size: 11px;
  color: var(--pc-muted);
  margin-top: 2px;
}
.filter-add-box {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding-top: 8px;
  border-top: 1px solid var(--pc-border);
}
.filter-add-title {
  font-size: 12px;
  font-weight: 600;
  color: var(--pc-text);
}
.filter-add-grid {
  display: grid;
  grid-template-columns: 1fr 110px;
  gap: 6px;
}
.filter-add-row {
  display: flex;
  gap: 6px;
}
.filter-add-error {
  font-size: 11px;
  color: var(--pc-red);
}
</style>
