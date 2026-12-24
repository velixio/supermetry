import type { QueryClient } from '@tanstack/react-query'

import { registerPrivateTask } from '@/lib/session-lifecycle'

import { accessLost, setLiveState, setOverlay, type LiveScope } from '../liveConnection'
import { createBridge } from './bridge'
import type { Frame } from './frames'
import { canShare, joinStream } from './shared'

/** An ordinary reconnect takes up to 5 s and is not worth telling. */
const quietMs = 6_000
export const pollAfterMs = 10_000
const heartbeatMs = 15_000
export const pauseAfterMs = 60_000
/**
 * Without HTTPS there are no Web Locks and no HTTP/2: every tab has its own connection, and a browser
 * opens only six to a server. Hidden tabs give theirs back sooner, or a few tabs block all requests.
 */
export const pauseAloneAfterMs = 10_000

/** Feeds the live data of one site from the stream until stopped, and turns polling on and off. */
export function startLive(client: QueryClient, scope: LiveScope): () => void {
  const bridge = createBridge(client, scope.siteId)
  let leave: (() => void) | undefined
  let phase: 'connecting' | 'live' | 'down' | 'polling' = 'connecting'
  const timers = new Set<ReturnType<typeof setTimeout>>()
  let hiddenTimer: ReturnType<typeof setTimeout> | undefined

  const clearTimers = () => { timers.forEach(clearTimeout); timers.clear() }
  const later = (run: () => void, ms: number) => timers.add(setTimeout(run, ms))

  function poll() {
    bridge.reset()
    startPolling()
  }

  function startPolling() {
    clearTimers()
    if (phase === 'polling') return
    // While connecting, polling never stopped.
    if (phase !== 'connecting') bridge.poll()
    phase = 'polling'
    setLiveState('polling')
  }

  function onFrame(frame: Frame) {
    if (!bridge.apply(frame)) {
      // The connection stays, and the state it needs once polling succeeds again.
      if (accessLost(scope.siteId)) startPolling()
      return
    }
    clearTimers()
    later(poll, heartbeatMs + pollAfterMs)
    phase = 'live'
    setLiveState('live')
  }

  function onDown() {
    bridge.reset()
    if (phase !== 'live') return
    phase = 'down'
    clearTimers()
    later(() => setLiveState('reconnecting'), quietMs)
    later(poll, pollAfterMs)
  }

  function resume() {
    clearTimeout(hiddenTimer)
    if (leave) return
    phase = 'connecting'
    later(poll, pollAfterMs)
    leave = joinStream(scope, { onFrame, onDown, onRefused: poll })
  }

  function pause() {
    clearTimeout(hiddenTimer)
    clearTimers()
    leave?.()
    leave = undefined
    bridge.reset()
    setLiveState('connecting')
  }

  // A tab opened in the background connects when it is first shown.
  function onVisibility() {
    clearTimeout(hiddenTimer)
    if (!document.hidden) resume()
    else if (leave) hiddenTimer = setTimeout(pause, canShare() ? pauseAfterMs : pauseAloneAfterMs)
  }

  // Signing out clears the cache; the stream must not fill it again. Throws once that has begun.
  const unregister = registerPrivateTask(stop)
  function stop() {
    document.removeEventListener('visibilitychange', onVisibility)
    pause()
    setOverlay(undefined)
    unregister()
  }
  setOverlay(bridge.overlay)
  document.addEventListener('visibilitychange', onVisibility)
  if (!document.hidden) resume()
  return stop
}
