import type { components } from '@/lib/api.gen'

type Snapshot = components['schemas']['RealtimeStreamSnapshot']
type Delta = components['schemas']['RealtimeStreamDelta']
type Activity = components['schemas']['RealtimeStreamEvent']
type Minute = components['schemas']['RealtimeMinute']

export type FrameEvent = 'snapshot' | 'delta' | 'event' | 'heartbeat'
export type Frame = {
  event: FrameEvent
  data: { v: number; at: string; site_id?: number }
  /** Set on the first snapshot of a site on a connection: what happened before it may have been missed. */
  first?: boolean
}

/** Everything the stream said about one site. */
export type SiteState = Snapshot

const events = new Set<string>(['snapshot', 'delta', 'event', 'heartbeat'])
const frameVersion = 1
/** The most entries of the feed, as in a snapshot. */
const feedSize = 50

/** Reads one server-sent event; undefined for comments, unknown events and unknown versions. */
export function parseFrame(event: string, json: string): Frame | undefined {
  if (!events.has(event)) return undefined
  try {
    const data = JSON.parse(json) as Frame['data'] | null
    return data?.v === frameVersion && typeof data.at === 'string' ? { event: event as FrameEvent, data } : undefined
  } catch {
    return undefined
  }
}

function mergeMinutes(known: Minute[], changed: Minute[]): Minute[] {
  const byMinute = new Map([...known, ...changed].map((item) => [Date.parse(item.minute), item]))
  return [...byMinute].sort(([a], [b]) => a - b).slice(-30).map(([, item]) => item)
}

/** The state after a frame. A delta without the snapshot it builds on is worth nothing. */
export function mergeFrame(state: SiteState | undefined, { event, data }: Frame): SiteState | undefined {
  if (event === 'snapshot') return data as Snapshot
  if (event === 'event' && state?.recent_activity) {
    const { at, items } = data as Activity
    return { ...state, at, recent_activity: [...items, ...state.recent_activity].slice(0, feedSize) }
  }
  if (event !== 'delta' || !state) return state
  const { visitors_per_minute: minutes, ...changed } = data as Delta
  return {
    ...state,
    ...changed,
    ...(minutes ? { visitors_per_minute: mergeMinutes(state.visitors_per_minute ?? [], minutes) } : {}),
  }
}
