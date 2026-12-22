import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { fakeTime, FakeServer, snapshot } from './fakes'
import { openStream, type Stream } from './stream'

describe('openStream', () => {
  let server: FakeServer
  let stream: Stream
  const handlers = { onFrame: vi.fn(), onDown: vi.fn(), onRefused: vi.fn() }
  const start = () => { stream = openStream({ orgId: 3, sites: () => [7, 8], ...handlers }) }
  const wait = (ms: number) => vi.advanceTimersByTimeAsync(ms)
  /** The fake server sends nothing by itself, so a new connection lasts only until the client gives up on it. */
  const openWithin = async (seconds: number) => {
    for (let second = 0; second < seconds && server.open.length === 0; second++) await wait(1_000)
    expect(server.open).toHaveLength(1)
  }

  beforeEach(() => {
    fakeTime()
    server = new FakeServer()
    vi.stubGlobal('fetch', server.fetch)
    handlers.onRefused.mockReset()
  })
  afterEach(() => {
    stream.close()
    vi.useRealTimers()
    vi.unstubAllGlobals()
    vi.clearAllMocks()
  })

  it('names the sites and the organization, and reads frames split at any point', async () => {
    start()
    await wait(0)
    expect(server.last.url.search).toBe('?site_id=7&site_id=8')
    expect(server.last.headers.get('X-Supermetry-Org')).toBe('3')

    const frame = new TextEncoder().encode('id: 1\nevent: snapshot\ndata: {"v":1,"at":"2026-01-01T00:00:00Z","site_id":7,"top_pages":[{"page":"/é"}]}\n\n')
    const chunks = [...frame].map((byte) => new Uint8Array([byte]))
    vi.stubGlobal('fetch', async () => new Response(new ReadableStream({
      pull(controller) { const chunk = chunks.shift(); if (chunk) controller.enqueue(chunk); else controller.close() },
    }), { headers: { 'Content-Type': 'text/event-stream' } }))
    stream.close()
    start()
    await wait(0)
    expect(handlers.onFrame).toHaveBeenCalledWith({ event: 'snapshot', first: true, data: expect.objectContaining({ site_id: 7, top_pages: [{ page: '/é' }] }) })
  })

  it('ignores frames of an unknown version or kind', async () => {
    start()
    await wait(0)
    server.last.send('snapshot', { ...snapshot(7, 1), v: 2 })
    server.last.send('surprise' as never, {})
    await wait(0)
    expect(handlers.onFrame).not.toHaveBeenCalled()
  })

  it('reconnects after the connection ends, with growing delays while the server is away', async () => {
    start()
    await wait(0)
    server.last.end()
    await wait(2_000)
    expect(handlers.onDown).toHaveBeenCalledTimes(1)
    expect(server.connections).toHaveLength(2)

    server.refuse = 'offline'
    server.last.end()
    await wait(600_000)
    const attempts = server.connections.length - 2
    // 2, 4, 8 … s up to a minute, each shortened by at most half.
    expect(attempts).toBeGreaterThan(8)
    expect(attempts).toBeLessThan(28)

    server.refuse = undefined
    await openWithin(60)
  })

  it('reconnects when the stream goes silent', async () => {
    start()
    await wait(25_000)
    server.last.send('heartbeat', {})
    await wait(25_000)
    expect(server.connections).toHaveLength(1)
    await wait(8_000)
    expect(server.connections).toHaveLength(2)
    expect(server.open).toHaveLength(1)
  })

  it('marks the first snapshot of each site on every connection', async () => {
    const firsts = () => handlers.onFrame.mock.calls.map(([frame]) => frame.first ?? false)
    start()
    await wait(0)
    for (const site of [7, 8, 7]) server.last.send('snapshot', snapshot(site, 1))
    await wait(0)
    expect(firsts()).toEqual([true, true, false])
    server.last.end()
    await wait(0)
    await openWithin(10)
    server.last.send('snapshot', snapshot(7, 1))
    await wait(0)
    expect(firsts()).toEqual([true, true, false, true])
  })

  it.each([400, 403, 404])('does not ask again after status %i of the server', async (status) => {
    server.refuse = { status }
    start()
    await wait(3_600_000)
    expect(server.connections).toHaveLength(1)
    expect(handlers.onRefused).toHaveBeenCalledExactlyOnceWith(true)
  })

  it.each([
    ['a session the server cannot confirm', { status: 401 }],
    ['400 of a proxy', { status: 400, type: 'text/plain', body: 'bad request' }],
    ['403 of a proxy', { status: 403, type: 'text/html', body: '<html>' }],
    ['404 of a proxy', { status: 404, type: 'text/plain', body: '404 page not found' }],
    ['a problem document of another program', { status: 404, body: '{"type":"about:blank"}' }],
    ['a page instead of the stream', { status: 200, type: 'text/html', body: '<html>' }],
  ])('asks again, but rarely, after %s', async (_, refusal) => {
    server.refuse = refusal
    start()
    await wait(29_900)
    expect(server.connections).toHaveLength(1)
    expect(handlers.onRefused).toHaveBeenCalledExactlyOnceWith(false)
    // Waits of 30, 60, 120, 240 and then 300 s, each up to half longer.
    await wait(3_570_000)
    expect(server.connections.length).toBeGreaterThanOrEqual(9)
    expect(server.connections.length).toBeLessThanOrEqual(15)
    server.refuse = undefined
    await openWithin(451)
  })

  it('asks again within a minute after the 404 of a proxy, however often the connection was lost before', async () => {
    server.refuse = 'offline'
    start()
    await wait(120_000)
    server.refuse = { status: 404, type: 'text/plain', body: '404 page not found' }
    for (let second = 0; second < 61 && handlers.onRefused.mock.calls.length === 0; second++) await wait(1_000)
    server.refuse = undefined
    await openWithin(61)
  })

  it.each([429, 503])('waits as long as Retry-After says after status %i', async (status) => {
    server.refuse = { status, headers: { 'Retry-After': '30' } }
    start()
    await wait(29_900)
    expect(server.connections).toHaveLength(1)
    expect(handlers.onRefused).toHaveBeenCalledExactlyOnceWith(false)
    await wait(600_000)
    expect(server.connections.length).toBeLessThan(21)
    server.refuse = undefined
    await openWithin(100)
  })

  it('stops for good when closed, connected or waiting', async () => {
    start()
    await wait(0)
    stream.close()
    await wait(60_000)
    expect(server.connections).toHaveLength(1)
    expect(server.open).toHaveLength(0)
    expect(handlers.onDown).not.toHaveBeenCalled()

    server.refuse = 'offline'
    start()
    await wait(0)
    stream.close()
    await wait(60_000)
    expect(server.connections).toHaveLength(2)
  })
})
