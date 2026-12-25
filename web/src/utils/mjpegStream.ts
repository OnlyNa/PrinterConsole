/**
 * Abortable MJPEG / HTTP image stream loader.
 *
 * Uses fetch() + AbortController instead of <img src="/camera/stream"> so that
 * switching devices, closing the camera panel, pausing, or timing out immediately
 * aborts the underlying HTTP/1.1 connection instead of leaking browser connection
 * slots (Chromium's 6-connections-per-origin limit).
 */

const MAX_BUFFER_BYTES = 12 * 1024 * 1024 // 12 MiB safety cap per frame
const JPEG_SOI = new Uint8Array([0xff, 0xd8])
const JPEG_EOI = new Uint8Array([0xff, 0xd9])
const CRLF_CRLF = new Uint8Array([0x0d, 0x0a, 0x0d, 0x0a])
const LF_LF = new Uint8Array([0x0a, 0x0a])

const encoder = new TextEncoder()
const decoder = new TextDecoder('latin1')

export function parseMultipartBoundary(contentType: string): string | null {
  const match = contentType.match(/boundary\s*=\s*(?:"([^"]+)"|([^;\s]+))/i)
  const raw = (match?.[1] || match?.[2] || '').trim()
  if (!raw) return null
  return raw.replace(/^--+/, '')
}

function indexOfBytes(haystack: Uint8Array, needle: Uint8Array, from = 0): number {
  const nLen = needle.length
  if (nLen === 0 || haystack.length < nLen || from < 0) return -1
  const limit = haystack.length - nLen
  const first = needle[0]
  outer: for (let i = from; i <= limit; i++) {
    if (haystack[i] !== first) continue
    for (let j = 1; j < nLen; j++) {
      if (haystack[i + j] !== needle[j]) continue outer
    }
    return i
  }
  return -1
}

function concatBytes(a: Uint8Array, b: Uint8Array): Uint8Array {
  if (a.length === 0) return b
  if (b.length === 0) return a
  const out = new Uint8Array(a.length + b.length)
  out.set(a, 0)
  out.set(b, a.length)
  return out
}

function trimTrailingLineBreak(data: Uint8Array): Uint8Array {
  let end = data.length
  if (end >= 2 && data[end - 2] === 0x0d && data[end - 1] === 0x0a) {
    end -= 2
  } else if (end >= 1 && data[end - 1] === 0x0a) {
    end -= 1
  }
  return end === data.length ? data : data.subarray(0, end)
}

export interface ParsedFrame {
  data: Uint8Array
  contentType: string
}

/**
 * Incremental parser for multipart/x-mixed-replace MJPEG streams, with automatic
 * fallback to raw JPEG SOI/EOI framing if the boundary is omitted.
 */
export class MjpegFrameExtractor {
  private buffer: Uint8Array = new Uint8Array(0)
  private readonly boundaryMarker: Uint8Array | null

  constructor(boundary: string | null) {
    this.boundaryMarker = boundary ? encoder.encode(`--${boundary}`) : null
  }

  push(chunk: Uint8Array): ParsedFrame[] {
    if (chunk.length === 0) return []
    this.buffer = concatBytes(this.buffer, chunk)
    if (this.buffer.length > MAX_BUFFER_BYTES) {
      // Prevent unbounded growth on malformed streams; keep the latest tail.
      this.buffer = this.buffer.slice(this.buffer.length - 1024 * 1024)
    }

    if (this.boundaryMarker) {
      return this.extractMultipartFrames(this.boundaryMarker)
    }
    return this.extractRawJpegFrames()
  }

  private extractMultipartFrames(marker: Uint8Array): ParsedFrame[] {
    const frames: ParsedFrame[] = []

    while (true) {
      const start = indexOfBytes(this.buffer, marker, 0)
      if (start === -1) {
        // Keep only enough tail bytes to match a split boundary across chunks.
        const keep = Math.max(0, marker.length - 1)
        if (this.buffer.length > keep) {
          this.buffer = this.buffer.slice(this.buffer.length - keep)
        }
        break
      }

      if (start > 0) {
        this.buffer = this.buffer.slice(start)
      }

      // Check for closing boundary "--boundary--"
      if (
        this.buffer.length >= marker.length + 2 &&
        this.buffer[marker.length] === 0x2d &&
        this.buffer[marker.length + 1] === 0x2d
      ) {
        this.buffer = new Uint8Array(0)
        break
      }

      let headerEnd = indexOfBytes(this.buffer, CRLF_CRLF, marker.length)
      let sepLen = 4
      if (headerEnd === -1) {
        headerEnd = indexOfBytes(this.buffer, LF_LF, marker.length)
        sepLen = 2
      }
      if (headerEnd === -1) {
        // Wait for complete part headers.
        break
      }

      const headerText = decoder.decode(this.buffer.subarray(marker.length, headerEnd))
      const ctMatch = headerText.match(/content-type\s*:\s*([^\r\n;]+)/i)
      const contentType = ctMatch?.[1]?.trim() || 'image/jpeg'
      const clMatch = headerText.match(/content-length\s*:\s*(\d+)/i)
      const contentLength = clMatch ? Number.parseInt(clMatch[1], 10) : NaN
      const bodyStart = headerEnd + sepLen

      if (Number.isFinite(contentLength) && contentLength > 0 && contentLength <= MAX_BUFFER_BYTES) {
        const bodyEnd = bodyStart + contentLength
        if (this.buffer.length < bodyEnd) {
          break
        }
        frames.push({
          data: this.buffer.slice(bodyStart, bodyEnd),
          contentType,
        })
        this.buffer = this.buffer.slice(bodyEnd)
        continue
      }

      // No Content-Length: scan for the next boundary marker.
      const nextBoundary = indexOfBytes(this.buffer, marker, bodyStart)
      if (nextBoundary === -1) {
        break
      }
      const rawBody = trimTrailingLineBreak(this.buffer.subarray(bodyStart, nextBoundary))
      if (rawBody.length > 0) {
        frames.push({
          data: rawBody.slice(),
          contentType,
        })
      }
      this.buffer = this.buffer.slice(nextBoundary)
    }

    return frames
  }

  private extractRawJpegFrames(): ParsedFrame[] {
    const frames: ParsedFrame[] = []
    while (true) {
      const soi = indexOfBytes(this.buffer, JPEG_SOI, 0)
      if (soi === -1) {
        this.buffer = this.buffer.length > 1 ? this.buffer.slice(this.buffer.length - 1) : this.buffer
        break
      }
      const eoi = indexOfBytes(this.buffer, JPEG_EOI, soi + 2)
      if (eoi === -1) {
        if (soi > 0) {
          this.buffer = this.buffer.slice(soi)
        }
        break
      }
      const frameEnd = eoi + 2
      frames.push({
        data: this.buffer.slice(soi, frameEnd),
        contentType: 'image/jpeg',
      })
      this.buffer = this.buffer.slice(frameEnd)
    }
    return frames
  }
}

export interface MjpegStreamOptions {
  connectTimeoutMs?: number
  idleTimeoutMs?: number
  onFrame: (blob: Blob) => void
  onError: (message: string) => void
}

export interface MjpegStreamHandle {
  stop: () => void
}

/**
 * Starts consuming an MJPEG (or single-image) HTTP endpoint via fetch + AbortController.
 * Calling handle.stop() immediately aborts the fetch and cancels the stream reader.
 */
export function startMjpegStream(url: string, options: MjpegStreamOptions): MjpegStreamHandle {
  const connectTimeoutMs = options.connectTimeoutMs ?? 10_000
  const idleTimeoutMs = options.idleTimeoutMs ?? 15_000

  const controller = new AbortController()
  let stopped = false
  let reader: ReadableStreamDefaultReader<Uint8Array> | null = null
  let timer: number | null = null
  let timedOutReason = ''

  const clearTimer = () => {
    if (timer !== null) {
      window.clearTimeout(timer)
      timer = null
    }
  }

  const armTimer = (ms: number, reason: string) => {
    clearTimer()
    timer = window.setTimeout(() => {
      if (stopped) return
      timedOutReason = reason
      controller.abort()
    }, ms)
  }

  const stop = () => {
    if (stopped) return
    stopped = true
    clearTimer()
    controller.abort()
    if (reader) {
      const activeReader = reader
      reader = null
      activeReader.cancel().catch(() => {})
    }
  }

  void (async () => {
    try {
      armTimer(connectTimeoutMs, '连接摄像头实时流超时，请检查摄像头服务或尝试抓拍模式')
      const res = await fetch(url, {
        cache: 'no-store',
        signal: controller.signal,
      })
      if (stopped) return

      if (!res.ok) {
        let msg = `摄像头实时流异常 (HTTP ${res.status})`
        try {
          const text = await res.text()
          if (text) {
            const parsed = JSON.parse(text)
            if (parsed?.error?.message) msg = parsed.error.message
          }
        } catch {
          // ignore non-JSON error body
        }
        clearTimer()
        if (!stopped) options.onError(msg)
        return
      }

      const contentType = res.headers.get('Content-Type') || ''
      const lowerCt = contentType.toLowerCase()

      // Single-image response (e.g. snapshot endpoint or non-multipart stream).
      if (lowerCt.startsWith('image/')) {
        const blob = await res.blob()
        clearTimer()
        if (stopped) return
        if (blob.size > 0) {
          options.onFrame(blob)
        } else {
          options.onError('摄像头返回空画面')
        }
        return
      }

      if (!res.body || typeof res.body.getReader !== 'function') {
        clearTimer()
        if (!stopped) options.onError('当前浏览器不支持实时视频流读取，请切换抓拍模式')
        return
      }

      const boundary = parseMultipartBoundary(contentType)
      const extractor = new MjpegFrameExtractor(boundary)
      reader = res.body.getReader()
      let gotFirstFrame = false

      while (!stopped) {
        armTimer(
          gotFirstFrame ? idleTimeoutMs : connectTimeoutMs,
          gotFirstFrame ? '摄像头视频流长时间无新画面，连接已断开' : '等待摄像头首帧画面超时，请检查摄像头服务或尝试抓拍模式',
        )
        const { done, value } = await reader.read()
        if (stopped) break
        if (done) {
          clearTimer()
          if (!stopped) {
            options.onError(gotFirstFrame ? '摄像头视频流已断开' : '摄像头未返回有效视频帧')
          }
          break
        }
        if (!value || value.length === 0) continue

        const frames = extractor.push(value)
        if (frames.length > 0) {
          // Always render the latest complete frame in this chunk to avoid frame lag.
          const latest = frames[frames.length - 1]
          gotFirstFrame = true
          options.onFrame(new Blob([latest.data as BlobPart], { type: latest.contentType }))
        }
      }
    } catch (err: any) {
      clearTimer()
      if (stopped) return
      if (timedOutReason) {
        options.onError(timedOutReason)
        return
      }
      if (err?.name === 'AbortError') return
      options.onError(err?.message || '无法读取实时视频流，请检查摄像头服务或尝试抓拍模式')
    } finally {
      clearTimer()
      if (reader) {
        const activeReader = reader
        reader = null
        activeReader.cancel().catch(() => {})
      }
    }
  })()

  return { stop }
}
