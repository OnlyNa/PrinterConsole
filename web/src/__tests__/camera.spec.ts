import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { NMessageProvider } from 'naive-ui'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../api/client'
import DeviceCameraPanel from '../components/DeviceCameraPanel.vue'
import ControlView from '../views/ControlView.vue'
import { useConsoleStore } from '../stores/console'
import type { DeviceView } from '../types'

vi.mock('../components/VncScreen.vue', () => ({
  default: {
    name: 'VncScreen',
    template: '<div class="vnc-mock" />',
    methods: {
      connectNow: vi.fn(),
      stopRetry: vi.fn(),
    },
  },
}))

function makeDeviceView(): DeviceView {
  return {
    device: {
      id: 'dev-cam-1',
      name: 'Printer-Cam',
      host: '192.168.1.99',
      ssh_port: 22,
      ssh_user: 'anisoprint',
      auth_type: 'key',
      ssh_key_path: '',
      has_credential: false,
      vnc_port: 5900,
      x11_display: ':0',
      xauthority_path: '/home/anisoprint/.Xauthority',
      use_noxdamage: false,
      group_name: '默认分组',
      notes: '',
      sort_order: 0,
      ai_mode: 'READ_ONLY',
      moonraker_port: 7125,
      auto_connect: false,
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    },
    status: {
      device_id: 'dev-cam-1',
      ssh_state: 'CONNECTED',
      vnc_state: 'CONNECTED',
      stream_state: 'STREAMING',
      reachability: 'ONLINE',
      control_mode: 'READ_ONLY',
      summary_status: 'ONLINE',
      active_web_streams: 0,
      has_ai_session: false,
      updated_at: '2026-01-01T00:00:00Z',
    },
  }
}

describe('DeviceCameraPanel & ControlView camera integration', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
    sessionStorage.clear()
  })

  it('loads cameras and applies flip/rotation transform', async () => {
    vi.spyOn(api, 'getDeviceCameras').mockResolvedValue({
      device_id: 'dev-cam-1',
      endpoint: 'http://192.168.1.99:7125',
      reachable: true,
      cameras: [
        {
          id: 'cam-1',
          name: '机内摄像头',
          location: 'printer',
          service: 'mjpegstreamer',
          enabled: true,
          target_fps: 15,
          flip_horizontal: true,
          flip_vertical: false,
          rotation: 180,
          has_stream: true,
          has_snapshot: true,
          stream_url: '/api/v1/devices/dev-cam-1/camera/stream?cam=cam-1',
          snapshot_url: '/api/v1/devices/dev-cam-1/camera/snapshot?cam=cam-1',
          source_url: '/webcam/?action=stream',
        },
      ],
    })

    const host = document.createElement('div')
    document.body.appendChild(host)
    const app = createApp({
      components: { NMessageProvider, DeviceCameraPanel },
      template: '<NMessageProvider><DeviceCameraPanel :dev-view="view" /></NMessageProvider>',
      data() {
        return { view: makeDeviceView() }
      },
    })
    app.mount(host)
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))

    const img = host.querySelector('.camera-img') as HTMLImageElement | null
    expect(img).toBeTruthy()
    expect(img!.getAttribute('src')).toContain('/api/v1/devices/dev-cam-1/camera/stream?cam=cam-1')
    expect(img!.style.transform).toContain('scaleX(-1)')
    expect(img!.style.transform).toContain('rotate(180deg)')

    app.unmount()
    host.remove()
  })

  it('toggles camera panel inside ControlView right pane', async () => {
    vi.spyOn(api, 'getDeviceCameras').mockResolvedValue({
      device_id: 'dev-cam-1',
      endpoint: 'http://192.168.1.99:7125',
      reachable: true,
      cameras: [],
    })

    const pinia = createPinia()
    const store = useConsoleStore(pinia)
    const view = makeDeviceView()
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

    expect(host.querySelector('.camera-panel')).toBeNull()
    const camBtn = Array.from(host.querySelectorAll('.dock-item')).find((el) =>
      el.textContent?.includes('摄像头'),
    ) as HTMLButtonElement | undefined
    expect(camBtn).toBeTruthy()
    camBtn!.click()
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))

    expect(host.querySelector('.camera-panel')).toBeTruthy()

    app.unmount()
    host.remove()
  })
})
