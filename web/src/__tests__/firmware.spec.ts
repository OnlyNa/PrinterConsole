import { createPinia, setActivePinia } from 'pinia'
import { createApp, h, nextTick } from 'vue'
import { NMessageProvider } from 'naive-ui'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { defaults, firmware } from '../api/firmware'
import FirmwareModal from '../components/FirmwareModal.vue'
import { useConsoleStore } from '../stores/console'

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
    const pinia = createPinia()
    setActivePinia(pinia)
    const app = createApp({ render: () => h(NMessageProvider, null, { default: () => h(FirmwareModal, { mode: 'new', ids: ['1', '2'] }) }) })
    app.use(pinia)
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

  it('tracks active firmware progress globally and notifies on completion', () => {
    setActivePinia(createPinia())
    const store = useConsoleStore()
    store.upsertFirmwareTask({
      id: 'task-1',
      created: '2026-12-25T11:25:07Z',
      concurrency: 0,
      allow_reinstall: true,
      allow_downgrade: true,
      auto_reboot: true,
      package: { id: 'p1', name: 'fs3.fibrepack', version: '3.1.8.1224', build: '383', sha256: 'abc', size: 100, min_hw: 2.1, models: ['FS3 PRO'] },
      rows: [
        {
          job: 'job-1',
          device_id: 'dev-197',
          name: '197',
          host: '192.168.110.197',
          action: '升级',
          state: 'verify',
          progress: 36,
          speed: 0,
          message: '正在验证组件与安装密码',
          logs: [],
          current: '3.1.7.1224',
          model: 'FibreSeeker 3 PRO',
          hw: 2.2,
        },
      ],
    })

    expect(store.activeFirmwareDeviceMap['dev-197']?.row.progress).toBe(36)
    expect(store.firmwareSummary?.tone).toBe('running')
    expect(store.firmwareSummary?.label).toContain('36%')

    store.applyFirmwareProgress('task-1', {
      ...store.firmwareTasks[0].rows[0],
      state: 'done',
      progress: 100,
      message: '重启及版本验证通过',
    })
    expect(store.activeFirmwareDeviceMap['dev-197']).toBeUndefined()
    expect(store.firmwareSummary?.tone).toBe('success')
    expect(store.firmwareSummary?.label).toBe('固件升级已完成')

    store.openFirmwareHistory('task-1')
    expect(store.firmwareModalState).toEqual({ mode: 'history', ids: [], taskId: 'task-1' })
    expect(store.firmwareNotice).toBeNull()
  })

  it('renders Master-Detail device list and live log inspector in history mode', async () => {
    const task = {
      id: 'task-hist',
      created: '2026-12-25T11:51:20Z',
      concurrency: 0,
      allow_reinstall: true,
      allow_downgrade: true,
      auto_reboot: true,
      package: {
        id: 'p1',
        name: 'fibreseek-sk3-3.1.8.1224.383.fibrepack',
        version: '3.1.8.1224',
        build: '383',
        sha256: '84a8f2346566bdcbd0471176cc6eec081dced8621df885834df3dedd37d16570',
        size: 126437054,
        min_hw: 2.1,
        models: ['FS3', 'FS3 PRO'],
      },
      rows: [
        {
          job: 'j-197',
          device_id: 'dev-197',
          name: '197',
          host: '192.168.110.197',
          action: '重刷',
          state: 'install',
          progress: 50,
          speed: 0,
          message: '更新软件组件',
          logs: ['11:51:22  正在上传', '11:51:38  安装器已启动'],
          current: '3.1.8.1224',
          model: 'FibreSeeker 3 PRO',
          hw: 2.2,
        },
      ],
    }
    vi.spyOn(firmware, 'list').mockResolvedValue([task])
    vi.spyOn(firmware, 'get').mockResolvedValue(task)
    const pinia = createPinia()
    setActivePinia(pinia)
    const app = createApp({
      render: () => h(NMessageProvider, null, { default: () => h(FirmwareModal, { mode: 'history', ids: [], taskId: 'task-hist' }) }),
    })
    app.use(pinia)
    const root = document.createElement('div')
    document.body.appendChild(root)
    try {
      app.mount(root)
      await nextTick()
      await nextTick()
      await nextTick()
      expect(document.querySelector('.device-pane .dev-card')?.textContent).toContain('192.168.110.197')
      expect(document.querySelector('.log-pane .log-stream')?.textContent).toContain('安装器已启动')
      expect(document.querySelectorAll('.log-pane .stepper .step')).toHaveLength(4)
    } finally {
      app.unmount()
      root.remove()
    }
  })
})
