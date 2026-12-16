/// <reference types="vite/client" />

declare module '@novnc/novnc/lib/rfb' {
  const RFB: any
  export default RFB
}

declare module '@novnc/novnc' {
  export default class RFB {
    constructor(target: HTMLElement, url: string, options?: Record<string, unknown>)
    viewOnly: boolean
    scaleViewport: boolean
    resizeSession: boolean
    clipViewport: boolean
    qualityLevel: number
    compressionLevel: number
    showDotCursor: boolean
    focusOnClick: boolean
    disconnect(): void
    sendKey(keysym: number, code: string | null, down?: boolean): void
    focus(): void
    blur(): void
    addEventListener(type: string, listener: (e: CustomEvent<any>) => void): void
    removeEventListener(type: string, listener: (e: CustomEvent<any>) => void): void
    readonly _canvas?: HTMLCanvasElement
  }
}
