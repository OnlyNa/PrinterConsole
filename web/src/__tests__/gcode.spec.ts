import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { createApp, nextTick } from 'vue'
import { NMessageProvider } from 'naive-ui'
import { api } from '../api/client'
import DeviceGcodePanel from '../components/DeviceGcodePanel.vue'
import ControlView from '../views/ControlView.vue'
import { useConsoleStore } from '../stores/console'
import { assessPrintingRisk } from '../data/standardGcodes'
import type { DeviceView } from '../types'

vi.mock('@novnc/novnc', () => ({
  default: class extends EventTarget {
    blur() {}
    focus() {}
    disconnect() {}
  },
}))

function makeDeviceView(printState = 'standby'): DeviceView {
  return {
    device: {
      id: 'dev-gc-1',
      name: 'SK3-Lab',
      host: '192.168.1.88',
      ssh_port: 22,
      ssh_user: 'anisoprint',
      auth_type: 'key',
      ssh_key_path: '',
      has_credential: false,
      vnc_port: 5900,
      x11_display: ':0',
      xauthority_path: '/home/anisoprint/.Xauthority',
      use_noxdamage: true,
      group_name: 'Lab',
      notes: '',
      sort_order: 0,
      ai_mode: 'READ_ONLY',
      moonraker_port: 7125,
      auto_connect: true,
      created_at: new Date().toISOString(),
      updated_at: new Date().toISOString(),
    },
    status: {
      device_id: 'dev-gc-1',
      reachability: 'ONLINE',
      ssh_state: 'CONNECTED',
      vnc_state: 'VNC_READY',
      stream_state: 'IDLE',
      control_mode: 'READ_ONLY',
      summary_status: 'VNC_READY',
      active_web_streams: 0,
      has_ai_session: false,
      print_job: {
        available: true,
        state: printState,
        filename: printState === 'printing' ? 'demo.gcode' : '',
        progress: 0.3,
      },
      updated_at: new Date().toISOString(),
    },
  }
}

describe('G-code console and risk policy', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    localStorage.clear()
    sessionStorage.clear()
    vi.restoreAllMocks()
  })

  it('prompts high-risk commands ONLY while actively printing', () => {
    expect(assessPrintingRisk('G28\nM104 S200\nFIRMWARE_RESTART', false)).toEqual({
      risky: false,
      matchedCommands: [],
    })

    expect(assessPrintingRisk('M105\nSTATUS\nGET_POSITION', true)).toEqual({
      risky: false,
      matchedCommands: [],
    })

    const res = assessPrintingRisk('; comment\nM105\nG28 X\nM104 S210', true)
    expect(res.risky).toBe(true)
    expect(res.matchedCommands).toEqual(['G28', 'M104'])
  })

  it('loads console capabilities, executes directly when standby, and confirms high-risk commands while printing', async () => {
    const consoleSpy = vi.spyOn(api, 'getGcodeConsole').mockResolvedValue({
      device_id: 'dev-gc-1',
      endpoint: 'http://192.168.1.88:7125',
      reachable: true,
      klippy_state: 'ready',
      commands: [
        { name: 'STATUS', help: 'Report status', is_macro: false },
        { name: 'CUSTOM_PURGE', help: 'Purge macro', is_macro: true },
      ],
      macros: ['CUSTOM_PURGE'],
      store: [
        { message: 'STATUS', time: 1700000001, type: 'command' },
        { message: '// Klipper state: Ready', time: 1700000002, type: 'response' },
      ],
    })
    const presetsSpy = vi.spyOn(api, 'listGcodePresets').mockResolvedValue({
      presets: [
        {
          id: 'gp-1',
          device_id: 'dev-gc-1',
          name: '一键查温',
          script: 'M105',
          sort_order: 1,
          created_at: new Date().toISOString(),
          updated_at: new Date().toISOString(),
        },
      ],
    })
    const storeSpy = vi.spyOn(api, 'getGcodeStore').mockResolvedValue({ store: [] })
    const execSpy = vi.spyOn(api, 'executeGcode').mockResolvedValue({ ok: true, script: 'G28', duration_ms: 42 })

    // 1. Standby mode: G28 executes immediately without confirmation modal
    const host = document.createElement('div')
    document.body.appendChild(host)
    const pinia = createPinia()
    const view = makeDeviceView('standby')
    const app = createApp({
      components: { NMessageProvider, DeviceGcodePanel },
      setup() {
        return { view }
      },
      template: '<NMessageProvider><DeviceGcodePanel :dev-view="view" /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))

    expect(consoleSpy).toHaveBeenCalledWith('dev-gc-1')
    expect(presetsSpy).toHaveBeenCalledWith('dev-gc-1')
    expect(host.textContent).toContain('一键查温')
    expect(host.textContent).toContain('// Klipper state: Ready')

    const textarea = host.querySelector('textarea.gcode-input') as HTMLTextAreaElement
    textarea.value = 'G28'
    textarea.dispatchEvent(new Event('input'))
    await nextTick()
    const sendBtn = host.querySelector('.gcode-send-btn') as HTMLButtonElement
    sendBtn.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))

    expect(execSpy).toHaveBeenCalledWith('dev-gc-1', 'G28')
    expect(document.body.textContent).not.toContain('打印中高危指令确认')
    app.unmount()
    host.remove()

    // 2. Printing mode: M105 executes directly, but G28 requires confirmation
    execSpy.mockClear()
    const host2 = document.createElement('div')
    document.body.appendChild(host2)
    const printingView = makeDeviceView('printing')
    const app2 = createApp({
      components: { NMessageProvider, DeviceGcodePanel },
      setup() {
        return { printingView }
      },
      template: '<NMessageProvider><DeviceGcodePanel :dev-view="printingView" /></NMessageProvider>',
    })
    app2.use(createPinia())
    app2.mount(host2)
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))

    expect(host2.textContent).toContain('正在打印 demo.gcode')

    // Click saved preset M105 -> executes directly without confirmation
    const savedChip = host2.querySelector('.preset-chip.saved') as HTMLButtonElement
    savedChip.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))
    expect(execSpy).toHaveBeenCalledWith('dev-gc-1', 'M105')

    // Send G28 -> opens confirmation modal, does not send until confirmed
    const textarea2 = host2.querySelector('textarea.gcode-input') as HTMLTextAreaElement
    textarea2.value = 'G28'
    textarea2.dispatchEvent(new Event('input'))
    await nextTick()
    ;(host2.querySelector('.gcode-send-btn') as HTMLButtonElement).click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))

    expect(execSpy).toHaveBeenCalledTimes(1)
    expect(document.body.textContent).toContain('打印中高危指令确认')

    const confirmBtn = Array.from(document.body.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('确认继续发送'),
    ) as HTMLButtonElement | undefined
    expect(confirmBtn).toBeTruthy()
    confirmBtn!.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))

    expect(execSpy).toHaveBeenCalledWith('dev-gc-1', 'G28')
    expect(storeSpy).toHaveBeenCalled()

    app2.unmount()
    host2.remove()
  })

  it('toggles G-code panel inside ControlView right pane', async () => {
    vi.spyOn(api, 'getGcodeConsole').mockResolvedValue({
      device_id: 'dev-gc-1',
      endpoint: 'http://192.168.1.88:7125',
      reachable: true,
      klippy_state: 'ready',
      commands: [],
      macros: [],
      store: [],
    })
    vi.spyOn(api, 'listGcodePresets').mockResolvedValue({ presets: [] })

    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    const view = makeDeviceView('standby')
    store.devices = [view]
    store.activeControlDeviceId = view.device.id

    const host = document.createElement('div')
    document.body.appendChild(host)
    const app = createApp({
      components: { NMessageProvider, ControlView },
      template: '<NMessageProvider><ControlView /></NMessageProvider>',
    })
    app.use(pinia)
    app.mount(host)
    await nextTick()

    expect(host.querySelector('.gcode-panel')).toBeNull()
    const gcodeBtn = Array.from(host.querySelectorAll('button')).find((el) =>
      el.textContent?.includes('G-code'),
    ) as HTMLButtonElement | undefined
    expect(gcodeBtn).toBeTruthy()
    gcodeBtn!.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))

    expect(host.querySelector('.gcode-panel')).toBeTruthy()
    // Panel must NOT duplicate emergency stop or mode tabs when hosted in ControlView
    expect(host.querySelector('.gcode-panel .gcode-estop-btn')).toBeNull()
    expect(host.querySelector('.gcode-panel .pane-tabs')).toBeNull()

    const powerBtn = Array.from(host.querySelectorAll('button')).find((el) =>
      el.textContent?.includes('电源与运维'),
    )
    const estopBtn = Array.from(host.querySelectorAll('button')).find((el) =>
      el.textContent?.includes('急停'),
    )
    expect(powerBtn).toBeTruthy()
    expect(estopBtn).toBeTruthy()

    app.unmount()
    host.remove()
  })

  it('filters spam lines by default and executes parameterized macros via macro panel', async () => {
    vi.spyOn(api, 'getGcodeConsole').mockResolvedValue({
      device_id: 'dev-gc-1',
      endpoint: 'http://192.168.1.88:7125',
      reachable: true,
      klippy_state: 'ready',
      commands: [],
      macros: ['START_PRINT', '_INTERNAL_INIT'],
      macro_details: [
        {
          name: 'START_PRINT',
          description: 'Start job',
          internal: false,
          params: [
            { name: 'BED', default_value: '60' },
            { name: 'HOTEND', default_value: '210' },
          ],
        },
        {
          name: '_INTERNAL_INIT',
          internal: true,
          params: [],
        },
      ],
      store: [
        { message: 'ok T:210.0 /210.0 B:60.0 /60.0', time: 1700000001, type: 'response' },
        { message: '// Klipper state: Ready', time: 1700000002, type: 'response' },
      ],
    })
    vi.spyOn(api, 'listGcodePresets').mockResolvedValue({ presets: [] })
    vi.spyOn(api, 'getGcodeStore').mockResolvedValue({ store: [] })
    const execSpy = vi.spyOn(api, 'executeGcode').mockResolvedValue({
      ok: true,
      script: 'START_PRINT BED=60 HOTEND=210',
      duration_ms: 20,
    })

    const host = document.createElement('div')
    document.body.appendChild(host)
    const app = createApp({
      components: { NMessageProvider, DeviceGcodePanel },
      setup() {
        return { devView: makeDeviceView('standby') }
      },
      template: '<NMessageProvider><DeviceGcodePanel :dev-view="devView" /></NMessageProvider>',
    })
    app.mount(host)
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))

    // Temperature spam line should be filtered out by default, leaving 1 visible row.
    const rows = host.querySelectorAll('.gcode-row')
    expect(rows.length).toBe(1)
    expect(rows[0].textContent).toContain('Klipper state: Ready')

    // Filter button shows hidden count badge.
    const filterBtn = Array.from(host.querySelectorAll('button')).find((el) =>
      el.textContent?.includes('过滤 (-1)'),
    )
    expect(filterBtn).toBeTruthy()

    // Expand merged macro & command drawer and verify internal macro is hidden by default.
    const macroToggle = Array.from(host.querySelectorAll('button')).find((el) =>
      el.textContent?.includes('宏与指令 (1)'),
    ) as HTMLButtonElement | undefined
    expect(macroToggle).toBeTruthy()
    macroToggle!.click()
    await nextTick()

    const macroBtns = Array.from(host.querySelectorAll('.macro-btn'))
    expect(macroBtns.length).toBe(1)
    expect(macroBtns[0].textContent).toContain('START_PRINT')

    // Click parameterized macro opens parameter modal; confirm executes built command.
    ;(macroBtns[0] as HTMLButtonElement).click()
    await nextTick()

    const execBtn = Array.from(document.querySelectorAll('button')).find(
      (el) => el.textContent?.trim() === '立即执行',
    ) as HTMLButtonElement | undefined
    expect(execBtn).toBeTruthy()
    execBtn!.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))

    expect(execSpy).toHaveBeenCalledWith('dev-gc-1', 'START_PRINT BED=60 HOTEND=210')

    app.unmount()
    host.remove()
  })
})
