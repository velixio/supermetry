// Stand-ins for the server and the browser APIs that tabs share, for the tests in this folder.
import { vi } from 'vitest'

import type { FrameEvent } from './frames'

/** One request to the stream, with what a test needs to answer it. */
export type FakeConnection = {
  url: URL
  headers: Headers
  open: boolean
  send: (event: FrameEvent, data: object, at?: string) => void
  end: () => void
}
/** Refuses as Supermetry does, unless `body` says what something else in between answers. */
type Refusal = { status: number; headers?: Record<string, string>; type?: string; body?: string }

export class FakeServer {
  connections: FakeConnection[] = []
  /** The delay before a reconnect that the server suggests, 2 to 5 s. */
  retryMs = 2_000
  /** The sites asked about with HEAD. */
  probes: string[] = []
  /** Set to refuse the next requests; 'offline' fails like a lost network. */
  refuse: Refusal | 'offline' | ((url: URL) => Refusal | undefined) | undefined

  get open() { return this.connections.filter((item) => item.open) }
  get last() { return this.connections.at(-1)! }

  fetch = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const url = new URL(String(input), 'http://localhost')
    if (init?.method === 'HEAD') {
      this.probes.push(url.searchParams.get('site_id')!)
      const answer = typeof this.refuse === 'function' ? this.refuse(url) : this.refuse
      if (answer === 'offline') throw new TypeError('Failed to fetch')
      return new Response(null, { status: answer?.status ?? 200, headers: { 'Content-Type': answer ? answer.type ?? 'application/problem+json' : 'text/event-stream' } })
    }
    const connection: FakeConnection = { url, headers: new Headers(init?.headers), open: false, send: () => undefined, end: () => undefined }
    this.connections.push(connection)
    if (init?.signal?.aborted) throw new DOMException('aborted', 'AbortError')
    if (this.refuse === 'offline') throw new TypeError('Failed to fetch')
    const refusal = typeof this.refuse === 'function' ? this.refuse(url) : this.refuse
    if (refusal) {
      return new Response(refusal.body ?? JSON.stringify({ type: 'https://supermetry.com/problems/refused' }), { status: refusal.status, headers: { 'Content-Type': refusal.type ?? 'application/problem+json', ...refusal.headers } })
    }
    const encoder = new TextEncoder()
    const { retryMs } = this
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        connection.open = true
        controller.enqueue(encoder.encode(`retry: ${retryMs}\n\n`))
        connection.send = (event, data, at = new Date().toISOString()) => {
          controller.enqueue(encoder.encode(`id: 1\nevent: ${event}\ndata: ${JSON.stringify({ v: 1, at, ...data })}\n\n`))
        }
        connection.end = () => { connection.open = false; controller.close() }
        init?.signal?.addEventListener('abort', () => {
          if (!connection.open) return
          connection.open = false
          controller.error(new DOMException('aborted', 'AbortError'))
        })
      },
    })
    return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
  }
}

/** Web Locks for one origin: exclusive locks only, granted in the order of the requests. */
export class FakeLocks {
  private held = new Map<string, () => void>()
  private queues = new Map<string, Array<() => void>>()

  request = (name: string, options: { signal?: AbortSignal }, callback: () => Promise<unknown>) =>
    new Promise<void>((resolve, reject) => {
      const grant = () => {
        const release = () => {
          this.held.delete(name)
          this.queues.get(name)?.shift()?.()
          resolve()
        }
        this.held.set(name, release)
        void Promise.resolve().then(callback).then(release, release)
      }
      if (!this.held.has(name)) return grant()
      const queue = this.queues.get(name) ?? []
      this.queues.set(name, queue)
      queue.push(grant)
      options.signal?.addEventListener('abort', () => {
        const index = queue.indexOf(grant)
        if (index >= 0) queue.splice(index, 1)
        reject(new DOMException('aborted', 'AbortError'))
      })
    })

  query = async () => ({ held: [...this.held.keys()].map((name) => ({ name })), pending: [] })
}

/** Every message sent on any channel, to check what could reach another tab. */
export const sentMessages: Array<{ channel: string; data: unknown }> = []
const channels = new Set<FakeChannel>()

export class FakeChannel {
  onmessage: ((event: MessageEvent) => void) | null = null
  constructor(readonly name: string) { channels.add(this) }
  postMessage(data: unknown) {
    if (!channels.has(this)) throw new DOMException('closed', 'InvalidStateError')
    sentMessages.push({ channel: this.name, data })
    const copy = structuredClone(data)
    for (const other of channels) {
      if (other === this || other.name !== this.name) continue
      queueMicrotask(() => { if (channels.has(other)) other.onmessage?.({ data: copy } as MessageEvent) })
    }
  }
  addEventListener() {}
  removeEventListener() {}
  close() { channels.delete(this) }
}

let testsStarted = 0
/** Fake timers and one fake clock for Date and performance. Like in a page, performance.now() never goes back. */
export function fakeTime() {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date', 'performance'] })
  vi.advanceTimersByTime(testsStarted++ * 3_600_000)
}

export function shareBrowser() {
  sentMessages.length = 0
  channels.clear()
  Object.defineProperty(navigator, 'locks', { configurable: true, value: new FakeLocks() })
  vi.stubGlobal('BroadcastChannel', FakeChannel)
}

export function setHidden(hidden: boolean) {
  Object.defineProperty(document, 'hidden', { configurable: true, value: hidden })
  Object.defineProperty(document, 'visibilityState', { configurable: true, value: hidden ? 'hidden' : 'visible' })
  document.dispatchEvent(new Event('visibilitychange', { bubbles: true }))
}

export const snapshot = (siteId: number, active: number, more: object = {}) => ({
  site_id: siteId, active_visitors: active, visitors_last_30m: active, pageviews_last_30m: active,
  top_pages: [{ page: '/', visitors: active }], countries: [], visitors_per_minute: [], recent_activity: [], ...more,
})

/** The same with the lists that servers after 0.2.1 send, so with all that the page shows. */
export const wholeSnapshot = (siteId: number, active: number, more: object = {}) => snapshot(siteId, active, {
  top_entry_pages: [], top_sources: [], regions: [], cities: [], devices: [], browsers: [], operating_systems: [], events: [], ...more,
})

export const activity = (page: string) => ({
  kind: 'pageview', page, event_name: '', country_code: 'DE', city: 'Berlin', device: 'Mobile', browser: 'Safari', source: 'google.com', timestamp: new Date().toISOString(), seconds_ago: 0,
})
