import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createApp, defineComponent, h, nextTick, ref } from 'vue'
import H264Screen from '../components/H264Screen.vue'
import { domKeyToX11Keysym } from '../utils/x11Keysym'

describe('domKeyToX11Keysym', () => {
  it('maps ASCII, named keys, modifiers, and Unicode characters to X11 keysyms', () => {
    expect(domKeyToX11Keysym({ key: 'a', code: 'KeyA' })).toBe(0x61)
    expect(domKeyToX11Keysym({ key: 'Enter', code: 'Enter' })).toBe(0xff0d)
    expect(domKeyToX11Keysym({ key: 'Backspace', code: 'Backspace' })).toBe(0xff08)
    expect(domKeyToX11Keysym({ key: 'ArrowUp', code: 'ArrowUp' })).toBe(0xff52)
    expect(domKeyToX11Keysym({ key: 'Shift', code: 'ShiftRight' })).toBe(0xffe2)
    expect(domKeyToX11Keysym({ key: 'F5', code: 'F5' })).toBe(0xffc2)
    expect(domKeyToX11Keysym({ key: '中', code: '' })).toBe(0x01004e2d)
  })
})

describe('H264Screen WebCodecs player', () => {
  const sockets: any[] = []
  const decoders: any[] = []
  const origSecure = Object.getOwnPropertyDescriptor(window, 'isSecureContext')

  function makeBinaryPacket(isKey: boolean, tsMs: number, payload: number[]): ArrayBuffer {
    const buf = new ArrayBuffer(5 + payload.length)
    const view = new DataView(buf)
    view.setUint8(0, isKey ? 1 : 0)
    view.setUint32(1, tsMs, false)
    new Uint8Array(buf, 5).set(payload)
    return buf
  }

  beforeEach(() => {
    sockets.length = 0
    decoders.length = 0

    Object.defineProperty(window, 'isSecureContext', { value: true, configurable: true })

    class MockWebSocket {
      static OPEN = 1
      static CONNECTING = 0
      readyState = 1
      binaryType = 'blob'
      sent: string[] = []
      onmessage: ((ev: MessageEvent) => void) | null = null
      onerror: (() => void) | null = null
      onclose: (() => void) | null = null
      constructor(public url: string) {
        sockets.push(this)
      }
      send(data: string) {
        this.sent.push(data)
      }
      close() {
        this.readyState = 3
      }
    }

    class MockEncodedVideoChunk {
      type: string
      timestamp: number
      data: Uint8Array
      constructor(init: { type: string; timestamp: number; data: Uint8Array }) {
        this.type = init.type
        this.timestamp = init.timestamp
        this.data = init.data
      }
    }

    class MockVideoDecoder {
      state = 'unconfigured'
      decodeQueueSize = 0
      configs: any[] = []
      chunks: any[] = []
      closed = false
      private init: { output: (f: any) => void; error: (e: any) => void }
      constructor(init: { output: (f: any) => void; error: (e: any) => void }) {
        this.init = init
        decoders.push(this)
      }
      configure(cfg: any) {
        this.configs.push(cfg)
        this.state = 'configured'
      }
      decode(chunk: any) {
        this.chunks.push(chunk)
        const closeSpy = vi.fn()
        this.init.output({
          displayWidth: 1280,
          displayHeight: 720,
          codedWidth: 1280,
          codedHeight: 720,
          close: closeSpy,
        })
        expect(closeSpy).toHaveBeenCalledTimes(1)
      }
      close() {
        this.state = 'closed'
        this.closed = true
      }
    }

    vi.stubGlobal('WebSocket', MockWebSocket)
    vi.stubGlobal('EncodedVideoChunk', MockEncodedVideoChunk)
    vi.stubGlobal('VideoDecoder', MockVideoDecoder)
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue({
      drawImage: vi.fn(),
    } as any)
  })

  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
    if (origSecure) {
      Object.defineProperty(window, 'isSecureContext', origSecure)
    }
    document.body.innerHTML = ''
  })

  it('configures VideoDecoder on ready, drops pre-keyframe deltas, renders keyframe+delta, and enforces viewOnly input gating', async () => {
    const host = document.createElement('div')
    document.body.appendChild(host)
    const viewOnly = ref(true)
    const states: string[] = []
    const firstFrames: Array<{ w: number; h: number }> = []

    const app = createApp(
      defineComponent({
        setup() {
          return () =>
            h(H264Screen, {
              deviceId: 'dev-152',
              sessionId: 'tab-1',
              active: true,
              viewOnly: viewOnly.value,
              onState: (s: string) => states.push(s),
              onFirstFrame: (w: number, h: number) => firstFrames.push({ w, h }),
            })
        },
      }),
    )
    app.mount(host)
    await nextTick()

    expect(sockets).toHaveLength(1)
    expect(sockets[0].url).toContain('/ws/v1/h264/dev-152?')
    expect(sockets[0].binaryType).toBe('arraybuffer')

    sockets[0].onmessage({ data: JSON.stringify({ type: 'ready', codec: 'avc1.42e01f', fps: 30 }) })
    await nextTick()

    expect(states.at(-1)).toBe('connected')
    expect(decoders).toHaveLength(1)
    expect(decoders[0].configs[0]).toEqual({
      codec: 'avc1.42e01f',
      hardwareAcceleration: 'prefer-hardware',
      optimizeForLatency: true,
    })

    // Delta before first keyframe must be dropped.
    sockets[0].onmessage({ data: makeBinaryPacket(false, 10, [0x00, 0x00, 0x00, 0x01, 0x41]) })
    expect(decoders[0].chunks).toHaveLength(0)

    // Keyframe renders and emits first-frame; subsequent delta decodes too.
    sockets[0].onmessage({ data: makeBinaryPacket(true, 40, [0x00, 0x00, 0x00, 0x01, 0x65]) })
    sockets[0].onmessage({ data: makeBinaryPacket(false, 73, [0x00, 0x00, 0x00, 0x01, 0x41]) })
    expect(decoders[0].chunks).toHaveLength(2)
    expect(decoders[0].chunks[0].type).toBe('key')
    expect(decoders[0].chunks[1].type).toBe('delta')
    expect(firstFrames).toEqual([{ w: 1280, h: 720 }])

    // In viewOnly mode, pointer events must NOT be sent.
    const canvas = host.querySelector('canvas') as HTMLCanvasElement
    vi.spyOn(canvas, 'getBoundingClientRect').mockReturnValue({
      left: 0,
      top: 0,
      width: 640,
      height: 360,
      right: 640,
      bottom: 360,
      x: 0,
      y: 0,
      toJSON: () => ({}),
    })
    canvas.dispatchEvent(new PointerEvent('pointerdown', { clientX: 320, clientY: 180, buttons: 1, bubbles: true }))
    expect(sockets[0].sent).toHaveLength(0)

    // Switch to writable -> pointer click maps (320, 180) on 640x360 canvas to (640, 360) on 1280x720 screen.
    viewOnly.value = false
    await nextTick()
    canvas.dispatchEvent(new PointerEvent('pointerdown', { clientX: 320, clientY: 180, buttons: 1, bubbles: true }))
    expect(sockets[0].sent).toHaveLength(1)
    expect(JSON.parse(sockets[0].sent[0])).toEqual({ type: 'pointer', x: 640, y: 360, mask: 1 })

    app.unmount()
    host.remove()
  })

  it('emits fallback when server signals h264_unavailable', async () => {
    const host = document.createElement('div')
    document.body.appendChild(host)
    const fallbacks: string[] = []

    const app = createApp(
      defineComponent({
        setup() {
          return () =>
            h(H264Screen, {
              deviceId: 'dev-old',
              sessionId: 'tab-1',
              active: true,
              onFallback: (r: string) => fallbacks.push(r),
            })
        },
      }),
    )
    app.mount(host)
    await nextTick()

    sockets[0].onmessage({
      data: JSON.stringify({
        type: 'error',
        code: 'h264_unavailable',
        message: 'H264_ERR:missing gst plugin mpph264enc',
      }),
    })
    await nextTick()

    expect(fallbacks).toEqual(['H264_ERR:missing gst plugin mpph264enc'])
    expect(sockets[0].readyState).toBe(3)

    app.unmount()
    host.remove()
  })
})
