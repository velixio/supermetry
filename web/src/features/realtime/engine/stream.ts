import { parseFrame, type Frame } from './frames'

/** How long to wait for the first byte, and for the next one: the server sends a heartbeat every 15 s. */
const firstByteMs = 10_000
const silenceMs = 30_000
const maxDelayMs = 60_000
const maxRetryAfterMs = 600_000
/** The first and the longest wait after a refusal that may pass, when the answer does not name one. */
const refusedMs = 30_000
const maxRefusedMs = 300_000
/** A connection that delivered for this long was healthy, so the next failure starts a new series. */
const healthyMs = 10_000
const ownProblems = 'https://supermetry.com/problems/'

export type StreamOptions = {
  orgId: number
  /** Asked before every attempt. */
  sites: () => number[] | Promise<number[]>
  /** A connection was accepted for the sites asked last. */
  onOpen?: () => void
  onFrame: (frame: Frame) => void
  /** The connection ended or could not be opened; another attempt follows. */
  onDown: () => void
  /**
   * The server said no. If `final`, there is no further attempt, unless this returns 'soon' because the
   * next one asks for other sites, or 'later' to wait as after any refusal that may pass.
   */
  onRefused: (final: boolean) => void | Promise<'soon' | 'later' | undefined>
}

export type Stream = {
  close: () => void
  /** Reconnects at once if connected, for a new list of sites. Otherwise the next attempt asks for it. */
  restart: () => void
}

/**
 * Whether asking again is pointless. Only Supermetry itself can say so: a proxy answers 404 or 403
 * too while the server restarts. A 401 is not final either: a user who is signed out leaves the page
 * as soon as it polls.
 */
async function isFinal(response: Response): Promise<boolean> {
  if (![400, 403, 404].includes(response.status)) return false
  try {
    const problem = await response.json() as { type?: unknown } | null
    return typeof problem?.type === 'string' && problem.type.startsWith(ownProblems)
  } catch {
    return false
  }
}

/**
 * Reads the live stream with fetch and reconnects by itself. EventSource hides the status code and
 * Retry-After, so it cannot tell a signed-out user, a server without the stream or a full server
 * from a lost connection.
 */
export function openStream(options: StreamOptions): Stream {
  const closing = new AbortController()
  let attempt: AbortController | undefined
  let connected = false
  let restarting = false
  let firstFrameAt: number | undefined
  // Refusals in a row. Lost connections do not count: a server that restarts causes both.
  let refusals = 0
  let retryHint = 2_000
  let endWait: (() => void) | undefined

  async function read(body: ReadableStream<Uint8Array>, alive: () => void) {
    const reader = body.getReader()
    const decoder = new TextDecoder()
    const known = new Set<number | undefined>()
    let buffer = ''
    for (;;) {
      const { done, value } = await reader.read()
      if (done || closing.signal.aborted) return
      alive()
      buffer += decoder.decode(value, { stream: true })
      const blocks = buffer.split('\n\n')
      buffer = blocks.pop()!
      for (const block of blocks) {
        const fields = new Map(block.split('\n').map((line) => {
          const colon = line.indexOf(':')
          return [line.slice(0, colon), line.slice(colon + 1).trimStart()] as const
        }))
        const retry = Number(fields.get('retry'))
        if (retry > 0) retryHint = retry
        const frame = parseFrame(fields.get('event') ?? '', fields.get('data') ?? '')
        if (frame) {
          firstFrameAt ??= performance.now()
          if (frame.event === 'snapshot' && !known.has(frame.data.site_id)) {
            known.add(frame.data.site_id)
            frame.first = true
          }
          options.onFrame(frame)
        }
        if (closing.signal.aborted) return
      }
    }
  }

  /** Runs one connection; returns the least time to wait before the next, or undefined to stop. */
  async function connect(): Promise<number | undefined> {
    firstFrameAt = undefined
    const query = new URLSearchParams((await options.sites()).map((id) => ['site_id', String(id)]))
    if (closing.signal.aborted) return undefined
    const current = attempt = new AbortController()
    let timer = setTimeout(() => current.abort(), firstByteMs)
    try {
      const response = await fetch(`/api/private/realtime/stream?${query}`, {
        cache: 'no-store',
        headers: { Accept: 'text/event-stream', 'X-Supermetry-Org': String(options.orgId) },
        signal: current.signal,
      })
      if (closing.signal.aborted) return undefined
      const { status } = response
      if (status >= 500 && status !== 503) throw new Error(`stream answered ${status}`)
      if (status !== 200 || !response.body || !response.headers.get('Content-Type')?.startsWith('text/event-stream')) {
        const final = await isFinal(response)
        if (closing.signal.aborted) return undefined
        clearTimeout(timer)
        const next = final ? await options.onRefused(true) : 'later'
        if (!next) return undefined
        if (next === 'soon') return 0
        if (!final) void options.onRefused(false)
        const seconds = Number(response.headers.get('Retry-After'))
        return seconds > 0 ? Math.min(maxRetryAfterMs, seconds * 1_000) : Math.min(maxRefusedMs, refusedMs * 2 ** refusals++)
      }
      connected = true
      refusals = 0
      options.onOpen?.()
      await read(response.body, () => {
        clearTimeout(timer)
        timer = setTimeout(() => current.abort(), silenceMs)
      })
    } catch {
      // Lost, silent or closed; what follows is the same.
    } finally {
      clearTimeout(timer)
      connected = false
      current.abort()
    }
    if (!restarting && !closing.signal.aborted) options.onDown()
    return 0
  }

  async function run() {
    for (let failures = 0; !closing.signal.aborted; failures++) {
      const wait = await connect()
      if (wait === undefined || closing.signal.aborted) return
      if (restarting) {
        restarting = false
        failures = -1
        continue
      }
      if (firstFrameAt !== undefined && performance.now() - firstFrameAt >= healthyMs) failures = 0
      const backoff = Math.min(maxDelayMs, retryHint * 2 ** failures) * (0.5 + Math.random() / 2)
      // Never earlier than the server asked, and not all browsers at the same moment.
      const delay = Math.max(backoff, wait * (1 + Math.random() / 2))
      await new Promise<void>((resolve) => {
        const timer = setTimeout(resolve, delay)
        endWait = () => { clearTimeout(timer); resolve() }
      })
    }
  }
  void run()

  return {
    close() {
      closing.abort()
      attempt?.abort()
      endWait?.()
    },
    restart() {
      if (!connected) return
      restarting = true
      attempt?.abort()
    },
  }
}
