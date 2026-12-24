import type { LiveScope } from '../liveConnection'
import { mergeFrame, type Frame, type SiteState } from './frames'
import { openStream, type Stream } from './stream'

/** The server's limit of sites in one stream. */
const maxSites = 50
/** Tabs that open together cause one reconnect, not one each. */
const joinDelayMs = 200
const probeMs = 10_000

export type TabHandlers = {
  /** A frame about this tab's site, or a heartbeat of a stream that includes it. */
  onFrame: (frame: Frame) => void
  onDown: () => void
  /** No live data for now: poll. */
  onRefused: () => void
}

type Message =
  | { type: 'join'; siteId: number }
  | { type: 'frame'; frame: Frame; sites: number[] }
  | { type: 'down' | 'refused' }
  /** The server refuses these sites for good. Their tabs leave; the others go on. */
  | { type: 'denied'; sites: number[] }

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
 * sites are wanted; a crashed tab disappears from the list by itself. It compares them with the
 * sites it asked for whenever a tab joins and whenever a connection opens. Before it reconnects for
 * a new site it asks whether the user may see it, so that a tab without access disturbs no other.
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
  let asked: number[] = []
  let connected = false
  const denied = new Set<number>()
  let answer: 'down' | 'refused' | undefined
  let joinTimer: ReturnType<typeof setTimeout> | undefined
  const states = new Map<number, SiteState>()

  async function wantedSites({ withDenied = false } = {}) {
    const wanted = new Set<number>()
    const { held = [] } = await navigator.locks.query()
    for (const lock of held) {
      if (lock.name?.startsWith(siteLock)) wanted.add(parseInt(lock.name.slice(siteLock.length), 10))
    }
    if (!withDenied) denied.forEach((site) => wanted.delete(site))
    // Sites already asked for come first, so that more than the limit does not cause endless changes.
    return [...new Set([siteId, ...asked.filter((site) => wanted.has(site)), ...wanted])].slice(0, maxSites)
  }

  /** Asks for the sites of new tabs too, except those that the server refuses. */
  async function reconcile() {
    // Without a connection, the next one that opens comes back here.
    if (!connected) return
    const wanted = await wantedSites({ withDenied: true }).catch(() => asked)
    const added = wanted.filter((site) => !asked.includes(site))
    if (stopped || added.length === 0) return
    const refused = await findDenied(added)
    if (stopped) return
    // Access may have come back since a site was refused.
    added.forEach((site) => denied.delete(site))
    deny(refused)
    if (added.some((site) => !refused.includes(site) && !asked.includes(site))) stream?.restart()
  }

  /** Which of these sites the server refuses. HEAD runs its access checks without opening a stream. */
  async function findDenied(sites: number[]) {
    const refused = await Promise.all(sites.map(async (site) => {
      const response = await fetch(`/api/private/realtime/stream?site_id=${site}`, {
        method: 'HEAD', cache: 'no-store', headers: { 'X-Supermetry-Org': String(orgId) }, signal: AbortSignal.timeout(probeMs),
      }).catch(() => undefined)
      return response !== undefined && [400, 403, 404].includes(response.status)
        && response.headers.get('Content-Type') === 'application/problem+json'
    }))
    return sites.filter((_, index) => refused[index])
  }

  function deny(sites: number[]) {
    sites.forEach((site) => denied.add(site))
    if (sites.length > 0) send({ type: 'denied', sites })
  }

  function deliver(frame: Frame, frameSites: number[]) {
    const about = frame.data.site_id
    if (about === undefined ? frameSites.includes(siteId) : about === siteId) handlers.onFrame(frame)
    // The connection no longer includes this site.
    else if (!frameSites.includes(siteId)) handlers.onDown()
  }

  function refuse() {
    connected = false
    states.clear()
    answer = 'refused'
    send({ type: 'refused' })
    handlers.onRefused()
  }

  function down() {
    connected = false
    states.clear()
    answer = 'down'
    send({ type: 'down' })
    handlers.onDown()
  }

  function lead() {
    if (stopped || stream) return
    stream = openStream({
      orgId,
      sites: async () => asked = await wantedSites().catch(() => [siteId]),
      onOpen() {
        connected = true
        states.clear()
        // A tab may have joined while the server took its time to answer.
        void reconcile()
      },
      onFrame(frame) {
        answer = undefined
        const about = frame.data.site_id
        if (about !== undefined) {
          const state = mergeFrame(states.get(about), frame)
          if (state) states.set(about, state)
        }
        send({ type: 'frame', frame, sites: asked })
        deliver(frame, asked)
      },
      onDown: down,
      async onRefused(final) {
        if (!final) {
          refuse()
          return undefined
        }
        // One site that this user may no longer see refuses the whole stream.
        down()
        const sites = asked.length === 1 ? asked : await findDenied(asked)
        if (stopped) return undefined
        deny(sites)
        if (sites.includes(siteId)) {
          giveUp()
          return undefined
        }
        if (sites.length > 0) return 'soon'
        // Refused together, although each site alone is allowed: asking again at once would not help.
        refuse()
        return 'later'
      },
    })
  }

  /** Nothing to expect for this tab's site: poll, and let another tab lead. */
  function giveUp() {
    handlers.onRefused()
    leave()
  }

  function onJoin(joined: number) {
    if (!stream) return
    const state = states.get(joined)
    if (answer) send({ type: answer })
    else if (state) send({ type: 'frame', frame: { event: 'snapshot', data: state }, sites: asked })
    clearTimeout(joinTimer)
    joinTimer = setTimeout(() => void reconcile(), joinDelayMs)
  }

  channel.onmessage = ({ data }: MessageEvent<Message>) => {
    if (stopped) return
    if (data.type === 'join') onJoin(data.siteId)
    else if (stream) return // The leader hears the server itself.
    else if (data.type === 'frame') deliver(data.frame, data.sites)
    else if (data.type === 'denied') { if (data.sites.includes(siteId)) giveUp() }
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

  function leave() {
    if (stopped) return
    stopped = true
    clearTimeout(joinTimer)
    // Nothing may be sent after this: close everything before the next leader starts.
    stream?.close()
    channel.close()
    leaving.abort()
  }
  return leave
}
