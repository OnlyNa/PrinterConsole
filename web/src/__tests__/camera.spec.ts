import { createApp, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { NMessageProvider } from 'naive-ui'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../api/client'
import DeviceCameraPanel from '../components/DeviceCameraPanel.vue'
import ControlView from '../views/ControlView.vue'
import { useConsoleStore } from '../stores/console'
import { MjpegFrameExtractor, parseMultipartBoundary } from '../utils/mjpegStream'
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

function makeDeviceView(id = 'dev-cam-1', name = 'Printer-Cam', host = '192.168.1.99'): DeviceView {
  return {
    device: {
      id,
      name,
      host,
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
      device_id: id,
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

function makeMjpegResponse(frameBytes: Uint8Array, keepOpen = true): Response {
  const enc = new TextEncoder()
  const header = enc.encode(
    `--frame\r\nContent-Type: image/jpeg\r\nContent-Length: ${frameBytes.length}\r\n\r\n`,
  )
  const payload = new Uint8Array(header.length + frameBytes.length + 2)
  payload.set(header, 0)
  payload.set(frameBytes, header.length)
  payload.set(enc.encode('\r\n'), header.length + frameBytes.length)

  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(payload)
      if (!keepOpen) {
        controller.close()
      }
    },
  })

  return new Response(stream, {
    status: 200,
    headers: {
      'Content-Type': 'multipart/x-mixed-replace; boundary=frame',
    },
  })
}

describe('MjpegFrameExtractor', () => {
  it('parses multipart boundary and extracts frames across split chunks', () => {
    expect(parseMultipartBoundary('multipart/x-mixed-replace; boundary="frame-1"')).toBe('frame-1')
    expect(parseMultipartBoundary('multipart/x-mixed-replace; boundary=--myboundary')).toBe('myboundary')

    const extractor = new MjpegFrameExtractor('frame')
    const enc = new TextEncoder()
    const part1 = enc.encode('--frame\r\nContent-Type: image/jpeg\r\nContent-Length: 4\r\n\r\nAB')
    const part2 = enc.encode('CD\r\n--frame\r\nContent-Type: image/jpeg\r\n\r\nEFGH\r\n--frame--')

    expect(extractor.push(part1)).toHaveLength(0)
    const frames = extractor.push(part2)
    expect(frames).toHaveLength(2)
    expect(new TextDecoder().decode(frames[0].data)).toBe('ABCD')
    expect(new TextDecoder().decode(frames[1].data)).toBe('EFGH')
  })

  it('falls back to raw JPEG SOI/EOI framing when boundary is absent', () => {
    const extractor = new MjpegFrameExtractor(null)
    const raw = new Uint8Array([0x00, 0xff, 0xd8, 0x11, 0x22, 0xff, 0xd9, 0xff, 0xd8, 0x33])
    const frames = extractor.push(raw)
    expect(frames).toHaveLength(1)
    expect(Array.from(frames[0].data)).toEqual([0xff, 0xd8, 0x11, 0x22, 0xff, 0xd9])
  })

  it('extracts multi-chunk multipart and raw JPEG frames when markers split across tiny chunks', () => {
    const enc = new TextEncoder()
    const payloadA = new Uint8Array(120 * 1024).fill(0x5a)
    const payloadB = new Uint8Array(90 * 1024).fill(0x3c)
    const headA = enc.encode('--frame\r\nContent-Type: image/jpeg\r\n\r\n')
    const headB = enc.encode('\r\n--frame\r\nContent-Type: image/jpeg\r\nContent-Length: ' + payloadB.length + '\r\n\r\n')
    const tail = enc.encode('\r\n--frame--')
    const full = new Uint8Array(headA.length + payloadA.length + headB.length + payloadB.length + tail.length)
    let off = 0
    for (const part of [headA, payloadA, headB, payloadB, tail]) {
      full.set(part, off)
      off += part.length
    }

    const extractor = new MjpegFrameExtractor('frame')
    const out: Uint8Array[] = []
    // Feed in 1021-byte prime-sized chunks to split boundaries and headers across chunk borders.
    for (let i = 0; i < full.length; i += 1021) {
      const frames = extractor.push(full.subarray(i, Math.min(full.length, i + 1021)))
      for (const f of frames) out.push(f.data)
    }
    expect(out).toHaveLength(2)
    expect(out[0].length).toBe(payloadA.length)
    expect(out[0][0]).toBe(0x5a)
    expect(out[0][out[0].length - 1]).toBe(0x5a)
    expect(out[1].length).toBe(payloadB.length)
    expect(out[1][0]).toBe(0x3c)
    expect(out[1][out[1].length - 1]).toBe(0x3c)

    // Raw JPEG split right between 0xff and 0xd9
    const rawExt = new MjpegFrameExtractor(null)
    expect(rawExt.push(new Uint8Array([0xff, 0xd8, 0xaa, 0xbb, 0xff]))).toHaveLength(0)
    const rawFrames = rawExt.push(new Uint8Array([0xd9]))
    expect(rawFrames).toHaveLength(1)
    expect(Array.from(rawFrames[0].data)).toEqual([0xff, 0xd8, 0xaa, 0xbb, 0xff, 0xd9])
  })
})

describe('DeviceCameraPanel & ControlView camera integration', () => {
  const originalFetch = globalThis.fetch
  let objectUrlSeq = 0

  beforeEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
    sessionStorage.clear()
    objectUrlSeq = 0
    vi.spyOn(URL, 'createObjectURL').mockImplementation(() => `blob:mock-frame-${++objectUrlSeq}`)
    vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
  })

  afterEach(() => {
    globalThis.fetch = originalFetch
  })

  it('loads cameras, renders MJPEG frame via abortable fetch, applies transform, and aborts on unmount', async () => {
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

    let streamSignal: AbortSignal | undefined
    globalThis.fetch = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      streamSignal = init?.signal ?? undefined
      return makeMjpegResponse(new Uint8Array([0xff, 0xd8, 0xaa, 0xff, 0xd9]), true)
    }) as typeof fetch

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
    await new Promise((r) => setTimeout(r, 30))

    const img = host.querySelector('.camera-img') as HTMLImageElement | null
    expect(img).toBeTruthy()
    expect(img!.getAttribute('src')).toBe('blob:mock-frame-1')
    expect(img!.getAttribute('data-source-url')).toContain('/api/v1/devices/dev-cam-1/camera/stream?cam=cam-1')
    expect(img!.style.transform).toContain('scaleX(-1)')
    expect(img!.style.transform).toContain('rotate(180deg)')
    expect(streamSignal?.aborted).toBe(false)

    app.unmount()
    host.remove()
    expect(streamSignal?.aborted).toBe(true)
  })

  it('aborts a hanging camera stream when switching to another device so it never blocks the new device', async () => {
    const devA = makeDeviceView('dev-bad', 'BadCam', '192.168.1.10')
    const devB = makeDeviceView('dev-good', 'GoodCam', '192.168.1.20')

    vi.spyOn(api, 'getDeviceCameras').mockImplementation(async (deviceId: string) => ({
      device_id: deviceId,
      endpoint: deviceId === 'dev-bad' ? 'http://192.168.1.10:7125' : 'http://192.168.1.20:7125',
      reachable: true,
      cameras: [
        {
          id: 'cam-1',
          name: `${deviceId}-cam`,
          service: 'mjpegstreamer',
          enabled: true,
          flip_horizontal: false,
          flip_vertical: false,
          rotation: 0,
          has_stream: true,
          has_snapshot: true,
          stream_url: `/api/v1/devices/${deviceId}/camera/stream?cam=cam-1`,
          snapshot_url: `/api/v1/devices/${deviceId}/camera/snapshot?cam=cam-1`,
        },
      ],
    }))

    let badStreamSignal: AbortSignal | undefined
    globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/dev-bad/camera/stream')) {
        badStreamSignal = init?.signal ?? undefined
        // Simulate a permanently hanging upstream camera connection until aborted.
        return new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener('abort', () => {
            const err = new Error('aborted')
            err.name = 'AbortError'
            reject(err)
          })
        })
      }
      return Promise.resolve(makeMjpegResponse(new Uint8Array([0xff, 0xd8, 0xbb, 0xff, 0xd9]), true))
    }) as typeof fetch

    const host = document.createElement('div')
    document.body.appendChild(host)
    const app = createApp({
      components: { NMessageProvider, DeviceCameraPanel },
      template: '<NMessageProvider><DeviceCameraPanel :dev-view="view" /></NMessageProvider>',
      data() {
        return { view: devA }
      },
    })
    const vm = app.mount(host) as any
    await nextTick()
    await new Promise((r) => setTimeout(r, 20))

    expect(badStreamSignal).toBeTruthy()
    expect(badStreamSignal?.aborted).toBe(false)

    // Switch to healthy device B while device A is still hanging.
    vm.view = devB
    await nextTick()
    await new Promise((r) => setTimeout(r, 30))

    // Device A's hanging stream must have been aborted immediately.
    expect(badStreamSignal?.aborted).toBe(true)
    // Device B renders its live frame cleanly.
    const img = host.querySelector('.camera-img') as HTMLImageElement | null
    expect(img).toBeTruthy()
    expect(img!.getAttribute('src')).toBe('blob:mock-frame-1')
    expect(img!.getAttribute('data-source-url')).toContain('/api/v1/devices/dev-good/camera/stream?cam=cam-1')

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
