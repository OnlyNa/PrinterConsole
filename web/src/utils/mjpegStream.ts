/**
 * Abortable MJPEG / HTTP image stream loader.
 *
 * Uses fetch() + AbortController instead of <img src="/camera/stream"> so that
 * switching devices, closing the camera panel, pausing, or timing out immediately
 * aborts the underlying HTTP/1.1 connection instead of leaking browser connection
 * slots (Chromium's 6-connections-per-origin limit).
 */

const INITIAL_BUFFER_BYTES = 64 * 1024 // 64 KiB initial reusable ring/growth buffer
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

function indexOfBytes(haystack: Uint8Array, needle: Uint8Array, from: number, end: number): number {
  const nLen = needle.length
  if (nLen === 0 || end - from < nLen || from < 0) return -1
  const limit = end - nLen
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
 * Incremental O(N) parser for multipart/x-mixed-replace MJPEG streams, with
 * automatic fallback to raw JPEG SOI/EOI framing if the boundary is omitted.
 *
 * Uses a reusable doubling byte buffer and incremental scan cursor so partial
 * frames arriving across many network chunks avoid O(N^2) copying and scanning.
 */
export class MjpegFrameExtractor {
  private buf: Uint8Array = new Uint8Array(INITIAL_BUFFER_BYTES)
  private readPos = 0
  private writePos = 0
  private scanOffset = 0

  // Cached multipart header state for the current in-progress part.
  private partHeaderParsed = false
  private partBodyStart = 0
  private partContentType = 'image/jpeg'
  private partContentLength = NaN

  // Cached raw JPEG state when no multipart boundary is provided.
  private rawSoiFound = false

  private readonly boundaryMarker: Uint8Array | null

  constructor(boundary: string | null) {
    this.boundaryMarker = boundary ? encoder.encode(`--${boundary}`) : null
  }

  private get length(): number {
    return this.writePos - this.readPos
  }

  private resetParseState() {
    this.partHeaderParsed = false
    this.partBodyStart = 0
    this.partContentType = 'image/jpeg'
    this.partContentLength = NaN
    this.rawSoiFound = false
    this.scanOffset = 0
  }

  private consume(n: number) {
    if (n <= 0) return
    this.readPos += n
    if (this.readPos >= this.writePos) {
      this.readPos = 0
      this.writePos = 0
    } else if (this.readPos >= INITIAL_BUFFER_BYTES && this.readPos * 2 >= this.buf.length) {
      const len = this.writePos - this.readPos
      this.buf.copyWithin(0, this.readPos, this.writePos)
      this.readPos = 0
      this.writePos = len
    }
    this.resetParseState()
  }

  private append(chunk: Uint8Array) {
    const curLen = this.length
    const needed = curLen + chunk.length

    if (needed > MAX_BUFFER_BYTES) {
      // Prevent unbounded growth on malformed streams; keep the latest 1 MiB tail.
      const keepTotal = Math.min(needed, 1024 * 1024)
      const tailFromChunk = Math.min(chunk.length, keepTotal)
      const tailFromBuf = keepTotal - tailFromChunk
      const next = new Uint8Array(Math.max(INITIAL_BUFFER_BYTES, keepTotal))
      if (tailFromBuf > 0) {
        next.set(this.buf.subarray(this.writePos - tailFromBuf, this.writePos), 0)
      }
      next.set(chunk.subarray(chunk.length - tailFromChunk), tailFromBuf)
      this.buf = next
      this.readPos = 0
      this.writePos = keepTotal
      this.resetParseState()
      return
    }

    if (this.writePos + chunk.length > this.buf.length) {
      if (needed <= this.buf.length && this.readPos > 0) {
        this.buf.copyWithin(0, this.readPos, this.writePos)
        this.readPos = 0
        this.writePos = curLen
      } else {
        let nextCap = Math.max(this.buf.length, INITIAL_BUFFER_BYTES)
        while (nextCap < needed) {
          nextCap = Math.min(MAX_BUFFER_BYTES, nextCap * 2)
        }
        const grown = new Uint8Array(nextCap)
        if (curLen > 0) {
          grown.set(this.buf.subarray(this.readPos, this.writePos), 0)
        }
        this.buf = grown
        this.readPos = 0
        this.writePos = curLen
      }
    }

    this.buf.set(chunk, this.writePos)
    this.writePos += chunk.length
  }

  push(chunk: Uint8Array): ParsedFrame[] {
    if (chunk.length === 0) return []
    this.append(chunk)

    if (this.boundaryMarker) {
      return this.extractMultipartFrames(this.boundaryMarker)
    }
    return this.extractRawJpegFrames()
  }

  private extractMultipartFrames(marker: Uint8Array): ParsedFrame[] {
    const frames: ParsedFrame[] = []

    while (true) {
      if (!this.partHeaderParsed) {
        const searchFrom = this.readPos + this.scanOffset
        const start = indexOfBytes(this.buf, marker, searchFrom, this.writePos)
        if (start === -1) {
          // Keep only enough tail bytes to match a split boundary across chunks.
          const keep = Math.max(0, marker.length - 1)
          const discard = this.length - keep
          if (discard > 0) {
            this.consume(discard)
          }
          break
        }

        if (start > this.readPos) {
          this.readPos = start
          this.scanOffset = 0
        }

        const avail = this.length
        // Check for closing boundary "--boundary--"
        if (
          avail >= marker.length + 2 &&
          this.buf[this.readPos + marker.length] === 0x2d &&
          this.buf[this.readPos + marker.length + 1] === 0x2d
        ) {
          this.readPos = 0
          this.writePos = 0
          this.resetParseState()
          break
        }

        const headerSearchFrom = this.readPos + marker.length
        let headerEnd = indexOfBytes(this.buf, CRLF_CRLF, headerSearchFrom, this.writePos)
        let sepLen = 4
        if (headerEnd === -1) {
          headerEnd = indexOfBytes(this.buf, LF_LF, headerSearchFrom, this.writePos)
          sepLen = 2
        }
        if (headerEnd === -1) {
          // Wait for complete part headers.
          break
        }

        const headerText = decoder.decode(this.buf.subarray(headerSearchFrom, headerEnd))
        const ctMatch = headerText.match(/content-type\s*:\s*([^\r\n;]+)/i)
        this.partContentType = ctMatch?.[1]?.trim() || 'image/jpeg'
        const clMatch = headerText.match(/content-length\s*:\s*(\d+)/i)
        this.partContentLength = clMatch ? Number.parseInt(clMatch[1], 10) : NaN
        this.partBodyStart = headerEnd - this.readPos + sepLen
        this.partHeaderParsed = true
        this.scanOffset = this.partBodyStart
      }

      const bodyStartAbs = this.readPos + this.partBodyStart
      if (
        Number.isFinite(this.partContentLength) &&
        this.partContentLength > 0 &&
        this.partContentLength <= MAX_BUFFER_BYTES
      ) {
        const bodyEndAbs = bodyStartAbs + this.partContentLength
        if (this.writePos < bodyEndAbs) {
          break
        }
        frames.push({
          data: this.buf.slice(bodyStartAbs, bodyEndAbs),
          contentType: this.partContentType,
        })
        this.consume(bodyEndAbs - this.readPos)
        continue
      }

      // No Content-Length: incrementally scan only newly arrived bytes for the next boundary.
      const searchFrom = this.readPos + Math.max(this.partBodyStart, this.scanOffset)
      const nextBoundary = indexOfBytes(this.buf, marker, searchFrom, this.writePos)
      if (nextBoundary === -1) {
        this.scanOffset = Math.max(this.partBodyStart, this.length - (marker.length - 1))
        break
      }
      const rawBody = trimTrailingLineBreak(this.buf.subarray(bodyStartAbs, nextBoundary))
      if (rawBody.length > 0) {
        frames.push({
          data: rawBody.slice(),
          contentType: this.partContentType,
        })
      }
      this.consume(nextBoundary - this.readPos)
    }

    return frames
  }

  private extractRawJpegFrames(): ParsedFrame[] {
    const frames: ParsedFrame[] = []
    while (true) {
      if (!this.rawSoiFound) {
        const soi = indexOfBytes(this.buf, JPEG_SOI, this.readPos, this.writePos)
        if (soi === -1) {
          const discard = this.length - 1
          if (discard > 0) {
            this.consume(discard)
          }
          break
        }
        if (soi > this.readPos) {
          this.readPos = soi
        }
        this.rawSoiFound = true
        this.scanOffset = 2
      }

      const searchFrom = this.readPos + Math.max(2, this.scanOffset)
      const eoi = indexOfBytes(this.buf, JPEG_EOI, searchFrom, this.writePos)
      if (eoi === -1) {
        this.scanOffset = Math.max(2, this.length - 1)
        break
      }
      const frameEnd = eoi + 2
      frames.push({
        data: this.buf.slice(this.readPos, frameEnd),
        contentType: 'image/jpeg',
      })
      this.consume(frameEnd - this.readPos)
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
  let watchdogTimer: number | null = null
  let lastActivityAt = Date.now()
  let activeTimeoutMs = connectTimeoutMs
  let activeTimeoutReason = '连接摄像头实时流超时，请检查摄像头服务或尝试抓拍模式'
  let timedOutReason = ''

  const clearWatchdog = () => {
    if (watchdogTimer !== null) {
      window.clearInterval(watchdogTimer)
      watchdogTimer = null
    }
  }

  const startWatchdog = () => {
    clearWatchdog()
    const tickMs = Math.max(100, Math.min(1000, Math.floor(Math.min(connectTimeoutMs, idleTimeoutMs) / 2)))
    watchdogTimer = window.setInterval(() => {
      if (stopped) return
      if (Date.now() - lastActivityAt >= activeTimeoutMs) {
        timedOutReason = activeTimeoutReason
        clearWatchdog()
        controller.abort()
      }
    }, tickMs)
  }

  const stop = () => {
    if (stopped) return
    stopped = true
    clearWatchdog()
    controller.abort()
    if (reader) {
      const activeReader = reader
      reader = null
      activeReader.cancel().catch(() => {})
    }
  }

  void (async () => {
    try {
      lastActivityAt = Date.now()
      activeTimeoutMs = connectTimeoutMs
      activeTimeoutReason = '连接摄像头实时流超时，请检查摄像头服务或尝试抓拍模式'
      startWatchdog()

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
        clearWatchdog()
        if (!stopped) options.onError(msg)
        return
      }

      const contentType = res.headers.get('Content-Type') || ''
      const lowerCt = contentType.toLowerCase()

      // Single-image response (e.g. snapshot endpoint or non-multipart stream).
      if (lowerCt.startsWith('image/')) {
        const blob = await res.blob()
        clearWatchdog()
        if (stopped) return
        if (blob.size > 0) {
          options.onFrame(blob)
        } else {
          options.onError('摄像头返回空画面')
        }
        return
      }

      if (!res.body || typeof res.body.getReader !== 'function') {
        clearWatchdog()
        if (!stopped) options.onError('当前浏览器不支持实时视频流读取，请切换抓拍模式')
        return
      }

      const boundary = parseMultipartBoundary(contentType)
      const extractor = new MjpegFrameExtractor(boundary)
      reader = res.body.getReader()
      let gotFirstFrame = false
      lastActivityAt = Date.now()
      activeTimeoutMs = connectTimeoutMs
      activeTimeoutReason = '等待摄像头首帧画面超时，请检查摄像头服务或尝试抓拍模式'

      while (!stopped) {
        const { done, value } = await reader.read()
        if (stopped) break
        if (done) {
          clearWatchdog()
          if (!stopped) {
            options.onError(gotFirstFrame ? '摄像头视频流已断开' : '摄像头未返回有效视频帧')
          }
          break
        }
        if (!value || value.length === 0) continue

        lastActivityAt = Date.now()
        const frames = extractor.push(value)
        if (frames.length > 0) {
          // Always render the latest complete frame in this chunk to avoid frame lag.
          const latest = frames[frames.length - 1]
          if (!gotFirstFrame) {
            gotFirstFrame = true
            activeTimeoutMs = idleTimeoutMs
            activeTimeoutReason = '摄像头视频流长时间无新画面，连接已断开'
          }
          options.onFrame(new Blob([latest.data as BlobPart], { type: latest.contentType }))
        }
      }
    } catch (err: any) {
      clearWatchdog()
      if (stopped) return
      if (timedOutReason) {
        options.onError(timedOutReason)
        return
      }
      if (err?.name === 'AbortError') return
      options.onError(err?.message || '无法读取实时视频流，请检查摄像头服务或尝试抓拍模式')
    } finally {
      clearWatchdog()
      if (reader) {
        const activeReader = reader
        reader = null
        activeReader.cancel().catch(() => {})
      }
    }
  })()

  return { stop }
}
