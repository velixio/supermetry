import type { QueryClient } from '@tanstack/react-query'

import type { components } from '@/lib/api.gen'

import { accessLost, clockChangeMs, lastPoll, livePageStaleMs, setPageLive, type PollKind } from '../liveConnection'
import { liveSummaryKey, type TimedSummary } from '../liveSummaryKey'
import { realtimePageKey } from '../realtimePageKey'
import { mergeFrame, type Frame, type SiteState } from './frames'

type Page = components['schemas']['RealtimeResponse']

/** What the frames of an older server lack is fetched when something changed, at most this often. */
export const detailsEveryMs = 5_000

/** Lets the frames of one update cause one request. */
const settleMs = 100

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b)

/** The whole page, unless an older server sent the frames or an older tab passed them on. */
function wholePage(state: SiteState): Page | undefined {
  const {
    active_visitors, visitors_last_30m, pageviews_last_30m, top_pages, countries, visitors_per_minute,
    top_entry_pages, top_sources, regions, cities, devices, browsers, operating_systems, events, recent_activity,
  } = state
  if (
    pageviews_last_30m === undefined || !top_pages || !countries || !visitors_per_minute || !top_entry_pages || !top_sources
    || !regions || !cities || !devices || !browsers || !operating_systems || !events || !recent_activity
  ) return undefined
  return {
    active_visitors, visitors_last_30m, pageviews_last_30m, top_pages, countries, visitors_per_minute,
    top_entry_pages, top_sources, regions, cities, devices, browsers, operating_systems, events, recent_activity,
  }
}

/** The fields of a polled query that the stream covers. In anonymous tracking mode that is only the summary. */
function covered(kind: PollKind, state: SiteState): Partial<Page> {
  const { active_visitors, visitors_last_30m, pageviews_last_30m, top_pages, countries, visitors_per_minute } = state
  const summary = { active_visitors, visitors_last_30m }
  if (kind === 'summary') return summary
  const whole = wholePage(state)
  if (whole) return whole
  if (!top_pages || !countries || !visitors_per_minute || pageviews_last_30m === undefined) return summary
  return { ...summary, pageviews_last_30m, top_pages, countries, visitors_per_minute }
}

/**
 * Writes the frames of one site into the two queries that otherwise poll. Every other query, such
 * as the statistics with filters and date ranges, is left alone and keeps its own timer.
 */
export function createBridge(client: QueryClient, siteId: number) {
  let state: SiteState | undefined
  // Unlike performance.now(), the wall clock keeps running while the computer sleeps.
  let wallOffset = Infinity
  const stale = (value: { at: string }) => Date.now() - (Date.parse(value.at) + wallOffset) >= livePageStaleMs
  // Only changes since waking can be applied on top of the outstanding page answer.
  let pending: Frame[] | undefined
  // The least difference seen between this tab's clock and the server's time in a frame, which is
  // the clocks' difference plus the shortest delay. So receivedAt() is never before the real time
  // of a frame, and a frame that it places before a poll is certainly older than the answer.
  let offset = Infinity
  // Whether the page lacks something that only a full answer brings.
  let owed = false
  let detailsTimer: ReturnType<typeof setTimeout> | undefined

  // The server cuts its times to a millisecond.
  const receivedAt = (at: string) => Date.parse(at) + 1 + offset
  const pageKey = realtimePageKey(siteId)
  const pageQuery = () => client.getQueryCache().find({ queryKey: pageKey, exact: true })

  function refreshDetails() {
    clearTimeout(detailsTimer)
    const query = pageQuery()
    // Still owed when the page is opened, or when the tab is shown again: the next frame asks for it.
    if (!query?.isActive() || document.hidden) return
    const { dataUpdatedAt, errorUpdatedAt, fetchStatus } = query.state
    const next = Math.max(dataUpdatedAt, errorUpdatedAt) + detailsEveryMs - Date.now()
    detailsTimer = setTimeout(() => {
      // A request under way may have started before the change.
      if (query.state.fetchStatus === 'fetching' || document.hidden) return refreshDetails()
      owed = false
      if (state && wholePage(state) && query.state.status === 'success') return
      void client.refetchQueries({ queryKey: pageKey, exact: true, type: 'active' }).then(() => {
        if (!state || query.state.status !== 'error') return
        owed = true
        refreshDetails()
      })
    }, Math.max(next, fetchStatus === 'fetching' ? 1_000 : settleMs))
  }

  return {
    /** Returns whether the state of the site is known, so that the tab can rely on the stream. */
    apply(frame: Frame): boolean {
      offset = Math.min(offset, performance.now() - Date.parse(frame.data.at))
      const previous = state
      const next = mergeFrame(previous, frame)
      if (!next) return false
      const behind = previous ? Date.parse(previous.at) - Date.parse(next.at) : 0
      // Only possible right after another tab took over: a late frame of the previous leader.
      if (previous && behind > 0 && behind < clockChangeMs) return !stale(previous)
      if (behind > 0) offset = performance.now() - Date.parse(frame.data.at)
      const delay = Date.now() - Date.parse(frame.data.at)
      wallOffset = behind > 0 ? delay : Math.min(wallOffset, delay)
      // A snapshot can start over after the tab clock jumps forward. Late changes from before
      // sleep must neither move the baseline nor postpone polling.
      if (stale(frame.data)) {
        if (frame.event !== 'snapshot') return false
        wallOffset = delay
      }
      // A timely heartbeat keeps the connection alive without refreshing old data.
      if (next === previous && stale(next)) return !accessLost(siteId)
      const query = pageQuery()
      const whole = wholePage(next) !== undefined
      // Without the whole page in the frames it is fetched once after every connection: what happened
      // before it was not reported.
      // Else only a first answer that is missing: it can still fail, and the next frame can be far away.
      if (whole) owed = query !== undefined && query.state.status !== 'success'
      else if (!previous || frame.first || frame.event === 'event' || query?.state.status === 'error') owed = true
      if (frame.event === 'snapshot' || query?.state.fetchStatus !== 'fetching') pending = undefined
      else if (next !== previous) {
        if (previous && stale(previous)) pending = []
        pending?.push(frame)
      }
      state = next
      // Polling finds out when the user may see the site again.
      if (accessLost(siteId)) {
        setPageLive(undefined)
        return false
      }
      setPageLive(whole ? siteId : undefined)
      const summaryKey = liveSummaryKey(siteId)
      const knownAt = client.getQueryData<TimedSummary>(summaryKey)?.at
      const at = Date.parse(state.at)
      const newer = knownAt === undefined
        ? receivedAt(state.at) >= lastPoll('summary', siteId)
        : at >= knownAt || knownAt - at >= clockChangeMs
      if (newer) {
        client.setQueryData(summaryKey, { ...covered('summary', state), at })
      }
      const page = client.getQueryData<Page>(pageKey)
      if (page && receivedAt(state.at) >= lastPoll('page', siteId)) {
        if (!whole) {
          const known: Partial<Page> = previous ? covered('page', previous) : page
          const { visitors_per_minute: _minutes, ...counts } = covered('page', state)
          owed ||= Object.entries(counts).some(([field, value]) => !same(value, known[field as keyof Page]))
        }
        // Keep the age of the last full answer, or the fields the stream lacks would pass for fresh.
        const updatedAt = whole ? undefined : client.getQueryState(pageKey)?.dataUpdatedAt
        client.setQueryData<Page>(pageKey, { ...page, ...covered('page', state) }, { updatedAt })
      }
      if (owed) refreshDetails()
      else clearTimeout(detailsTimer)
      return true
    },
    /** Puts what arrived while a poll was under way over its answer. */
    overlay<T extends object>(kind: PollKind, site: number, data: T, requestedAt: number): T {
      if (site !== siteId || !state) return data
      if (stale(state) || (kind === 'page' && pending)) {
        // An older stream must still lack the fields it cannot keep up to date.
        const fields = covered(kind, state)
        const fresh = Object.fromEntries(Object.entries(data).filter(([key]) => key in fields))
        state = { ...state, ...fresh }
        if (kind === 'page' && pending) {
          for (const frame of pending) {
            if (receivedAt(frame.data.at) >= requestedAt) state = mergeFrame(state, frame)!
          }
          pending = undefined
          return { ...data, ...covered(kind, state) }
        }
        return data
      }
      // Timestamped polls compare directly with the cached counts in pollSummary.
      if (kind === 'summary' && 'at' in data) return data
      return receivedAt(state.at) >= requestedAt ? { ...data, ...covered(kind, state) } : data
    },
    /** Forgets the stream's state, which goes stale without a connection. */
    reset() {
      state = undefined
      setPageLive(undefined)
      offset = Infinity
      wallOffset = Infinity
      pending = undefined
      clearTimeout(detailsTimer)
    },
    /** Fetches both queries now instead of after a full interval. */
    poll() {
      for (const queryKey of [pageKey, liveSummaryKey(siteId)]) {
        void client.refetchQueries({ queryKey, exact: true, type: 'active' }, { cancelRefetch: false })
      }
    },
  }
}
