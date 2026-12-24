import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it, vi } from 'vitest'
import { createSessionLifecycle, watchLogouts } from './session-lifecycle'

function setup(fetch = vi.fn<typeof globalThis.fetch>().mockResolvedValue(new Response(null, { status: 204 }))) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['me'], { id: 'previous' })
  const replace = vi.fn()
  const broadcast = vi.fn()
  const session = createSessionLifecycle({ client, fetch, origin: 'http://localhost', cookie: () => 'supermetry_csrf=csrf%20value', replace, broadcast })
  return { session, client, fetch, replace, broadcast }
}

describe('session lifecycle', () => {
  it('deduplicates logout, sends CSRF, clears queries and mutations, and replaces login', async () => {
    let resolve!: (value: Response) => void
    const fetch = vi.fn<typeof globalThis.fetch>(() => new Promise((done) => { resolve = done }))
    const { session, client, replace, broadcast } = setup(fetch)
    client.getMutationCache().build(client, { mutationKey: ['private-edit'] })
    const first = session.requestLogout()
    expect(session.requestLogout()).toBe(first)
    expect(session.getStatus()).toBe('pending')
    expect(client.getQueryCache().getAll()).toHaveLength(0)
    expect(client.getMutationCache().getAll()).toHaveLength(0)
    expect(fetch).toHaveBeenCalledExactlyOnceWith('/api/private/auth/logout', { method: 'POST', credentials: 'same-origin', redirect: 'error', signal: expect.any(AbortSignal), headers: { 'X-CSRF-Token': 'csrf value' } })
    resolve(new Response(null, { status: 204 }))
    await first
    expect(broadcast).toHaveBeenCalledOnce()
    expect(replace).toHaveBeenCalledExactlyOnceWith('/login')
    expect(session.getStatus()).toBe('leaving')
  })
  it.each([204])('accepts verified logout status %s', async (status) => {
    const { session, replace } = setup(vi.fn<typeof globalThis.fetch>().mockResolvedValue(new Response(null, { status })))
    await session.requestLogout()
    expect(replace).toHaveBeenCalledWith('/login')
  })
  it.each([200, 401, 403, 500, 'network'])('keeps failure %s honest and supports retry', async (failure) => {
    const fetch = vi.fn<typeof globalThis.fetch>()
    if (failure === 'network') fetch.mockRejectedValueOnce(new Error('offline'))
    else fetch.mockResolvedValueOnce(new Response(null, { status: Number(failure) }))
    fetch.mockResolvedValueOnce(new Response(null, { status: 204 }))
    const { session, replace, broadcast } = setup(fetch)
    await session.requestLogout()
    expect(session.getStatus()).toBe('failed')
    expect(replace).not.toHaveBeenCalled()
    expect(broadcast).not.toHaveBeenCalled()
    await expect(session.fetch('/api/private/me')).rejects.toMatchObject({ name: 'AbortError' })
    await session.requestLogout()
    expect(replace).toHaveBeenCalledWith('/login')
  })
  it('goes back to the page after an expired session, but not after a logout, whichever comes first', async () => {
    const back = '/login?next=%2Fapp%2Facme'
    const expired = setup()
    expired.session.sessionExpired(back)
    expect(expired.replace).toHaveBeenCalledExactlyOnceWith(back)
    expired.session.sessionChanged()
    expect(expired.replace).toHaveBeenLastCalledWith('/login')

    const loggedOut = setup()
    loggedOut.session.sessionChanged()
    loggedOut.session.sessionExpired(back)
    expect(loggedOut.replace).toHaveBeenCalledExactlyOnceWith('/login')

    const own = setup()
    const done = own.session.requestLogout()
    own.session.sessionExpired(back)
    await done
    expect(own.replace).toHaveBeenCalledExactlyOnceWith('/login')
  })
  const tab = (href: string, sessionStorage: Storage) => ({ localStorage: window.localStorage, sessionStorage, location: new URL(href, 'http://localhost') }) as unknown as Window
  it('finds a logout that happened while the tab was on its way to the sign-in page', () => {
    const back = '/login?next=%2Fapp%2Facme'
    const mine = window.sessionStorage
    window.localStorage.clear()
    mine.clear()
    const other = watchLogouts(tab('/app/acme', { ...mine, getItem: () => null, setItem: () => undefined, removeItem: () => undefined }))

    // Expired only: `next` stays, also after a reload.
    expect(watchLogouts(tab('/app/acme', mine)).elsewhere()).toBe(false)
    expect(watchLogouts(tab(back, mine)).missed()).toBe(false)
    expect(watchLogouts(tab(back, mine)).missed()).toBe(false)

    // The logout comes while neither page listens.
    expect(watchLogouts(tab('/app/acme', mine)).elsewhere()).toBe(false)
    other.mark()
    expect(watchLogouts(tab(back, mine)).missed()).toBe(true)
    // A later link to the sign-in page is not concerned.
    expect(watchLogouts(tab(back, mine)).missed()).toBe(false)

    // The logout is known before its message arrives.
    const late = watchLogouts(tab('/app/acme', mine))
    other.mark()
    expect(late.elsewhere()).toBe(true)
  })
  it('finds a logout that came while a page of the app loaded', () => {
    const mine = window.sessionStorage
    window.localStorage.clear()
    mine.clear()
    const other = watchLogouts(tab('/app/acme', { ...mine, getItem: () => null, setItem: () => undefined, removeItem: () => undefined }))
    watchLogouts(tab('/app/acme', mine)).signedInAfter('')

    // A reload after an expiry only keeps `next`.
    expect(watchLogouts(tab('/app/acme', mine)).elsewhere()).toBe(false)
    // The new page finds the note already there and has not heard the message.
    other.mark()
    expect(watchLogouts(tab('/app/acme', mine)).elsewhere()).toBe(true)

    // Signed in again, later expiries keep `next`.
    const again = watchLogouts(tab('/app/acme', mine))
    again.signedInAfter(again.latest())
    expect(again.elsewhere()).toBe(false)
    expect(watchLogouts(tab('/app/acme', mine)).elsewhere()).toBe(false)

    // Also after signing in on the sign-in page, which forgets what the tab knew.
    const signIn = watchLogouts(tab('/login', mine))
    signIn.signedInAfter(signIn.latest())
    other.mark()
    expect(watchLogouts(tab('/app/acme', mine)).elsewhere()).toBe(true)
  })
  it('takes the logout from before the request as known, and only when the server knew the session', async () => {
    let latest = 'first'
    const signedInAfter = vi.fn()
    const answers = [200, 401, 200]
    const fetch = vi.fn<typeof globalThis.fetch>(async () => { latest = 'second'; return new Response('{}', { status: answers.shift() }) })
    const session = createSessionLifecycle({
      client: new QueryClient(), fetch, origin: 'http://localhost', cookie: () => '', replace: vi.fn(), broadcast: vi.fn(),
      latestLogout: () => latest, signedInAfter,
    })
    await session.fetch('/api/private/me')
    expect(signedInAfter).toHaveBeenCalledExactlyOnceWith('first')
    await session.fetch('/api/private/me')
    // Other addresses may answer without a session.
    await session.fetch('/api/private/other')
    expect(signedInAfter).toHaveBeenCalledOnce()
  })
  it('resumes with empty cache after a failure', async () => {
    const { session, client } = setup(vi.fn<typeof globalThis.fetch>().mockRejectedValue(new Error('offline')))
    await session.requestLogout()
    session.returnToApp()
    expect(session.getStatus()).toBe('active')
    expect(client.getQueryData(['me'])).toBeUndefined()
  })
  it('aborts requests and rejects late results even if the transport ignores abort', async () => {
    let resolve!: (value: Response) => void
    const fetch = vi.fn<typeof globalThis.fetch>(() => new Promise((done) => { resolve = done }))
    const { session } = setup(fetch)
    const result = session.fetch('/api/private/me')
    const signal = fetch.mock.calls[0][1]?.signal
    session.sessionChanged()
    expect(signal?.aborted).toBe(true)
    resolve(new Response('{}'))
    await expect(result).rejects.toMatchObject({ name: 'AbortError' })
  })
  it('rejects response bodies delivered after an account switch', async () => {
    const { session, client, broadcast } = setup(vi.fn<typeof globalThis.fetch>().mockResolvedValue(new Response('{"id":"old"}')))
    const response = await session.fetch('/api/private/me')
    session.resetAfterLogin()
    await expect(response.json()).rejects.toMatchObject({ name: 'AbortError' })
    expect(client.getQueryCache().getAll()).toHaveLength(0)
    expect(broadcast).toHaveBeenCalledOnce()
  })
  it('leaves external and public requests alone', async () => {
    const { session, fetch } = setup()
    session.sessionChanged()
    await session.fetch('https://external.test/api/private/me')
    await session.fetch('/api/public/stats')
    expect(fetch).toHaveBeenCalledTimes(2)
  })
  it('keeps nothing of a stream that the caller has ended', async () => {
    const { session } = setup(vi.fn<typeof globalThis.fetch>(async () => new Response(new ReadableStream())))
    const aborted = vi.spyOn(AbortController.prototype, 'abort')
    const [ended, open] = [new AbortController(), new AbortController()]
    await session.fetch('/api/private/realtime/stream', { signal: ended.signal })
    await session.fetch('/api/private/realtime/stream', { signal: open.signal })
    ended.abort()
    aborted.mockClear()
    // Signing out ends what is still open: one stream, not both.
    await session.requestLogout()
    expect(aborted).toHaveBeenCalledTimes(1)
    aborted.mockRestore()
  })
  it('respects caller cancellation', async () => {
    const { session } = setup()
    const controller = new AbortController()
    controller.abort()
    await expect(session.fetch('/api/private/me', { signal: controller.signal })).rejects.toMatchObject({ name: 'AbortError' })
  })
})
