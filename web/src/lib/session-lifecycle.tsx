import { useSyncExternalStore, type ReactNode } from 'react'
import type { QueryClient } from '@tanstack/react-query'
import { Button } from '@/components/ui/button'
import { queryClient } from './queryClient'
import { SessionCover } from './SessionCover'
import { shell } from '@/messages/shell'

type Status = 'active' | 'pending' | 'failed' | 'leaving'
const signalKey = 'supermetry-session-change'
// Not on the channel above: versions up to 0.1.38 leave the page at every message there, whatever it says.
const loadedKey = 'supermetry-page-loaded'
/** How long a page may wait for the server to say who signed in. */
const askMs = 5_000
/**
 * A sign-in ends the session that the browser had before the new cookies reach it. Meanwhile the answer is 401, never
 * the one for the old session, so a second question after this time is only there to not leave the page for nothing.
 */
const againMs = 250
/** Requests that only read, although they are sent with POST. A write must never be in this list: reads may be sent twice. */
const readingPosts = /^\/api\/private\/(?:(?:query|heatmaps\/query|vitals\/query|funnels\/query|journeys\/query|retention\/query)|sites\/\d+\/(?:obs\/metrics\/query|cohorts\/evaluate))$/
const pause = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms))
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

/** The server sets a new one of these with every session, so it tells whether the session is still the same. */
const csrfCookie = (cookies: string) => cookies.split(';').map((part) => part.trim()).find((part) => part.startsWith('supermetry_csrf='))?.slice('supermetry_csrf='.length)

/** Who an answer of /me is about. An administrator signed in as somebody is not that person. */
function personOf(me: unknown): string | undefined {
  const { user, impersonated_by_email: admin, impersonation_expires_at: until } = (me ?? {}) as { user?: { id?: unknown }; impersonated_by_email?: unknown; impersonation_expires_at?: unknown }
  return user?.id === undefined ? undefined : JSON.stringify([user.id, admin ?? null, until ?? null])
}

/** What /me says, or undefined if that cannot be read: cut off, or the page of a proxy. */
const readMe = async (response: Response): Promise<{ about?: string } | undefined> => {
  try { return { about: personOf(await response.json()) } } catch { return undefined }
}

// A separate controller makes lifecycle and late-response behavior testable without navigation.
export function createSessionLifecycle(deps: Dependencies) {
  let status: Status = 'active'
  let epoch = 0
  let pending: Promise<void> | undefined
  // The session whose data this page shows, and the person it was opened for. Kept in memory only.
  let shown: string | undefined
  let person: string | undefined
  let asking: Promise<boolean> | undefined
  const controllers = new Set<AbortController>()
  const listeners = new Set<() => void>()
  const tasks = new Set<() => void>()
  const notify = () => listeners.forEach((listener) => listener())
  const setStatus = (next: Status) => {
    status = next
    notify()
  }
  const getStatus = () => status
  const clear = () => {
    epoch++
    shown = person = undefined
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
  /**
   * Whether the page may go on at once. If somebody signed in after it was loaded, it must neither show the
   * previous person nor send their input to the new account, so it asks who that was and leaves unless it was
   * the same person. No cookie is a sign-out, which the server answers.
   */
  const checkSession = () => {
    const current = csrfCookie(deps.cookie())
    if (status !== 'active' || !shown || !current || current === shown) return true
    void askWho()
    return false
  }
  /** Resolves to whether the page stays, because the same person signed in again. The page is covered until then. */
  const askWho = () => {
    if (asking) return asking
    const answer = ask().finally(() => { asking = undefined; notify() })
    asking = answer
    notify()
    return answer
  }
  const ask = async () => {
    const current = csrfCookie(deps.cookie())
    const logout = deps.latestLogout?.()
    const started = epoch
    const gone = () => status !== 'active' || started !== epoch
    let now: string | undefined
    if (person) {
      try {
        const signal = AbortSignal.timeout(askMs)
        const question = () => deps.fetch('/api/private/me', { credentials: 'same-origin', cache: 'no-store', headers: { Accept: 'application/json' }, signal })
        const answer = async () => {
          const response = await question()
          if (response.ok) return readMe(response)
          return response.status === 401 || response.status >= 500 ? undefined : {}
        }
        let known = await answer()
        if (!known) {
          await pause(againMs)
          if (gone()) return false
          known = await answer()
        }
        now = known?.about
      } catch { /* Not known who it is, so the page leaves. */ }
    }
    if (gone()) return false
    if (person && now === person && csrfCookie(deps.cookie()) === current) {
      shown = current
      if (logout !== undefined) deps.signedInAfter?.(logout)
      return true
    }
    leave()
    return false
  }
  /** A request that waited for the question was made with the token of the session before. */
  const withToken = (input: RequestInfo | URL, init?: RequestInit): RequestInit | undefined => {
    const headers = new Headers(init?.headers ?? (input instanceof Request ? input.headers : undefined))
    if (!shown || !headers.has('X-CSRF-Token')) return init
    // The confirmed session's, not the cookie's: if that has changed once more, the server refuses the write.
    try { headers.set('X-CSRF-Token', decodeURIComponent(shown)) } catch { return init }
    return { ...init, headers }
  }
  const guardedFetch: typeof globalThis.fetch = (input, init) => send(input, init, true)
  const send = async (input: RequestInfo | URL, init: RequestInit | undefined, mayRepeat: boolean): Promise<Response> => {
    const url = new URL(input instanceof Request ? input.url : String(input), deps.origin)
    if (url.origin !== deps.origin || !url.pathname.startsWith('/api/private/')) {
      return deps.fetch(input, init)
    }
    const method = (init?.method ?? (input instanceof Request ? input.method : 'GET')).toUpperCase()
    const read = ['GET', 'HEAD'].includes(method) || (method === 'POST' && readingPosts.test(url.pathname))
    // The body of a Request can be sent only once, so a second request gets its text. Not with
    // clone(): after it, Chromium no longer shows the body to developer tools and browser tests.
    let spare = input
    if (read && mayRepeat && method === 'POST' && input instanceof Request) {
      const before = epoch
      const body = await input.text()
      if (before !== epoch) throw aborted()
      // Without a body there is nothing to add, and an empty one would get a Content-Type.
      const added = input.bodyUsed ? { method, body } : { method }
      const withBody = () => new Request(input, added)
      spare = withBody()
      input = withBody()
    }
    if (status !== 'active' || !(checkSession() || await askWho())) throw aborted()
    const started = epoch
    const session = shown ?? csrfCookie(deps.cookie())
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
    /** Whether somebody signed in since the request began. A read may then be about either session, so it is dropped. */
    const changed = () => {
      const current = csrfCookie(deps.cookie())
      return shown !== undefined && current !== undefined && current !== session
    }
    const release = () => {
      controllers.delete(controller)
      originalSignal?.removeEventListener('abort', abort)
    }
    const repeat = () => {
      release()
      if (!mayRepeat) throw aborted()
      return send(spare, init, false)
    }
    try {
      const response = await deps.fetch(input, { ...withToken(input, init), signal: controller.signal })
      check()
      if (read && response.ok && url.pathname === '/api/private/me') {
        const me = await readMe(response.clone())
        check()
        if (!me) {
          // It says nothing about who is signed in, so it neither confirms the page nor ends it.
          void response.body?.cancel().catch(() => undefined)
          if (mayRepeat) return await repeat()
          throw new TypeError('The answer about the account could not be read')
        }
        if (!shown) [shown, person] = [session, me.about]
        else if (me.about !== person) leave()
        if (status === 'active' && logout !== undefined) deps.signedInAfter?.(logout)
        if (status !== 'active' || !(checkSession() || await askWho())) throw aborted()
      }
      if (read && shown && response.status === 401 && mayRepeat && !changed()) {
        // Sent with a session that a sign-in in another tab has just ended, perhaps. See againMs.
        await pause(againMs)
        check()
      }
      if (read && changed()) {
        void response.body?.cancel().catch(() => undefined)
        return await repeat()
      }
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
                if (!read || !target.ok || !changed()) return body
                const again = await repeat()
                if (!again.ok) throw aborted()
                return await (Reflect.get(again, property, again) as (...args: unknown[]) => unknown)(...args)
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
    /** Calls `cancel` when the page leaves. Work that does not use fetch waits for sessionKnown before it sends anything. */
    registerPrivateTask(cancel: () => void) {
      checkSession()
      if (status !== 'active') throw aborted()
      tasks.add(cancel)
      return () => { tasks.delete(cancel) }
    },
    /** While the page asks who signed in: resolves to whether it stays. Otherwise undefined. */
    sessionKnown(): Promise<boolean> | undefined {
      checkSession()
      return status === 'active' ? asking : undefined
    },
    getCovered: () => status === 'active' && asking !== undefined,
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
          const raw = csrfCookie(deps.cookie())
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
    /** Another tab signed in or out. */
    sessionReplaced() {
      // With the cookie of the session it shows, the page has nothing to do: it has already asked.
      if (status !== 'active' || !shown || !csrfCookie(deps.cookie())) leave()
      else checkSession()
    },
    checkSession,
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
  let loaded: BroadcastChannel | undefined
  try {
    channel = new BroadcastChannel(signalKey)
    loaded = new BroadcastChannel(loadedKey)
  } catch { /* Storage events remain available. */ }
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
  watchSessionChanges(window, () => lifecycle?.sessionReplaced(), channel, () => lifecycle?.checkSession(), loaded, () => lifecycle?.sessionChanged())
  // A provider ends a sign-in with a new page, whichever it is. The message says nothing about the
  // session: each tab looks by itself whether its own is still the current one.
  try { loaded?.postMessage('loaded') } catch { /* Tabs also look when they come to the front and before a request. */ }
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

export function watchSessionChanges(target: Window, changed: () => void, channel?: BroadcastChannel, check: () => void = () => {}, loaded?: BroadcastChannel, restored = changed) {
  const storage = (event: StorageEvent) => {
    if (event.key === signalKey && event.newValue) changed()
  }
  // Re-bootstrap restored pages rather than display a frozen old account.
  const pageshow = (event: PageTransitionEvent) => { if (event.persisted) restored() }
  const visible = () => { if (target.document.visibilityState === 'visible') check() }
  channel?.addEventListener('message', changed)
  loaded?.addEventListener('message', check)
  target.addEventListener('focus', check)
  target.document.addEventListener('visibilitychange', visible)
  target.addEventListener('storage', storage)
  target.addEventListener('pageshow', pageshow)
  return () => {
    channel?.removeEventListener('message', changed)
    loaded?.removeEventListener('message', check)
    target.removeEventListener('focus', check)
    target.document.removeEventListener('visibilitychange', visible)
    target.removeEventListener('storage', storage)
    target.removeEventListener('pageshow', pageshow)
  }
}

export function registerPrivateTask(cancel: () => void) {
  installSessionLifecycle()
  return lifecycle!.registerPrivateTask(cancel)
}

/** For work that does not use fetch. See createSessionLifecycle. */
export const sessionKnown = () => lifecycle?.sessionKnown()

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
const notCovered = () => false
export function SessionBoundary({ children, session = lifecycle }: { children: ReactNode; session?: ReturnType<typeof createSessionLifecycle> }) {
  const status = useSyncExternalStore(session?.subscribe ?? noopSubscribe, session?.getStatus ?? activeStatus)
  const covered = useSyncExternalStore(session?.subscribe ?? noopSubscribe, session?.getCovered ?? notCovered)
  if (status === 'active') return <>{children}{covered ? <SessionCover /> : null}</>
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
