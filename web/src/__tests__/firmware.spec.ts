import { createApp, h, nextTick } from 'vue'
import { NMessageProvider } from 'naive-ui'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { defaults, firmware } from '../api/firmware'
import FirmwareModal from '../components/FirmwareModal.vue'

describe('firmware batches', () => {
  afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals() })
  it('defaults to all devices and submits the selected options without a concurrency cap', async () => {
    const fetch = vi.fn().mockResolvedValue({ ok: true, text: async () => '{}' })
    vi.stubGlobal('fetch', fetch)
    const options = defaults()
    expect(options).toEqual({ concurrency: 0, allow_reinstall: true, allow_downgrade: true, auto_reboot: true })
    options.concurrency = 200
    await firmware.check('pkg', ['a', 'b'], options)
    const init = fetch.mock.calls[0][1]
    expect(init.headers['X-PrinterConsole-Firmware']).toBe('1')
    expect(JSON.parse(init.body)).toEqual({ package_id: 'pkg', devices: ['a', 'b'], ...options })
    await firmware.start('once')
    expect(JSON.parse(fetch.mock.calls[1][1].body)).toEqual({ preview_id: 'once' })
  })
  it('shows selected devices and requires an installation password on first use', async () => {
    vi.spyOn(firmware, 'credential').mockResolvedValue({ saved: false, pending: false })
    const app = createApp({ render: () => h(NMessageProvider, null, { default: () => h(FirmwareModal, { mode: 'new', ids: ['1', '2'] }) }) })
    const root = document.createElement('div')
    document.body.appendChild(root)
    try {
      app.mount(root)
      await nextTick()
      await nextTick()
      expect(document.body.textContent).toContain('已选择 2 台设备')
      expect(document.body.textContent).toContain('首次升级请输入固件安装密码')
      expect(document.querySelectorAll('.firmware .n-checkbox--checked')).toHaveLength(3)
      expect(document.body.textContent).not.toContain('确认升级')
    } finally {
      app.unmount()
      root.remove()
    }
  })
})
