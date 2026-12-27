import { useEffect, useSyncExternalStore } from 'react'
import { useQueryClient } from '@tanstack/react-query'

// This file is in the initial bundle: it holds only what the polling hooks need.
// The stream client is in ./engine and loads on demand.

/** connecting: not live yet; reconnecting: was live, back within seconds; polling: the stream is down or refused. */
export type LiveState = 'connecting' | 'live' | 'reconnecting' | 'polling'
/** The two polled queries that frames also update. */
export type PollKind = 'summary' | 'page'
export type LiveScope = {
  userId: number
  /** Differs between a user's own session and each session of an administrator signed in as that user. */
  session: string
  orgId: number
  siteId: number
}
type Overlay = <T extends object>(kind: PollKind, siteId: number, data: T, requestedAt: number) => T

let state: LiveState = 'connecting'
let overlay: Overlay | undefined
const listeners = new Set<() => void>()
const polls = new Map<string, number>()
/** Sites whose data the server refused, with the start of that request. */
const refusals = new Map<number, number>()

export function setLiveState(next: LiveState) {
  if (state === next) return
  state = next
  listeners.forEach((listener) => listener())
}

/** Matches SnapshotInterval in internal/realtime/hub.go, with room for delivery before a refetch. */
/** A server clock that was set back by more than this is followed, not taken for a late frame or answer. */
export const clockChangeMs = 60_000
export const snapshotEveryMs = 30_000
export const livePageStaleMs = snapshotEveryMs + 5_000

/** The site whose page the frames keep fresh in full. */
let livePage: number | undefined
export function setPageLive(siteId: number | undefined) { livePage = siteId }
/** Whether opening the page or coming back to it needs no request. */
export const pageIsLive = (siteId: number) => livePage === siteId

export function setOverlay(next: Overlay | undefined) { overlay = next }

/** When the request of the newest finished poll started (performance.now()), or -Infinity. */
export const lastPoll = (kind: PollKind, siteId: number) => polls.get(`${kind}:${siteId}`) ?? -Infinity

/**
 * Call with every polled answer before it enters the cache. It keeps the fields for which a frame
 * arrived while the request ran, and lets the stream client recognise frames older than this answer.
 */
export function settlePoll<T extends object>(kind: PollKind, siteId: number, data: T, requestedAt: number): T {
  polls.set(`${kind}:${siteId}`, Math.max(lastPoll(kind, siteId), requestedAt))
  if (requestedAt >= (refusals.get(siteId) ?? Infinity)) refusals.delete(siteId)
  return overlay ? overlay(kind, siteId, data, requestedAt) : data
}

/** Call with the status of every polled answer that is an error. */
export function refusePoll(siteId: number, status: number, requestedAt: number) {
  if ([401, 403, 404].includes(status)) refusals.set(siteId, requestedAt)
}

/** Whether the user may no longer see the site: frames still on their way must not show it again. */
export const accessLost = (siteId: number) => refusals.has(siteId)

const subscribe = (listener: () => void) => {
  listeners.add(listener)
  return () => { listeners.delete(listener) }
}

export const useLiveState = () => useSyncExternalStore(subscribe, () => state)

/** Whether the timers of the polled queries should run. */
export function usePollingNeeded() {
  const current = useLiveState()
  return current === 'connecting' || current === 'polling'
}

/** Keeps the live data of one site fresh from the stream while mounted. */
export function useLiveStream(scope: LiveScope | undefined) {
  const client = useQueryClient()
  const { userId, session, orgId, siteId } = scope ?? {}
  useEffect(() => {
    if (userId === undefined || session === undefined || orgId === undefined || siteId === undefined) return
    let ended = false
    let stop: (() => void) | undefined
    import('./engine')
      .then(({ startLive }) => { if (!ended) stop = startLive(client, { userId, session, orgId, siteId }) })
      .catch(() => { if (!ended) setLiveState('polling') })
    return () => {
      ended = true
      stop?.()
      setLiveState('connecting')
    }
  }, [client, userId, session, orgId, siteId])
}
