import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it, vi } from 'vitest'
import { createSessionLifecycle, watchLogouts, watchSessionChanges } from './session-lifecycle'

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

describe('a new session in the same browser', () => {
  function page(cookie = 'supermetry_csrf=first') {
    const jar = { cookie }
    const fetch = vi.fn<typeof globalThis.fetch>(async () => new Response('{}'))
    const replace = vi.fn()
    const session = createSessionLifecycle({ client: new QueryClient(), fetch, origin: 'http://localhost', cookie: () => jar.cookie, replace, broadcast: vi.fn() })
    return { jar, fetch, replace, session }
  }
  const save = { method: 'PATCH', body: '{}' }

  it('does not send a form that was filled in for the previous one', async () => {
    const { jar, fetch, replace, session } = page()
    await session.fetch('/api/private/me')
    await session.fetch('/api/private/me', save)
    expect(fetch).toHaveBeenCalledTimes(2)
    jar.cookie = 'supermetry_csrf=second'
    await expect(session.fetch('/api/private/me', save)).rejects.toMatchObject({ name: 'AbortError' })
    expect(() => session.registerPrivateTask(vi.fn())).toThrow()
    expect(fetch).toHaveBeenCalledTimes(2)
    expect(replace).toHaveBeenCalledExactlyOnceWith('/login')
  })
  it('does not show an account that was asked for with the previous one', async () => {
    const { jar, fetch, replace, session } = page()
    fetch.mockImplementationOnce(async () => { jar.cookie = 'supermetry_csrf=second'; return new Response('{}') })
    await expect(session.fetch('/api/private/me')).rejects.toMatchObject({ name: 'AbortError' })
    expect(replace).toHaveBeenCalledOnce()
  })
  it('stays on a page that shows nobody, after a sign-out and after signing in here', async () => {
    const { jar, fetch, replace, session } = page()
    fetch.mockResolvedValueOnce(new Response(null, { status: 401 }))
    await session.fetch('/api/private/me')
    jar.cookie = 'supermetry_csrf=second'
    expect(session.checkSession()).toBe(true)
    await session.fetch('/api/private/me')
    jar.cookie = ''
    expect(session.checkSession()).toBe(true)
    jar.cookie = 'supermetry_csrf=third'
    session.resetAfterLogin()
    await session.fetch('/api/private/me')
    expect(replace).not.toHaveBeenCalled()
  })
  describe('while the page shows somebody', () => {
    const me = (id: number, admin?: string) => ({ user: { id }, memberships: [], ...(admin ? { impersonated_by_email: admin } : {}) })
    function shows(answer: () => Promise<Response>) {
      const opened = page()
      const client = new QueryClient()
      client.setQueryData(['me'], me(1))
      const fetch = vi.fn<typeof globalThis.fetch>(async () => Response.json(me(1)))
      const session = createSessionLifecycle({ client, fetch, origin: 'http://localhost', cookie: () => opened.jar.cookie, replace: opened.replace, broadcast: vi.fn() })
      const signInElsewhere = async () => {
        await session.fetch('/api/private/me')
        fetch.mockClear()
        fetch.mockImplementationOnce(answer)
        opened.jar.cookie = 'supermetry_csrf=second'
      }
      return { ...opened, client, fetch, session, signInElsewhere }
    }
    /** Longer than the page waits before it asks once more. */
    const settle = () => new Promise((resolve) => setTimeout(resolve, 350))
    const methods = (fetch: { mock: { calls: Parameters<typeof globalThis.fetch>[] } }) => fetch.mock.calls.map(([, init]) => init?.method ?? 'GET')

    it.each(['message', 'check'])('stays when the same person signed in again (%s)', async (how) => {
      const { session, client, fetch, replace, signInElsewhere } = shows(async () => Response.json(me(1)))
      await signInElsewhere()
      if (how === 'message') session.sessionReplaced()
      else expect(session.checkSession()).toBe(false)
      session.checkSession()
      await settle()
      expect(fetch).toHaveBeenCalledOnce()
      expect(replace).not.toHaveBeenCalled()
      expect(session.getStatus()).toBe('active')
      expect(client.getQueryData(['me'])).toEqual(me(1))
      expect(session.checkSession()).toBe(true)
      // The message comes by two ways, and one of them may be late.
      session.sessionReplaced()
      await settle()
      expect(fetch).toHaveBeenCalledOnce()
      expect(replace).not.toHaveBeenCalled()
    })
    it.each([['the same person', 1, ['first', 'second']], ['somebody else', 2, ['first']]])('knows a logout after which %s signed in only if the page stays', async (_, id, known) => {
      const jar = { cookie: 'supermetry_csrf=first', logout: 'first' }
      const signedInAfter = vi.fn()
      const fetch = vi.fn<typeof globalThis.fetch>(async () => Response.json(me(1)))
      const session = createSessionLifecycle({
        client: new QueryClient(), fetch, origin: 'http://localhost', cookie: () => jar.cookie, replace: vi.fn(), broadcast: vi.fn(),
        latestLogout: () => jar.logout, signedInAfter,
      })
      await session.fetch('/api/private/me')
      Object.assign(jar, { cookie: 'supermetry_csrf=second', logout: 'second' })
      fetch.mockResolvedValue(Response.json(me(id)))
      session.sessionReplaced()
      await settle()
      expect(signedInAfter.mock.calls.flat()).toEqual(known)
    })
    it('holds a request back until it knows who signed in', async () => {
      let answer: (response: Response) => void = () => undefined
      const { session, fetch, signInElsewhere } = shows(() => new Promise((resolve) => { answer = resolve }))
      await signInElsewhere()
      const saved = session.fetch('/api/private/me', save)
      await settle()
      expect(methods(fetch)).toEqual(['GET'])
      answer(Response.json(me(1)))
      await saved
      expect(methods(fetch)).toEqual(['GET', 'PATCH'])
    })
    it.each<[string, () => Promise<Response>]>([
      ['somebody else signed in', async () => Response.json(me(2))],
      ['an administrator signed in as this person', async () => Response.json(me(1, 'admin@example.test'))],
      ['the server does not answer', async () => { throw new TypeError('Failed to fetch') }],
    ])('leaves without sending anything when %s', async (_, answer) => {
      const { session, client, fetch, replace, signInElsewhere } = shows(answer)
      await signInElsewhere()
      await expect(session.fetch('/api/private/me', save)).rejects.toMatchObject({ name: 'AbortError' })
      expect(fetch).toHaveBeenCalledOnce()
      expect(replace).toHaveBeenCalledExactlyOnceWith('/login')
      expect(client.getQueryData(['me'])).toBeUndefined()
    })
    it('asks once more after a 401, which the old session gets until the new cookies are there', async () => {
      const { session, fetch, replace, signInElsewhere } = shows(async () => new Response(null, { status: 401 }))
      await signInElsewhere()
      await session.fetch('/api/private/me', save)
      expect(methods(fetch)).toEqual(['GET', 'GET', 'PATCH'])
      expect(replace).not.toHaveBeenCalled()
    })
    const cutOff = () => new Response(new ReadableStream({ start(stream) { stream.enqueue(new TextEncoder().encode('{"user":')); stream.error(new TypeError('cut off')) } }))
    const unreadable: [string, () => Response][] = [['a cut-off answer', cutOff], ['a page of a proxy', () => new Response('<html></html>')]]
    it.each([...unreadable, ['a 503', () => new Response(null, { status: 503 })] as [string, () => Response]])('asks once more after %s, and leaves after a second one', async (_, answer) => {
      const once = shows(async () => answer())
      await once.signInElsewhere()
      await once.session.fetch('/api/private/me', save)
      expect(methods(once.fetch)).toEqual(['GET', 'GET', 'PATCH'])
      expect(once.replace).not.toHaveBeenCalled()

      const twice = shows(async () => answer())
      await twice.signInElsewhere()
      twice.fetch.mockImplementationOnce(async () => answer())
      await expect(twice.session.fetch('/api/private/me', save)).rejects.toMatchObject({ name: 'AbortError' })
      expect(methods(twice.fetch)).toEqual(['GET', 'GET'])
      expect(twice.replace).toHaveBeenCalledExactlyOnceWith('/login')
    })
    it.each(unreadable)('stays after %s to its own question, which is asked once more and then fails', async (_, answer) => {
      const { session, client, fetch, replace } = shows(async () => Response.json(me(1)))
      await session.fetch('/api/private/me')
      fetch.mockImplementationOnce(async () => answer())
      expect(await (await session.fetch('/api/private/me')).json()).toEqual(me(1))
      fetch.mockClear()
      fetch.mockImplementationOnce(async () => answer()).mockImplementationOnce(async () => answer())
      await expect(session.fetch('/api/private/me')).rejects.toBeInstanceOf(TypeError)
      expect(fetch).toHaveBeenCalledTimes(2)
      expect(replace).not.toHaveBeenCalled()
      expect(session.getStatus()).toBe('active')
      expect(client.getQueryData(['me'])).toEqual(me(1))
    })
    it('does not take an unreadable first answer for the person of the page', async () => {
      const { jar, session, fetch, replace } = shows(async () => Response.json(me(1)))
      fetch.mockImplementationOnce(async () => cutOff()).mockImplementationOnce(async () => cutOff())
      await expect(session.fetch('/api/private/me')).rejects.toBeInstanceOf(TypeError)
      jar.cookie = 'supermetry_csrf=second'
      expect(session.checkSession()).toBe(true)
      await session.fetch('/api/private/me')
      expect(replace).not.toHaveBeenCalled()
    })
    it.each(['no answer', 'an answer that never ends', 'no answer after a 503'])('leaves after 5 seconds with %s', async (how) => {
      const limit = new AbortController()
      const timeout = vi.spyOn(AbortSignal, 'timeout').mockReturnValue(limit.signal)
      try {
        const { session, fetch, replace, signInElsewhere } = shows(async () => new Response(null, { status: 503 }))
        const hang: typeof globalThis.fetch = (_, init) => {
          const ended = (end: (reason: unknown) => void) => init!.signal!.addEventListener('abort', () => end(init!.signal!.reason))
          return how === 'an answer that never ends' ? Promise.resolve(new Response(new ReadableStream({ start(stream) { ended((reason) => stream.error(reason)) } }))) : new Promise((_, no) => ended(no))
        }
        await signInElsewhere()
        if (how !== 'no answer after a 503') fetch.mockReset()
        fetch.mockImplementationOnce(hang)
        const saved = session.fetch('/api/private/me', save)
        saved.catch(() => undefined)
        await settle()
        expect(session.getCovered()).toBe(true)
        expect(timeout).toHaveBeenCalledExactlyOnceWith(5_000)
        limit.abort(new DOMException('Too late', 'TimeoutError'))
        if (how === 'an answer that never ends') fetch.mockImplementation(async (_, init) => { init!.signal!.throwIfAborted(); return new Response('{}') })
        await expect(saved).rejects.toMatchObject({ name: 'AbortError' })
        expect(replace).toHaveBeenCalledExactlyOnceWith('/login')
        expect(methods(fetch)).not.toContain('PATCH')
      } finally { timeout.mockRestore() }
    })
    it('leaves when both answers are 401', async () => {
      const { session, fetch, replace, signInElsewhere } = shows(async () => new Response(null, { status: 401 }))
      await signInElsewhere()
      fetch.mockResolvedValue(new Response(null, { status: 401 }))
      await expect(session.fetch('/api/private/me', save)).rejects.toMatchObject({ name: 'AbortError' })
      expect(methods(fetch)).toEqual(['GET', 'GET'])
      expect(replace).toHaveBeenCalledExactlyOnceWith('/login')
    })
    it('compares with the person the page was opened for, not with the stored answer', async () => {
      const { session, client, replace, signInElsewhere } = shows(async () => Response.json(me(2)))
      await signInElsewhere()
      client.setQueryData(['me'], me(2))
      session.sessionReplaced()
      await settle()
      expect(replace).toHaveBeenCalledExactlyOnceWith('/login')
    })
    it('leaves at an answer about somebody else, also without a change of the cookie', async () => {
      const { session, fetch, replace } = shows(async () => Response.json(me(1)))
      await session.fetch('/api/private/me')
      fetch.mockResolvedValueOnce(Response.json(me(2)))
      await expect(session.fetch('/api/private/me')).rejects.toMatchObject({ name: 'AbortError' })
      expect(replace).toHaveBeenCalledExactlyOnceWith('/login')
    })
    it('drops a read that ran during a change and asks again', async () => {
      const { jar, session, fetch, replace } = shows(async () => Response.json(me(1)))
      await session.fetch('/api/private/me')
      const answers: Record<string, unknown[]> = { '/api/private/sites': [['of somebody else'], ['own']], '/api/private/me': [me(1)] }
      fetch.mockImplementation(async (input) => {
        if (input === '/api/private/sites') jar.cookie = 'supermetry_csrf=second'
        return Response.json(answers[String(input)]!.shift())
      })
      expect(await (await session.fetch('/api/private/sites')).json()).toEqual(['own'])
      expect(replace).not.toHaveBeenCalled()
    })
    it('drops a read whose text arrives after a change', async () => {
      const { jar, session, fetch } = shows(async () => Response.json(me(1)))
      await session.fetch('/api/private/me')
      fetch.mockResolvedValueOnce(Response.json(['of somebody else']))
      const response = await session.fetch('/api/private/sites')
      jar.cookie = 'supermetry_csrf=second'
      fetch.mockResolvedValueOnce(Response.json(me(1))).mockResolvedValueOnce(Response.json(['own']))
      expect(await response.json()).toEqual(['own'])
    })
    it('repeats a read that the server refused while the new cookies were on their way', async () => {
      const { jar, session, fetch, replace } = shows(async () => Response.json(me(1)))
      await session.fetch('/api/private/me')
      fetch.mockImplementationOnce(async () => { setTimeout(() => { jar.cookie = 'supermetry_csrf=second' }, 50); return new Response(null, { status: 401 }) })
        .mockResolvedValueOnce(Response.json(me(1))).mockResolvedValueOnce(Response.json(['own']))
      expect(await (await session.fetch('/api/private/sites')).json()).toEqual(['own'])
      expect(replace).not.toHaveBeenCalled()
    })
    it('does not send a refused read again when nobody has signed in since', async () => {
      const { session, fetch } = shows(async () => Response.json(me(1)))
      await session.fetch('/api/private/me')
      fetch.mockClear()
      fetch.mockResolvedValueOnce(new Response(null, { status: 401 }))
      expect((await session.fetch('/api/private/sites')).status).toBe(401)
      expect(fetch).toHaveBeenCalledOnce()
    })
    it.each(['/api/private/query', '/api/private/sites/7/obs/metrics/query', '/api/private/sites/7/cohorts/evaluate'])('repeats the reading %s once after a 401, with its body and the new token', async (path) => {
      const { jar, session, fetch, replace } = shows(async () => Response.json(me(1)))
      await session.fetch('/api/private/me')
      fetch.mockClear()
      const sent: [string | null, string][] = []
      const answers = [async () => { jar.cookie = 'supermetry_csrf=second'; return new Response(null, { status: 401 }) }, async () => Response.json(['own'])]
      fetch.mockImplementation(async (input, init) => {
        if (!(input instanceof Request)) return Response.json(me(1))
        const request = new Request(input, init)
        sent.push([request.headers.get('X-CSRF-Token'), await request.text()])
        return answers.shift()!()
      })
      const request = new Request(`http://localhost${path}`, { method: 'POST', body: '{"site_id":7}', headers: { 'X-CSRF-Token': 'first' } })
      expect(await (await session.fetch(request)).json()).toEqual(['own'])
      expect(sent).toEqual([['first', '{"site_id":7}'], ['second', '{"site_id":7}']])
      expect(replace).not.toHaveBeenCalled()
    })
    it('does not send a read whose body arrives after the session has ended, even if the page is active again', async () => {
      const { session, fetch } = shows(async () => Response.json(me(1)))
      await session.fetch('/api/private/me')
      const request = new Request('http://localhost/api/private/query', { method: 'POST', body: '{"site_id":7}' })
      let arrive!: (body: string) => void
      vi.spyOn(request, 'text').mockReturnValue(new Promise((resolve) => { arrive = resolve }))
      const answer = session.fetch(request)
      const refused = expect(answer).rejects.toMatchObject({ name: 'AbortError' })
      session.resetAfterLogin()
      expect(session.getStatus()).toBe('active')
      fetch.mockClear()
      arrive('{"site_id":7}')
      await refused
      expect(fetch).not.toHaveBeenCalled()
    })
    it('sends a Request that the options turn into a reading POST', async () => {
      const { session, fetch } = shows(async () => Response.json(me(1)))
      const sent: Request[] = []
      fetch.mockImplementation(async (input, init) => { sent.push(new Request(input, init)); return Response.json([]) })
      await session.fetch(new Request('http://localhost/api/private/query'), { method: 'POST', body: '{"site_id":7}' })
      expect(sent[0]!.method).toBe('POST')
      expect(await sent[0]!.text()).toBe('{"site_id":7}')
    })
    it('adds no Content-Type to a reading POST without a body', async () => {
      const { session, fetch } = shows(async () => Response.json(me(1)))
      await session.fetch(new Request('http://localhost/api/private/query', { method: 'POST' }))
      const sent = fetch.mock.calls[0]![0] as Request
      expect(sent.method).toBe('POST')
      expect(sent.headers.has('Content-Type')).toBe(false)
    })
    // Chromium shows no body of a cloned request to developer tools and browser tests.
    it('sends a reading POST without cloning it, with its headers and its abort signal', async () => {
      const { session, fetch } = shows(async () => Response.json(me(1)))
      await session.fetch('/api/private/me')
      fetch.mockClear()
      const abort = new AbortController()
      const request = new Request('http://localhost/api/private/query', { method: 'POST', body: '{"site_id":7}', signal: abort.signal, headers: { 'X-CSRF-Token': 'first', 'Content-Type': 'application/json' } })
      const clone = vi.spyOn(request, 'clone')
      let sent: { input: Request; signal?: AbortSignal | null } | undefined
      fetch.mockImplementationOnce(async (input, init) => {
        sent = { input: input as Request, signal: init?.signal }
        return new Response(new ReadableStream())
      })
      await session.fetch(request)
      expect(clone).not.toHaveBeenCalled()
      expect(sent!.input.headers.get('Content-Type')).toBe('application/json')
      expect(await sent!.input.text()).toBe('{"site_id":7}')
      abort.abort()
      expect(sent!.signal!.aborted).toBe(true)
    })
    it.each(['/api/private/sites/7/cohorts', '/api/private/query/other', '/api/private/sites'])('never repeats a write to %s', async (path) => {
      const { session, fetch } = shows(async () => Response.json(me(1)))
      await session.fetch('/api/private/me')
      fetch.mockClear()
      fetch.mockResolvedValueOnce(new Response(null, { status: 401 }))
      expect((await session.fetch(path, { method: 'POST', body: '{}' })).status).toBe(401)
      expect(fetch).toHaveBeenCalledOnce()
    })
    it.each(['init', 'Request'])('gives a request that waited the token of the new session (%s)', async (kind) => {
      const { session, fetch, signInElsewhere } = shows(async () => Response.json(me(1)))
      await signInElsewhere()
      const init = { ...save, headers: { 'X-CSRF-Token': 'first', 'Content-Type': 'application/json' } }
      if (kind === 'init') await session.fetch('/api/private/me', init)
      else await session.fetch(new Request('http://localhost/api/private/me', init))
      const headers = new Headers(fetch.mock.calls[1]![1]!.headers)
      expect(headers.get('X-CSRF-Token')).toBe('second')
      expect(headers.get('Content-Type')).toBe('application/json')
    })
    it('lets uploads and live updates begin during the question, and ends them when the page leaves', async () => {
      const { session, fetch, signInElsewhere } = shows(async () => Response.json(me(1)))
      await signInElsewhere()
      const cancel = vi.fn()
      session.registerPrivateTask(cancel)
      const known = session.sessionKnown()
      expect(known).toBeDefined()
      expect(session.getCovered()).toBe(true)
      expect(await known).toBe(true)
      expect(session.getCovered()).toBe(false)
      expect(session.sessionKnown()).toBeUndefined()
      expect(cancel).not.toHaveBeenCalled()
      fetch.mockResolvedValueOnce(Response.json(me(2)))
      await expect(session.fetch('/api/private/me')).rejects.toMatchObject({ name: 'AbortError' })
      expect(cancel).toHaveBeenCalledOnce()
    })
    it('leaves when the session changes once more during the question', async () => {
      const opened = shows(async () => { opened.jar.cookie = 'supermetry_csrf=third'; return Response.json(me(1)) })
      await opened.signInElsewhere()
      opened.session.sessionReplaced()
      await settle()
      expect(opened.replace).toHaveBeenCalledExactlyOnceWith('/login')
    })
    it('leaves at once after a sign-out in another tab', async () => {
      const { jar, session, fetch, replace, signInElsewhere } = shows(async () => Response.json(me(1)))
      await signInElsewhere()
      jar.cookie = ''
      session.sessionReplaced()
      expect(replace).toHaveBeenCalledExactlyOnceWith('/login')
      expect(fetch).not.toHaveBeenCalled()
    })
  })
  it('is looked for when another page loads and when the tab comes to the front', () => {
    const [changed, check] = [vi.fn(), vi.fn()]
    const channel = new EventTarget() as BroadcastChannel
    const loaded = new EventTarget() as BroadcastChannel
    const stop = watchSessionChanges(window, changed, channel, check, loaded)
    loaded.dispatchEvent(new MessageEvent('message', { data: 'loaded' }))
    window.dispatchEvent(new Event('focus'))
    document.dispatchEvent(new Event('visibilitychange'))
    expect(check).toHaveBeenCalledTimes(3)
    expect(changed).not.toHaveBeenCalled()
    channel.dispatchEvent(new MessageEvent('message', { data: 'changed' }))
    expect(changed).toHaveBeenCalledOnce()
    stop()
    window.dispatchEvent(new Event('focus'))
    loaded.dispatchEvent(new MessageEvent('message', { data: 'loaded' }))
    expect(check).toHaveBeenCalledTimes(3)
  })
  it('a page that loads says nothing on the channel at which tabs of older versions leave', async () => {
    const posted: string[] = []
    vi.stubGlobal('BroadcastChannel', class extends EventTarget {
      name: string
      constructor(name: string) { super(); this.name = name }
      postMessage() { posted.push(this.name) }
    })
    vi.stubGlobal('fetch', vi.fn())
    vi.resetModules()
    try {
      const fresh = await import('./session-lifecycle')
      fresh.installSessionLifecycle()
      expect(posted).toEqual(['supermetry-page-loaded'])
      fresh.resetAfterLogin()
      expect(posted).toEqual(['supermetry-page-loaded', 'supermetry-session-change'])
    } finally {
      vi.unstubAllGlobals()
      vi.resetModules()
    }
  })
})
