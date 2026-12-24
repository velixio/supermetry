import { useSyncExternalStore, type ReactNode } from 'react'
import type { QueryClient } from '@tanstack/react-query'
import { Button } from '@/components/ui/button'
import { queryClient } from './queryClient'
import { shell } from '@/messages/shell'

type Status = 'active' | 'pending' | 'failed' | 'leaving'
const signalKey = 'supermetry-session-change'
/** In localStorage: a new value for each deliberate logout in this browser. */
const logoutKey = 'supermetry-logout'
/** In sessionStorage: the latest logout before this tab was last known to be signed in. */
const knownLogoutKey = 'supermetry-known-logout'
const aborted = () => new DOMException('Session changed', 'AbortError')

type Dependencies = {
  client: QueryClient
  fetch: typeof globalThis.fetch
  origin: string
  cookie: () => string
  replace: (url: string) => void
  broadcast: () => void
  /** Notes a deliberate logout for tabs that cannot hear the broadcast, because they are just loading. */
  markLogout?: () => void
  /** True if another tab has logged out since this tab was signed in. If not, notes that for the next page. */
  loggedOutElsewhere?: () => boolean
  /** The latest logout in this browser. */
  latestLogout?: () => string
  /** The server knew the session of this tab after the given logout. */
  signedInAfter?: (logout: string) => void
}

// A separate controller makes lifecycle and late-response behavior testable without navigation.
export function createSessionLifecycle(deps: Dependencies) {
  let status: Status = 'active'
  let epoch = 0
  let pending: Promise<void> | undefined
  const controllers = new Set<AbortController>()
  const listeners = new Set<() => void>()
  const tasks = new Set<() => void>()
  const setStatus = (next: Status) => {
    status = next
    listeners.forEach((listener) => listener())
  }
  const getStatus = () => status
  const clear = () => {
    epoch++
    controllers.forEach((controller) => controller.abort())
    controllers.clear()
    tasks.forEach((cancel) => cancel())
    tasks.clear()
    void deps.client.cancelQueries()
    deps.client.clear()
  }
  const leave = (url = '/login') => {
    setStatus('leaving')
    clear()
    deps.replace(url)
  }
  const guardedFetch: typeof globalThis.fetch = async (input, init) => {
    const url = new URL(input instanceof Request ? input.url : String(input), deps.origin)
    if (url.origin !== deps.origin || !url.pathname.startsWith('/api/private/')) {
      return deps.fetch(input, init)
    }
    if (status !== 'active') throw aborted()
    const started = epoch
    const controller = new AbortController()
    const originalSignal = init?.signal ?? (input instanceof Request ? input.signal : undefined)
    // A stream is never decoded as a whole, so its end is an abort.
    const abort = () => { controller.abort(); controllers.delete(controller) }
    if (originalSignal?.aborted) abort()
    originalSignal?.addEventListener('abort', abort, { once: true })
    controllers.add(controller)
    // Read before the request: a logout that comes while it runs is a new one, even if the answer still says signed in.
    const logout = url.pathname === '/api/private/me' ? deps.latestLogout?.() : undefined
    const check = () => { if (started !== epoch || controller.signal.aborted) throw aborted() }
    const release = () => {
      controllers.delete(controller)
      originalSignal?.removeEventListener('abort', abort)
    }
    try {
      const response = await deps.fetch(input, { ...init, signal: controller.signal })
      check()
      if (logout !== undefined && response.ok) deps.signedInAfter?.(logout)
      if (!response.body) release()
      // Check after body decoding too: headers may arrive before an account changes.
      const guardResponse = (value: Response): Response => new Proxy(value, {
        get(target, property) {
          if (property === 'clone') return () => guardResponse(target.clone())
          const member = Reflect.get(target, property, target)
          if (typeof member !== 'function') return member
          if (['json', 'text', 'blob', 'arrayBuffer', 'formData', 'bytes'].includes(String(property))) {
            return async (...args: unknown[]) => {
              try {
                check()
                const body = await member.apply(target, args)
                check()
                return body
              } finally { release() }
            }
          }
          return member.bind(target)
        },
      })
      return guardResponse(response)
    } catch (error) {
      release()
      throw error
    }
  }
  return {
    fetch: guardedFetch,
    registerPrivateTask(cancel: () => void) {
      if (status !== 'active') throw aborted()
      tasks.add(cancel)
      return () => { tasks.delete(cancel) }
    },
    subscribe(listener: () => void) { listeners.add(listener); return () => { listeners.delete(listener) } },
    getStatus,
    /** Signs out, then opens `url` (the sign-in page by default). */
    requestLogout(url = '/login'): Promise<void> {
      if (pending) return pending
      if (status === 'leaving') return Promise.resolve()
      setStatus('pending')
      clear()
      pending = (async () => {
        try {
          const raw = deps.cookie().split(';').map((part) => part.trim()).find((part) => part.startsWith('supermetry_csrf='))?.slice('supermetry_csrf='.length)
          let token: string | undefined
          try { token = raw ? decodeURIComponent(raw) : undefined } catch { /* Server rejects missing CSRF. */ }
          const response = await deps.fetch('/api/private/auth/logout', {
            method: 'POST', credentials: 'same-origin', redirect: 'error', signal: AbortSignal.timeout(15_000),
            headers: token ? { 'X-CSRF-Token': token } : {},
          })
          if (response.status !== 204) throw new Error('Logout was not confirmed')
          deps.markLogout?.()
          deps.broadcast()
          leave(url)
        } catch {
          if (getStatus() !== 'leaving') setStatus('failed')
        } finally { pending = undefined }
      })()
      return pending
    },
    returnToApp() { if (status === 'failed') { clear(); setStatus('active') } },
    resetAfterLogin() { clear(); deps.broadcast(); setStatus('active') },
    sessionChanged: () => leave(),
    /**
     * The server no longer knows the session: signs in again at `url`, which leads back to this page. A deliberate
     * logout wins, whichever comes first: the next person must not land on a page of the previous one.
     */
    sessionExpired(url = '/login') {
      if (status !== 'active') return
      leave(deps.loggedOutElsewhere?.() ? '/login' : url)
    },
  }
}

let lifecycle: ReturnType<typeof createSessionLifecycle> | undefined
export function installSessionLifecycle() {
  if (lifecycle) return
  const nativeFetch = globalThis.fetch.bind(globalThis)
  let channel: BroadcastChannel | undefined
  try { channel = new BroadcastChannel(signalKey) } catch { /* Storage events remain available. */ }
  const logouts = watchLogouts(window)
  lifecycle = createSessionLifecycle({
    client: queryClient, fetch: nativeFetch, origin: window.location.origin,
    cookie: () => document.cookie,
    replace: (url) => window.location.replace(url),
    broadcast: () => {
      try { channel?.postMessage('changed') } catch { /* Storage events remain available. */ }
      try { localStorage.setItem(signalKey, crypto.randomUUID()) } catch { /* Storage may be disabled. */ }
    },
    markLogout: logouts.mark,
    loggedOutElsewhere: logouts.elsewhere,
    latestLogout: logouts.latest,
    signedInAfter: logouts.signedInAfter,
  })
  globalThis.fetch = lifecycle.fetch
  watchSessionChanges(window, () => lifecycle?.sessionChanged(), channel)
  // After the listeners are in place, so that no logout falls in between.
  if (logouts.missed()) lifecycle.sessionChanged()
}

/**
 * Finds a logout in another tab that sent its message while no page of this tab listened: while an app page loaded, or
 * on the way from an expired page to the sign-in page.
 */
export function watchLogouts(target: Window) {
  const read = () => { try { return target.localStorage.getItem(logoutKey) ?? '' } catch { return '' } }
  const remember = (logout: string) => {
    try { target.sessionStorage.setItem(knownLogoutKey, logout) } catch { /* Storage may be disabled. */ }
  }
  let known: string | null = null
  try {
    known = target.sessionStorage.getItem(knownLogoutKey)
    // Once only: a later visit of the sign-in page has nothing to do with it.
    if (target.location.pathname === '/login') target.sessionStorage.removeItem(knownLogoutKey)
  } catch { /* Storage may be disabled. */ }
  // A tab that was never signed in can only tell the logouts after its page loaded.
  let before = known ?? read()
  return {
    mark() { try { target.localStorage.setItem(logoutKey, crypto.randomUUID()) } catch { /* Storage may be disabled. */ } },
    elsewhere(): boolean {
      if (read() !== before) return true
      remember(before)
      return false
    },
    latest: read,
    signedInAfter(logout: string) {
      before = logout
      remember(logout)
    },
    missed: () => known !== null && target.location.pathname === '/login' && new URLSearchParams(target.location.search).has('next') && read() !== known,
  }
}

export function watchSessionChanges(target: Window, changed: () => void, channel?: BroadcastChannel) {
  const storage = (event: StorageEvent) => {
    if (event.key === signalKey && event.newValue) changed()
  }
  // Re-bootstrap restored pages rather than display a frozen old account.
  const pageshow = (event: PageTransitionEvent) => { if (event.persisted) changed() }
  channel?.addEventListener('message', changed)
  target.addEventListener('storage', storage)
  target.addEventListener('pageshow', pageshow)
  return () => {
    channel?.removeEventListener('message', changed)
    target.removeEventListener('storage', storage)
    target.removeEventListener('pageshow', pageshow)
  }
}

export function registerPrivateTask(cancel: () => void) {
  installSessionLifecycle()
  return lifecycle!.registerPrivateTask(cancel)
}

export function requestLogout(url?: string) {
  installSessionLifecycle()
  return lifecycle!.requestLogout(url)
}
export function expireSession(url = '/login') {
  installSessionLifecycle()
  lifecycle!.sessionExpired(url)
}
export function resetAfterLogin() {
  installSessionLifecycle()
  lifecycle!.resetAfterLogin()
}
const noopSubscribe = () => () => undefined
const activeStatus = (): Status => 'active'
export function SessionBoundary({ children, session = lifecycle }: { children: ReactNode; session?: ReturnType<typeof createSessionLifecycle> }) {
  const status = useSyncExternalStore(session?.subscribe ?? noopSubscribe, session?.getStatus ?? activeStatus)
  if (status === 'active') return children
  const t = shell.session
  return (
    <main className="grid min-h-dvh place-items-center bg-background px-5 text-foreground">
      <section className="flex max-w-sm flex-col gap-4" aria-live="polite">
        <h1 className="text-xl font-semibold">{status === 'failed' ? t.logoutFailedTitle : t.loggingOut}</h1>
        {status === 'failed' ? <>
          <p className="text-sm text-muted-foreground">{t.logoutFailedBody}</p>
          <Button autoFocus onClick={() => void session?.requestLogout()}>{t.retryLogout}</Button>
          <Button variant="outline" onClick={() => session?.returnToApp()}>{t.returnToApp}</Button>
        </> : <p className="text-sm text-muted-foreground">{t.closing}</p>}
      </section>
    </main>
  )
}
