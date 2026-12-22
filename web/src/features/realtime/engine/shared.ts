import type { LiveScope } from '../liveConnection'
import { mergeFrame, type Frame, type SiteState } from './frames'
import { openStream, type Stream } from './stream'

/** The server's limit of sites in one stream. */
const maxSites = 50
/** Tabs that open together cause one reconnect, not one each. */
const joinDelayMs = 200

export type TabHandlers = {
  /** A frame about this tab's site, or a heartbeat of a stream that includes it. */
  onFrame: (frame: Frame) => void
  onDown: () => void
  onRefused: () => void
}

type Message =
  | { type: 'join'; siteId: number }
  | { type: 'frame'; frame: Frame; sites: number[] }
  | { type: 'down' | 'refused' }

export const canShare = () => Boolean(globalThis.navigator?.locks) && typeof BroadcastChannel === 'function'

/**
 * Connects this tab to the live stream. The tabs of one browser that show the same user and
 * organization share one connection: a Web Lock picks the leader, which passes frames on over a
 * BroadcastChannel. Closing or leaving releases the lock, and the next tab takes over.
 *
 * The user, the session and the organization are part of every name, so a tab never receives
 * frames that were requested for someone else.
 *
 * Each tab also holds a lock named after its site. The leader reads those names to learn which
 * sites are wanted; a crashed tab disappears from the list by itself.
 */
export function joinStream({ userId, session, orgId, siteId }: LiveScope, handlers: TabHandlers): () => void {
  let stopped = false
  let stream: Stream | undefined

  const solo = () => {
    if (stopped || stream) return
    stream = openStream({
      orgId,
      sites: () => [siteId],
      onFrame: handlers.onFrame,
      onDown: handlers.onDown,
      onRefused: () => { handlers.onRefused() },
    })
  }
  if (!canShare()) {
    solo()
    return () => { stopped = true; stream?.close() }
  }

  const name = `supermetry-live:${JSON.stringify([userId, session, orgId])}`
  const siteLock = `${name}:site:`
  const channel = new BroadcastChannel(name)
  const leaving = new AbortController()
  const left = new Promise<void>((resolve) => leaving.signal.addEventListener('abort', () => resolve()))
  const send = (message: Message) => channel.postMessage(message)

  // Leader only.
  let sites: number[] = []
  let ownSiteOnly = false
  let answer: 'down' | 'refused' | undefined
  let joinTimer: ReturnType<typeof setTimeout> | undefined
  const states = new Map<number, SiteState>()

  async function wantedSites() {
    const others: number[] = []
    if (!ownSiteOnly) {
      const { held = [] } = await navigator.locks.query()
      for (const lock of held) {
        if (lock.name?.startsWith(siteLock)) others.push(parseInt(lock.name.slice(siteLock.length), 10))
      }
    }
    sites = [...new Set([siteId, ...others])].slice(0, maxSites)
    return sites
  }

  function deliver(frame: Frame, frameSites: number[]) {
    const about = frame.data.site_id
    if (about === undefined ? frameSites.includes(siteId) : about === siteId) handlers.onFrame(frame)
    // The connection no longer includes this site.
    else if (!frameSites.includes(siteId)) handlers.onDown()
  }

  function lead() {
    if (stopped || stream) return
    stream = openStream({
      orgId,
      sites: () => wantedSites().catch(() => sites = [siteId]),
      onFrame(frame) {
        answer = undefined
        const about = frame.data.site_id
        if (about !== undefined) {
          const state = mergeFrame(states.get(about), frame)
          if (state) states.set(about, state)
        }
        send({ type: 'frame', frame, sites })
        deliver(frame, sites)
      },
      onDown() {
        states.clear()
        answer = 'down'
        send({ type: 'down' })
        handlers.onDown()
      },
      onRefused(final) {
        states.clear()
        // One site this user may no longer see refuses the whole stream: go on with this tab's own.
        if (final && sites.length > 1) return ownSiteOnly = true
        answer = 'refused'
        send({ type: 'refused' })
        handlers.onRefused()
      },
    })
  }

  function onJoin(joined: number) {
    if (!stream) return
    const state = states.get(joined)
    if (answer) send({ type: answer })
    else if (state) send({ type: 'frame', frame: { event: 'snapshot', data: state }, sites })
    if (sites.includes(joined) || ownSiteOnly) return
    clearTimeout(joinTimer)
    joinTimer = setTimeout(() => stream?.restart(), joinDelayMs)
  }

  channel.onmessage = ({ data }: MessageEvent<Message>) => {
    if (stopped) return
    if (data.type === 'join') onJoin(data.siteId)
    else if (stream) return // The leader hears the server itself.
    else if (data.type === 'frame') deliver(data.frame, data.sites)
    else if (data.type === 'down') handlers.onDown()
    else handlers.onRefused()
  }

  const { signal } = leaving
  // Without working locks (blocked storage) the tab uses its own connection.
  const failed = () => { if (!signal.aborted) solo() }
  navigator.locks.request(`${siteLock}${siteId}:${crypto.randomUUID()}`, { signal }, () => {
    if (!stopped) send({ type: 'join', siteId })
    return left
  }).catch(failed)
  navigator.locks.request(`${name}:leader`, { signal }, () => {
    lead()
    return left
  }).catch(failed)

  return () => {
    if (stopped) return
    stopped = true
    clearTimeout(joinTimer)
    // Nothing may be sent after this: close everything before the next leader starts.
    stream?.close()
    channel.close()
    leaving.abort()
  }
}
