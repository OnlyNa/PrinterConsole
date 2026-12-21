import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createApp, defineComponent, h, nextTick, ref } from 'vue'

const { instances, MockRFB } = vi.hoisted(() => {
  class MockRFBClass {
    target: HTMLElement
    url: string
    options?: Record<string, unknown>
    viewOnly = false
    scaleViewport = false
    resizeSession = false
    clipViewport = false
    qualityLevel = 2
    compressionLevel = 6
    showDotCursor = false
    focusOnClick = false
    disconnected = false
    private listeners = new Map<string, Array<(e: CustomEvent<any>) => void>>()

    constructor(target: HTMLElement, url: string, options?: Record<string, unknown>) {
      this.target = target
      this.url = url
      this.options = options
      list.push(this)
    }

    addEventListener(type: string, listener: (e: CustomEvent<any>) => void) {
      const arr = this.listeners.get(type) ?? []
      arr.push(listener)
      this.listeners.set(type, arr)
    }

    removeEventListener(type: string, listener: (e: CustomEvent<any>) => void) {
      const arr = this.listeners.get(type)
      if (!arr) return
      this.listeners.set(
        type,
        arr.filter((fn) => fn !== listener),
      )
    }

    emit(type: string, detail: Record<string, unknown> = {}) {
      const ev = new CustomEvent(type, { detail })
      for (const fn of this.listeners.get(type) ?? []) {
        fn(ev)
      }
    }

    disconnect() {
      if (this.disconnected) return
      this.disconnected = true
      // Simulate real noVNC async WebSocket close callback firing after disconnect() returns.
      window.setTimeout(() => {
        this.emit('disconnect', { clean: true })
      }, 10)
    }

    blur() {}
  }

  const list: MockRFBClass[] = []
  return { instances: list, MockRFB: MockRFBClass }
})

vi.mock('@novnc/novnc', () => ({
  default: MockRFB,
}))

import VncScreen from '../components/VncScreen.vue'
import type { ReconnectMeta } from '../types'

interface StateLog {
  state: 'idle' | 'connecting' | 'connected' | 'reconnecting' | 'error'
  detail?: string
}

function mountVncScreen() {
  const host = document.createElement('div')
  document.body.appendChild(host)

  const vncRef = ref<InstanceType<typeof VncScreen> | null>(null)
  const states: StateLog[] = []

  const Root = defineComponent({
    setup() {
      return () =>
        h(VncScreen, {
          ref: vncRef,
          deviceId: 'dev-1',
          sessionId: 'tab-1',
          active: true,
          autoReconnect: true,
          onState: (state: StateLog['state'], detail?: string) => {
            states.push({ state, detail })
          },
        })
    },
  })

  const app = createApp(Root)
  app.mount(host)

  return {
    vncRef,
    states,
    unmount: () => {
      app.unmount()
      host.remove()
    },
  }
}

describe('VncScreen reconnect lifecycle', () => {
  beforeEach(() => {
    instances.length = 0
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
    document.body.innerHTML = ''
  })

  it('does not loop when manual connectNow() replaces an instance whose disconnect event fires asynchronously', async () => {
    const { vncRef, states, unmount } = mountVncScreen()
    await nextTick()

    expect(instances).toHaveLength(1)
    instances[0].emit('connect')
    expect(states.at(-1)?.state).toBe('connected')

    const statesBeforeReconnect = states.length
    vncRef.value?.connectNow()

    expect(instances).toHaveLength(2)
    expect(instances[0].disconnected).toBe(true)

    // Let superseded instance #1 fire its async disconnect event.
    vi.advanceTimersByTime(10)
    instances[1].emit('connect')
    vi.advanceTimersByTime(20_000)

    expect(instances).toHaveLength(2)
    const afterStates = states.slice(statesBeforeReconnect).map((s) => s.state)
    expect(afterStates).toEqual(['connecting', 'connected'])

    unmount()
  })

  it('ignores all superseded async disconnect events across rapid consecutive reconnect clicks', async () => {
    const { vncRef, states, unmount } = mountVncScreen()
    await nextTick()

    expect(instances).toHaveLength(1)
    instances[0].emit('connect')

    const statesBeforeRapid = states.length
    vncRef.value?.connectNow()
    vncRef.value?.connectNow()
    vncRef.value?.connectNow()

    expect(instances).toHaveLength(4)
    expect(instances[0].disconnected).toBe(true)
    expect(instances[1].disconnected).toBe(true)
    expect(instances[2].disconnected).toBe(true)
    expect(instances[3].disconnected).toBe(false)

    vi.advanceTimersByTime(20)
    instances[3].emit('connect')
    vi.advanceTimersByTime(20_000)

    expect(instances).toHaveLength(4)
    const rapidStates = states.slice(statesBeforeRapid).map((s) => s.state)
    expect(rapidStates).not.toContain('reconnecting')
    expect(rapidStates.at(-1)).toBe('connected')

    unmount()
  })

  it('auto-reconnects with exponential backoff on unexpected disconnect and resets backoff on manual connectNow()', async () => {
    const { vncRef, states, unmount } = mountVncScreen()
    await nextTick()

    expect(instances).toHaveLength(1)
    instances[0].emit('connect')

    // Unexpected disconnect #1 -> reconnectAttempt=1 -> 2000ms..2499ms
    instances[0].emit('disconnect', { clean: false, reason: '网络波动' })
    expect(states.at(-1)?.state).toBe('reconnecting')

    vi.advanceTimersByTime(1999)
    expect(instances).toHaveLength(1)

    vi.advanceTimersByTime(501)
    expect(instances).toHaveLength(2)

    // Unexpected disconnect #2 before connecting -> reconnectAttempt=2 -> 4000ms..4499ms
    instances[1].emit('disconnect', { clean: false, reason: '仍未恢复' })
    expect(states.at(-1)?.state).toBe('reconnecting')

    vi.advanceTimersByTime(2500)
    expect(instances).toHaveLength(2)

    // Manual reconnect cancels pending 4s timer and resets reconnectAttempt to 0.
    vncRef.value?.connectNow()
    expect(instances).toHaveLength(3)

    // Old timer window passes without spawning duplicate connection.
    vi.advanceTimersByTime(2500)
    expect(instances).toHaveLength(3)

    // If instance #3 fails before connecting, backoff starts from attempt 1 (~2s) again.
    instances[2].emit('disconnect', { clean: false, reason: '再次断开' })
    vi.advanceTimersByTime(2500)
    expect(instances).toHaveLength(4)

    unmount()
  })

  it('emits first-frame only after canvas has non-zero dimensions and clears on disconnect', async () => {
    const host = document.createElement('div')
    document.body.appendChild(host)
    const firstFrames: Array<{ w: number; h: number }> = []
    const states: string[] = []
    const app = createApp({
      setup() {
        return () =>
          h(VncScreen, {
            deviceId: 'dev-ff',
            sessionId: 'tab-1',
            active: true,
            autoReconnect: false,
            onState: (s: string) => states.push(s),
            onFirstFrame: (w: number, h: number) => firstFrames.push({ w, h }),
          })
      },
    })
    app.mount(host)
    await nextTick()

    instances[0].emit('connect')
    expect(states.at(-1)).toBe('connected')
    // No canvas yet -> first-frame must NOT have fired on RFB handshake alone
    expect(firstFrames).toHaveLength(0)

    const canvas = document.createElement('canvas')
    canvas.width = 800
    canvas.height = 480
    instances[0].target.appendChild(canvas)
    vi.advanceTimersByTime(50)

    expect(firstFrames).toEqual([{ w: 800, h: 480 }])

    app.unmount()
    host.remove()
  })

  it('tracks reconnect elapsed duration, countdown, and halts timers on stopRetry()', async () => {
    const host = document.createElement('div')
    document.body.appendChild(host)
    const vncRef = ref<InstanceType<typeof VncScreen> | null>(null)
    const metas: Array<ReconnectMeta | null> = []

    const app = createApp({
      setup() {
        return () =>
          h(VncScreen, {
            ref: vncRef,
            deviceId: 'dev-meta',
            sessionId: 'tab-1',
            active: true,
            autoReconnect: true,
            onReconnectMeta: (m: ReconnectMeta | null) => metas.push(m),
          })
      },
    })
    app.mount(host)
    await nextTick()

    instances[0].emit('connect')
    instances[0].emit('disconnect', { clean: false, reason: '网络超时' })

    expect(metas.at(-1)?.attempt).toBe(1)
    expect(metas.at(-1)?.reason).toBe('网络超时')
    expect(metas.at(-1)?.paused).toBe(false)

    vi.advanceTimersByTime(1000)
    expect((metas.at(-1)?.elapsedSec ?? 0) >= 1).toBe(true)

    const countBeforeStop = instances.length
    vncRef.value?.stopRetry()
    expect(metas.at(-1)?.paused).toBe(true)

    vi.advanceTimersByTime(20_000)
    expect(instances).toHaveLength(countBeforeStop)

    app.unmount()
    host.remove()
  })

  it('toggles is-original-scale class and supports drag-to-pan in read-only 1:1 mode', async () => {
    const host = document.createElement('div')
    document.body.appendChild(host)
    const scaleViewport = ref(true)
    const zoomChanges: number[] = []

    const app = createApp({
      setup() {
        return () =>
          h(VncScreen, {
            deviceId: 'dev-pan',
            sessionId: 'tab-1',
            active: true,
            viewOnly: true,
            scaleViewport: scaleViewport.value,
            onZoomChange: (z: number) => zoomChanges.push(z),
          })
      },
    })
    app.mount(host)
    await nextTick()

    const stage = host.querySelector('.vnc-stage') as HTMLElement
    expect(stage.classList.contains('is-original-scale')).toBe(false)

    scaleViewport.value = false
    await nextTick()
    vi.advanceTimersByTime(30)

    expect(stage.classList.contains('is-original-scale')).toBe(true)
    expect(zoomChanges.at(-1)).toBe(100)

    stage.scrollLeft = 40
    stage.scrollTop = 30
    stage.dispatchEvent(new PointerEvent('pointerdown', { button: 0, clientX: 100, clientY: 100, bubbles: true }))
    window.dispatchEvent(new PointerEvent('pointermove', { clientX: 70, clientY: 85 }))
    window.dispatchEvent(new PointerEvent('pointerup'))

    expect(stage.scrollLeft).toBe(70)
    expect(stage.scrollTop).toBe(45)

    app.unmount()
    host.remove()
  })

  it('reconnects to the new WebSocket URL when deviceId prop changes', async () => {
    const host = document.createElement('div')
    document.body.appendChild(host)
    const deviceId = ref('dev-one')

    const app = createApp({
      setup() {
        return () =>
          h(VncScreen, {
            deviceId: deviceId.value,
            sessionId: 'tab-1',
            active: true,
          })
      },
    })
    app.mount(host)
    await nextTick()

    expect(instances).toHaveLength(1)
    expect(instances[0].url).toContain('/ws/v1/vnc/dev-one?')

    deviceId.value = 'dev-two'
    await nextTick()

    expect(instances).toHaveLength(2)
    expect(instances[0].disconnected).toBe(true)
    expect(instances[1].url).toContain('/ws/v1/vnc/dev-two?')

    app.unmount()
    host.remove()
  })
})
