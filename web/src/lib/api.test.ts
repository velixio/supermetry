import { afterEach, describe, expect, it, vi } from 'vitest'
import { queryClient } from './queryClient'

import { apiProblem } from './apiProblem'
import { createApi } from './api'

afterEach(() => { queryClient.clear(); window.history.replaceState({}, '', '/') })

describe('api client', () => {
  it('selects only the organization named by the current route and preserves explicit context', async () => {
    queryClient.setQueryData(['me'], { memberships: [{ org: { id: 1, slug: 'first' } }, { org: { id: 2, slug: 'second' } }] })
    const requests: Request[] = []
    const api = createApi({ fetch: vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => { requests.push(input instanceof Request ? input : new Request(input, init)); return new Response('{}') }) })
    window.history.replaceState({}, '', '/app/second/site')
    await api.GET('/api/private/me', {})
    expect(requests[0].headers.get('X-Supermetry-Org')).toBe('2')
    await api.GET('/api/private/me', { headers: { 'X-Supermetry-Org': '1' } })
    expect(requests[1].headers.get('X-Supermetry-Org')).toBe('1')
    window.history.replaceState({}, '', '/app/account/profile')
    await api.GET('/api/private/me', {})
    expect(requests[2].headers.has('X-Supermetry-Org')).toBe(false)
    queryClient.clear()
    window.history.replaceState({}, '', '/app/second/site')
    await api.GET('/api/private/me', {})
    expect(requests[3].headers.has('X-Supermetry-Org')).toBe(false)
  })
  it('sends the CSRF header on POST and redirects on 401', async () => {
    document.cookie = 'supermetry_csrf=tok123'
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(new Response('{}', { status: 200 }))
      .mockResolvedValueOnce(
        new Response('{"status":401}', {
          status: 401,
          headers: { 'Content-Type': 'application/problem+json' },
        }),
      )
    const nav = vi.fn()
    const api = createApi({ fetch: fetchMock, onUnauthorized: nav })

    await api.POST('/api/private/query', {
      body: { site_id: 1, metrics: ['visitors'], period: '7d' } as never,
    })
    expect(fetchMock.mock.calls[0][0].headers.get('X-CSRF-Token')).toBe('tok123')

    await api.GET('/api/private/me', {})
    expect(nav).toHaveBeenCalledWith(expect.stringContaining('/login?next='))
  })

  it('puts the date raw data starts in every refused range', async () => {
    const api = createApi({ fetch: vi.fn().mockImplementation(async () => Response.json({ title: 'Bad request', status: 400, detail: 'date range must start on 2026-10-01 or later', available_from: '2026-10-01' }, { status: 400 })) })
    const { error, response } = await api.POST('/api/private/vitals/query', { body: {} as never })
    expect(response.status).toBe(400)
    expect(error).toMatchObject({ available_from: '2026-10-01', detail: 'Details for this view are available from Oct 1, 2026. Older details are no longer kept.' })
  })

  it('puts errors with a code in the language of the user and keeps the headers', async () => {
    const api = createApi({ fetch: vi.fn().mockImplementation(async () => Response.json({ status: 429, code: 'integration_rate_limited', detail: 'integration request rate limit exceeded' }, { status: 429, headers: { 'Content-Type': 'application/problem+json', 'Retry-After': '7' } })) })
    const { error, response } = await api.POST('/api/private/vitals/query', { body: {} as never })
    expect(response.status).toBe(429)
    expect(response.headers.get('Retry-After')).toBe('7')
    expect(error).toMatchObject({ code: 'integration_rate_limited', detail: 'Too many requests for this integration. Try again in a few minutes.' })
  })

  it('keeps the time to wait of a refused form, and does not send it again', async () => {
    const fetch = vi.fn().mockImplementation(async () => Response.json({ status: 429, code: 'rate_limited', detail: 'retry after the indicated delay' }, { status: 429, headers: { 'Content-Type': 'application/problem+json', 'Retry-After': '1500' } }))
    const { error, response } = await createApi({ fetch }).POST('/api/private/vitals/query', { body: {} as never })
    expect(error).toMatchObject({ code: 'rate_limited', detail: 'Too many attempts. Try again in 25 minutes.' })
    expect(apiProblem(response, error).message).toBe('Too many attempts. Try again in 25 minutes.')
    expect(fetch).toHaveBeenCalledTimes(1)
  })

  it('keeps the detail of other bad requests', async () => {
    const api = createApi({ fetch: vi.fn().mockImplementation(async () => Response.json({ detail: 'limit must be between 1 and 100' }, { status: 400 })) })
    const { error } = await api.POST('/api/private/vitals/query', { body: {} as never })
    expect(error).toEqual({ detail: 'limit must be between 1 and 100' })
  })

  it('stays on the page when the server cannot check the session', async () => {
    const fetchMock = vi.fn(async () => new Response('{"status":503}', { status: 503, headers: { 'Content-Type': 'application/problem+json', 'Retry-After': '5' } }))
    const nav = vi.fn()
    const api = createApi({ fetch: fetchMock as typeof fetch, onUnauthorized: nav })
    expect((await api.GET('/api/private/me', {})).response.status).toBe(503)
    expect((await api.POST('/api/private/query', { body: { site_id: 1, metrics: ['visitors'], period: '7d' } as never })).response.status).toBe(503)
    expect(nav).not.toHaveBeenCalled()
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })

  describe('a 401 to a form', () => {
    const unauthorized = () => new Response('{"status":401}', { status: 401, headers: { 'Content-Type': 'application/problem+json' } })
    const send = async (session: () => Promise<Response>) => {
      const fetchMock = vi.fn((input: RequestInfo | URL) => (input === '/api/private/me' ? session() : Promise.resolve(unauthorized())))
      const nav = vi.fn()
      const api = createApi({ fetch: fetchMock as typeof fetch, onUnauthorized: nav })
      const result = api.POST('/api/private/query', { body: { site_id: 1, metrics: ['visitors'], period: '7d' } as never })
      return { result, nav, fetchMock }
    }

    it('is a wrong password while the session lives: the form gets the answer', async () => {
      const { result, nav, fetchMock } = await send(async () => new Response('{}'))
      expect((await result).response.status).toBe(401)
      expect(nav).not.toHaveBeenCalled()
      expect(fetchMock).toHaveBeenCalledTimes(2)
    })

    it.each([
      ['has ended', async () => unauthorized()],
      ['cannot be read', async () => new Response(null, { status: 503 })],
      ['cannot be reached', async () => { throw new TypeError('Failed to fetch') }],
    ])('leaves the page when the session %s', async (_, session) => {
      const { result, nav } = await send(session)
      await result
      expect(nav).toHaveBeenCalledExactlyOnceWith(expect.stringContaining('/login?next='))
    })

    it('asks for the session once when several answers arrive together, and again later', async () => {
      const session = vi.fn(async () => new Response('{}'))
      const fetchMock = vi.fn((input: RequestInfo | URL) => (input === '/api/private/me' ? session() : Promise.resolve(unauthorized())))
      const nav = vi.fn()
      const api = createApi({ fetch: fetchMock as typeof fetch, onUnauthorized: nav })
      const post = () => api.POST('/api/private/query', { body: { site_id: 1, metrics: ['visitors'], period: '7d' } as never })
      await Promise.all([post(), post(), post(), post()])
      expect(session).toHaveBeenCalledTimes(1)
      await post()
      expect(session).toHaveBeenCalledTimes(2)
      expect(nav).not.toHaveBeenCalled()
    })

    it('does not ask for a client without a session of its own', async () => {
      const fetchMock = vi.fn(async () => unauthorized())
      const api = createApi({ fetch: fetchMock as typeof fetch, onUnauthorized: null })
      await api.POST('/api/private/query', { body: { site_id: 1, metrics: ['visitors'], period: '7d' } as never })
      expect(fetchMock).toHaveBeenCalledTimes(1)
    })

    it('does not interrupt a sign-out that is under way', async () => {
      const { result, nav } = await send(async () => { throw new DOMException('Session changed', 'AbortError') })
      await expect(result).rejects.toThrow('Session changed')
      expect(nav).not.toHaveBeenCalled()
    })
  })

  it('ignores a malformed CSRF cookie value', async () => {
    document.cookie = 'supermetry_csrf=%'
    const fetchMock = vi.fn().mockResolvedValue(new Response('{}', { status: 200 }))
    const api = createApi({ fetch: fetchMock })

    await expect(
      api.POST('/api/private/query', {
        body: { site_id: 1, metrics: ['visitors'], period: '7d' } as never,
      }),
    ).resolves.toBeDefined()
    expect(fetchMock.mock.calls[0][0].headers.has('X-CSRF-Token')).toBe(false)
  })
})
