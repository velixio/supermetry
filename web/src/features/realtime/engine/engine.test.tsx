import type { PropsWithChildren } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { activity, fakeTime, FakeServer, setHidden, shareBrowser, snapshot, wholeSnapshot } from './fakes'

const { get } = vi.hoisted(() => ({ get: vi.fn() }))
vi.mock('@/lib/api', () => ({ api: { GET: get } }))

// The session lifecycle wraps the fetch it finds first, once.
let server: FakeServer
globalThis.fetch = (...args) => server.fetch(...args)

import { resetAfterLogin } from '@/lib/session-lifecycle'
import { useLiveState, useLiveStream, type LiveScope } from '../liveConnection'
import { liveSummaryKey, pollSummary } from '../liveSummaryKey'
import { realtimePageKey } from '../realtimePageKey'
import { useLiveSummary } from '../useLiveSummary'
import { useRealtimePage } from '../useRealtimePage'

const scope: LiveScope = { userId: 1, session: '', orgId: 3, siteId: 7 }

/** What the polled endpoints answer. */
let polled: number
const page = () => ({ ...snapshot(7, polled), recent_activity: [], top_sources: [{ source: `source ${polled}`, visitors: polled }] })
const calls = (path: string) => get.mock.calls.filter(([url]) => url === path).length
const pagePolls = () => calls('/api/private/realtime')
const summaryPolls = () => calls('/api/private/realtime/summary')

function setup(initial: LiveScope = scope) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={client}>{children}</QueryClientProvider>
  const hook = renderHook((current: LiveScope) => {
    useLiveStream(current)
    return { state: useLiveState(), summary: useLiveSummary(current.siteId).data, page: useRealtimePage(current.siteId).data }
  }, { wrapper, initialProps: initial })
  return { client, ...hook }
}

const wait = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms))
const send = async (...args: Parameters<FakeServer['last']['send']>) => {
  server.last.send(...args)
  await wait()
}

/** Lets time pass on a healthy connection. */
const waitConnected = async (ms: number) => {
  for (let left = ms; left > 0; left -= 15_000) {
    await wait(Math.min(left, 15_000))
    if (left > 15_000) await send('heartbeat', {})
  }
}

describe('live stream in the dashboard', () => {
  beforeEach(async () => {
    await import('./index')
    fakeTime()
    server = new FakeServer()
    shareBrowser()
    setHidden(false)
    polled = 1
    get.mockImplementation(async (path: string) => ({
      data: path.endsWith('summary') ? { active_visitors: polled, visitors_last_30m: polled } : page(),
      response: { status: 200 },
    }))
  })
  afterEach(async () => {
    vi.useRealTimers()
    vi.clearAllMocks()
  })

  async function live() {
    const view = setup()
    await wait(10)
    await send('snapshot', snapshot(7, 1))
    expect(view.result.current.state).toBe('live')
    return view
  }

  it.each([
    ['frame', 1, 4],
    ['frame', -1, 9],
    ['summary', 1, 4],
    ['summary', -1, 9],
  ] as const)('uses server time when the %s arrives first and the frame is offset by %i ms', async (first, offset, expected) => {
    const at = Date.now()
    let answer = () => {}
    get.mockImplementation((path: string) => path.endsWith('summary')
      ? new Promise((resolve) => {
        answer = () => resolve({
          data: { active_visitors: 9, visitors_last_30m: 9 },
          response: new Response(null, { headers: { 'X-Realtime-At': new Date(at).toISOString() } }),
        })
      })
      : Promise.resolve({ data: page(), response: { status: 200 } }))
    const { result, unmount } = setup()
    await wait(10)
    const frame = () => send('snapshot', snapshot(7, 4), new Date(at + offset).toISOString())
    if (first === 'frame') await frame()
    answer()
    await wait(10)
    if (first === 'summary') await frame()
    expect(result.current.summary).toEqual({ active_visitors: expected, visitors_last_30m: expected })
    unmount()
  })

  it('follows a server clock that was set back', async () => {
    const at = Date.now()
    const client = new QueryClient()
    const answer = (ms: number, visitors: number) => pollSummary(client, 1, { active_visitors: visitors, visitors_last_30m: visitors },
      new Response(null, { headers: { 'X-Realtime-At': new Date(ms).toISOString() } }), performance.now())
    client.setQueryData(liveSummaryKey(1), answer(at, 9))
    expect(answer(at - 1_000, 4).active_visitors).toBe(9)
    expect(answer(at - 3_600_000, 4).active_visitors).toBe(4)
  })

  it('keeps the newer summary when the full page also supplies counts', async () => {
    get.mockImplementation(async (path: string) => {
      const summary = path.endsWith('summary')
      const at = new Date(Date.now() - (summary ? 0 : 100)).toISOString()
      if (!summary) await new Promise((resolve) => setTimeout(resolve, 5))
      return {
        data: summary ? { active_visitors: 9, visitors_last_30m: 12 } : page(),
        response: new Response(null, { headers: { 'X-Realtime-At': at } }),
      }
    })
    const { result, unmount } = setup()
    await wait(10)
    expect(result.current.summary).toEqual({ active_visitors: 9, visitors_last_30m: 12 })
    unmount()
  })

  it('shows a frame in both queries and stops their timers', async () => {
    const { result, unmount } = await live()
    // Once after connecting the page is fetched.
    await wait(6_000)
    const before = [pagePolls(), summaryPolls()]
    await waitConnected(120_000)
    expect([pagePolls(), summaryPolls()]).toEqual(before)

    await send('delta', { site_id: 7, active_visitors: 6, top_pages: [{ page: '/new', visitors: 6 }] })
    expect(result.current.summary).toEqual({ active_visitors: 6, visitors_last_30m: 1 })
    expect(result.current.page).toMatchObject({ active_visitors: 6, visitors_last_30m: 1, top_pages: [{ page: '/new', visitors: 6 }] })
    unmount()
  })

  it('keeps both refreshed counts after eight hours asleep with only the header open', async () => {
    const client = new QueryClient()
    const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={client}>{children}</QueryClientProvider>
    const { result, unmount } = renderHook(() => {
      useLiveStream(scope)
      return useLiveSummary(scope.siteId).data
    }, { wrapper })
    await wait(10)
    await send('snapshot', wholeSnapshot(7, 1))
    const connection = server.last
    act(() => setHidden(true))
    vi.setSystemTime(Date.now() + 8 * 3_600_000)
    polled = 99
    act(() => setHidden(false))
    await wait()
    expect(pagePolls()).toBe(0)
    expect(result.current).toEqual({ active_visitors: 99, visitors_last_30m: 99 })
    await send('event', { site_id: 7, items: [activity('/new')], skipped: 0 })
    expect(server.last).toBe(connection)
    expect(result.current).toEqual({ active_visitors: 99, visitors_last_30m: 99 })
    unmount()
  })

  it('updates the summary from frames that carry only the two counts (anonymous tracking)', async () => {
    const { result, unmount } = await live()
    const before = result.current.page
    await send('snapshot', { site_id: 7, active_visitors: 4, visitors_last_30m: 9 })
    expect(result.current.summary).toEqual({ active_visitors: 4, visitors_last_30m: 9 })
    expect(result.current.page).toEqual({ ...before, active_visitors: 4, visitors_last_30m: 9 })
    unmount()
  })

  it('merges changed minutes and keeps the latest 30', async () => {
    const minute = (i: number) => new Date(Date.UTC(2026, 0, 1, 0, i)).toISOString()
    const view = setup()
    await wait(10)
    await send('snapshot', snapshot(7, 1, { visitors_per_minute: Array.from({ length: 30 }, (_, i) => ({ minute: minute(i), visitors: 0 })) }))
    await send('delta', { site_id: 7, visitors_per_minute: [{ minute: minute(29), visitors: 2 }, { minute: minute(30), visitors: 1 }] })
    const minutes = view.result.current.page!.visitors_per_minute
    expect(minutes).toHaveLength(30)
    expect(minutes[0]!.minute).toBe(minute(1))
    expect(minutes.slice(-2).map((item) => item.visitors)).toEqual([2, 1])
    view.unmount()
  })

  it('keeps refreshed lists after an unchanged count from an older server', async () => {
    const { result, unmount } = setup()
    await wait(10)
    await send('snapshot', snapshot(7, 1, { recent_activity: undefined }))
    await wait(6_000)
    const before = pagePolls()
    act(() => setHidden(true))
    vi.setSystemTime(Date.now() + 8 * 3_600_000)
    polled = 99
    act(() => setHidden(false))
    await wait()
    expect(result.current.page!.top_pages[0].visitors).toBe(99)
    await send('delta', { site_id: 7, active_visitors: 99 })
    expect(result.current.page!.top_pages[0].visitors).toBe(99)
    await wait(6_000)
    expect(pagePolls()).toBe(before + 1)
    polled = 100
    await send('delta', { site_id: 7, active_visitors: 100 })
    await wait(200)
    expect(pagePolls()).toBe(before + 2)
    expect(result.current.page!.top_sources[0].source).toBe('source 100')
    unmount()
  })

  it('fetches what the stream lacks once per change, at most every 5 s', async () => {
    const { result, unmount } = await live()
    await wait(14_000)
    const before = pagePolls()
    polled = 2
    await send('event', { site_id: 7, items: [], skipped: 1 })
    await send('delta', { site_id: 7, active_visitors: 2 })
    await wait(200)
    expect(pagePolls()).toBe(before + 1)
    expect(result.current.page!.top_sources).toEqual([{ source: 'source 2', visitors: 2 }])
    for (let i = 0; i < 10; i++) { await send('event', { site_id: 7, items: [], skipped: 1 }); await wait(1_000) }
    expect(pagePolls()).toBeLessThanOrEqual(before + 3)
    unmount()
  })

  describe('with a server that sends the whole page', () => {
    async function liveWhole() {
      const view = setup()
      await wait(10)
      await send('snapshot', wholeSnapshot(7, 1, { recent_activity: [activity('/first')] }))
      return view
    }

    it('resumes both counts by the next snapshot when the tab clock moves forward', async () => {
      const { result, unmount } = await liveWhole()
      const connection = server.last
      const at = () => new Date(Date.now() - 3_600_000).toISOString()
      vi.setSystemTime(Date.now() + 3_600_000)
      for (const active_visitors of [2, 3]) {
        await wait(5_000)
        await send('delta', { site_id: 7, active_visitors }, at())
      }
      await send('snapshot', wholeSnapshot(7, 4), at())
      expect(result.current.page!.active_visitors).toBe(4)
      expect(result.current.summary!.active_visitors).toBe(4)
      for (const active_visitors of [5, 6]) {
        await wait(5_000)
        await send('delta', { site_id: 7, active_visitors }, at())
        expect(result.current.page!.active_visitors).toBe(active_visitors)
        expect(result.current.summary!.active_visitors).toBe(active_visitors)
      }
      expect(server.last).toBe(connection)
      unmount()
    })

    it('lets polling correct both counts while events look old after a forward clock change', async () => {
      const { result, unmount } = await liveWhole()
      const connection = server.last
      const at = () => new Date(Date.now() - 3_600_000).toISOString()
      vi.setSystemTime(Date.now() + 3_600_000)
      polled = 99
      for (let i = 0; i < 6; i++) {
        await wait(5_000)
        await send('event', { site_id: 7, items: [activity(`/${i}`)], skipped: 0 }, at())
      }
      expect(result.current.page!.active_visitors).toBe(99)
      expect(result.current.summary!.active_visitors).toBe(99)
      await send('snapshot', wholeSnapshot(7, 100), at())
      await send('event', { site_id: 7, items: [activity('/new')], skipped: 0 }, at())
      expect(result.current.page!.recent_activity[0].page).toBe('/new')
      expect(result.current.state).toBe('live')
      expect(server.last).toBe(connection)
      unmount()
    })

    it('keeps both counts live when the tab clock moves back', async () => {
      const { result, unmount } = await liveWhole()
      const before = [pagePolls(), summaryPolls()]
      vi.setSystemTime(Date.now() - 3_600_000)
      await wait(5_000)
      await send('delta', { site_id: 7, active_visitors: 2 }, new Date(Date.now() + 3_600_000).toISOString())
      expect(result.current.page!.active_visitors).toBe(2)
      expect(result.current.summary!.active_visitors).toBe(2)
      expect([pagePolls(), summaryPolls()]).toEqual(before)
      unmount()
    })

    it('refreshes on show after three consecutive frames from before sleep', async () => {
      const { result, unmount } = await liveWhole()
      act(() => setHidden(true))
      const at = Date.now()
      await wait(3_000)
      vi.setSystemTime(Date.now() + 8 * 3_600_000)
      polled = 99
      await send('delta', { site_id: 7, active_visitors: 2 }, new Date(at).toISOString())
      await send('event', { site_id: 7, items: [activity('/old')], skipped: 0 }, new Date(at + 1_000).toISOString())
      await send('delta', { site_id: 7, active_visitors: 3 }, new Date(at + 2_000).toISOString())
      act(() => setHidden(false))
      await wait()
      expect(result.current.page!.active_visitors).toBe(99)
      expect(result.current.summary!.active_visitors).toBe(99)
      expect(result.current.page!.recent_activity).toEqual([])
      unmount()
    })

    it.each(['tab', 'network'])('refreshes immediately after sleep when the %s returns', async (wake) => {
      const { result, unmount } = await liveWhole()
      const before = pagePolls()
      expect(result.current.page!.active_visitors).toBe(1)
      if (wake === 'tab') act(() => setHidden(true))
      else window.dispatchEvent(new Event('offline'))
      const start = performance.now()
      vi.setSystemTime(Date.now() + 8 * 3_600_000)
      expect(performance.now()).toBe(start)
      polled = 99
      if (wake === 'tab') act(() => setHidden(false))
      else window.dispatchEvent(new Event('online'))
      await wait()
      expect(pagePolls()).toBe(before + 1)
      expect(result.current.page!.active_visitors).toBe(99)
      await send('heartbeat', {})
      await send('event', { site_id: 7, items: [activity('/new')], skipped: 0 })
      expect(result.current.page!.active_visitors).toBe(99)
      unmount()
    })

    it('refreshes on show even when a pre-sleep delta arrives first', async () => {
      const { result, unmount } = await liveWhole()
      const before = [pagePolls(), summaryPolls()]
      act(() => setHidden(true))
      const old = new Date().toISOString()
      vi.setSystemTime(Date.now() + 8 * 3_600_000)
      polled = 99
      await send('delta', { site_id: 7, active_visitors: 2 }, old)
      act(() => setHidden(false))
      await wait(1_000)
      expect([pagePolls(), summaryPolls()]).toEqual(before.map((count) => count + 1))
      expect(result.current.page!.active_visitors).toBe(99)
      expect(result.current.summary!.active_visitors).toBe(99)
      await send('delta', { site_id: 7, active_visitors: 3 }, old)
      await send('event', { site_id: 7, items: [activity('/new')], skipped: 0 })
      expect(result.current.page!.active_visitors).toBe(99)
      expect(result.current.summary!.active_visitors).toBe(99)
      unmount()
    })

    it.each(['event', 'delta'] as const)('keeps fresh lists and the %s between wake-up answers', async (event) => {
      const { result, unmount } = await liveWhole()
      const before = pagePolls()
      act(() => setHidden(true))
      vi.setSystemTime(Date.now() + 8 * 3_600_000)
      polled = 99
      let answer = () => {}
      get.mockImplementation((path: string) => path.endsWith('summary')
        ? Promise.resolve({ data: { active_visitors: 99, visitors_last_30m: 99 }, response: { status: 200 } })
        : new Promise((resolve) => { answer = () => resolve({ data: page(), response: { status: 200 } }) }))
      act(() => setHidden(false))
      await wait(10)
      expect(result.current.summary!.active_visitors).toBe(99)
      if (event === 'event') await send('event', { site_id: 7, items: [activity('/new')], skipped: 0 })
      else await send('delta', { site_id: 7, active_visitors: 100 })
      answer()
      await wait()
      const count = event === 'event' ? 99 : 100
      expect(result.current.page).toMatchObject({ active_visitors: count, top_pages: [{ visitors: 99 }] })
      expect(result.current.summary!.active_visitors).toBe(count)
      if (event === 'event') expect(result.current.page!.recent_activity[0].page).toBe('/new')
      await send('delta', { site_id: 7, visitors_last_30m: 101 })
      await wait(6_000)
      expect(result.current.page!.top_pages[0].visitors).toBe(99)
      expect(pagePolls()).toBe(before + 1)
      unmount()
    })

    it('keeps the page fresh on return when snapshots keep arriving', async () => {
      const { unmount } = await liveWhole()
      const before = pagePolls()
      act(() => setHidden(true))
      await waitConnected(30_000)
      await send('snapshot', wholeSnapshot(7, 1))
      await wait(10_000)
      act(() => setHidden(false))
      await wait()
      expect(pagePolls()).toBe(before)
      unmount()
    })

    it('asks for nothing after the first answer', async () => {
      const { result, unmount } = await liveWhole()
      const before = pagePolls()
      expect(before).toBe(1)
      for (let i = 0; i < 20; i++) {
        await send('event', { site_id: 7, items: [activity(`/${i}`)], skipped: 0 })
        await send('delta', { site_id: 7, active_visitors: i, top_sources: [{ source: 'from a frame', visitors: i }] })
        await wait(3_000)
      }
      await waitConnected(60_000)
      expect(pagePolls()).toBe(before)
      expect(result.current.page).toMatchObject({ active_visitors: 19, top_sources: [{ source: 'from a frame', visitors: 19 }] })
      unmount()
    })

    it('puts new activity on top of the feed and keeps 50 entries', async () => {
      const { result, unmount } = await liveWhole()
      const feed = () => result.current.page!.recent_activity
      await send('event', { site_id: 7, items: [activity('/newest'), activity('/newer')], skipped: 0 })
      expect(feed().map((item) => item.page)).toEqual(['/newest', '/newer', '/first'])
      expect(feed()[0]).toMatchObject({ city: 'Berlin', device: 'Mobile', browser: 'Safari', source: 'google.com' })
      for (let i = 0; i < 3; i++) await send('event', { site_id: 7, items: Array.from({ length: 20 }, () => activity(`/${i}`)), skipped: 5 })
      expect(feed()).toHaveLength(50)
      expect(feed()[0]!.page).toBe('/2')
      await send('snapshot', wholeSnapshot(7, 1, { recent_activity: [activity('/only')] }))
      expect(feed().map((item) => item.page)).toEqual(['/only'])
      unmount()
    })

    it('asks for nothing after a reconnect or when the page is opened again', async () => {
      const { client, result, unmount } = await liveWhole()
      const before = pagePolls()
      server.last.end()
      await wait()
      for (let i = 0; i < 100 && server.open.length === 0; i++) await wait(100)
      await send('snapshot', wholeSnapshot(7, 4))
      await wait(12_000)
      expect(result.current.page!.active_visitors).toBe(4)
      const again = renderHook(() => useRealtimePage(7), { wrapper: ({ children }: PropsWithChildren) => <QueryClientProvider client={client}>{children}</QueryClientProvider> })
      await wait(200)
      expect(again.result.current.data!.active_visitors).toBe(4)
      expect(pagePolls()).toBe(before)
      again.unmount()
      unmount()
    })

    it('polls again without the stream, and asks when the page is opened then', async () => {
      const { client, unmount } = await liveWhole()
      const before = pagePolls()
      server.refuse = 'offline'
      server.last.end()
      await wait(7_000)
      const again = renderHook(() => useRealtimePage(7), { wrapper: ({ children }: PropsWithChildren) => <QueryClientProvider client={client}>{children}</QueryClientProvider> })
      await wait(100)
      expect(pagePolls()).toBe(before + 1)
      again.unmount()
      await wait(20_000)
      expect(pagePolls()).toBeGreaterThanOrEqual(before + 3)
      unmount()
    })

    it('asks when the page is opened and the server is an older one', async () => {
      const { client, unmount } = setup()
      await wait(10)
      await send('snapshot', snapshot(7, 1))
      await wait(12_000)
      const before = pagePolls()
      const again = renderHook(() => useRealtimePage(7), { wrapper: ({ children }: PropsWithChildren) => <QueryClientProvider client={client}>{children}</QueryClientProvider> })
      await wait(200)
      expect(pagePolls()).toBe(before + 1)
      again.unmount()
      unmount()
    })

    it('recovers without a visit when the first answer fails, and then asks no more', async () => {
      const works = get.getMockImplementation()!
      // It fails after the snapshot, and on a quiet site no other frame follows.
      get.mockImplementation(async (path: string) => {
        await new Promise((resolve) => { setTimeout(resolve, 500) })
        return failing(path)
      })
      const { result, unmount } = setup()
      await wait(10)
      await send('snapshot', wholeSnapshot(7, 5))
      await wait(12_000)
      get.mockImplementation(works)
      await wait(6_000)
      expect(result.current.page).toBeDefined()
      const before = pagePolls()
      await send('delta', { site_id: 7, active_visitors: 7 })
      expect(result.current.page).toMatchObject({ active_visitors: 7, top_sources: [] })
      await waitConnected(12_000)
      expect(pagePolls()).toBe(before)
      unmount()
    })

    it('counts a frame as a fresh answer', async () => {
      const { client, unmount } = await liveWhole()
      await wait(20_000)
      await send('delta', { site_id: 7, active_visitors: 2 })
      expect(Date.now() - client.getQueryState(realtimePageKey(7))!.dataUpdatedAt).toBeLessThan(1_000)
      unmount()
    })

    it('asks again when an older server takes over', async () => {
      const { result, unmount } = await liveWhole()
      await wait(6_000)
      const before = pagePolls()
      server.last.end()
      polled = 2
      await wait()
      for (let i = 0; i < 100 && server.open.length === 0; i++) await wait(100)
      await send('snapshot', snapshot(7, 1))
      await wait(200)
      expect(pagePolls()).toBe(before + 1)
      expect(result.current.page!.top_sources).toEqual([{ source: 'source 2', visitors: 2 }])
      await wait(6_000)
      await send('event', { site_id: 7, items: [{ kind: 'pageview', page: '/x', country_code: '', seconds_ago: 0 }], skipped: 0 })
      await wait(200)
      expect(pagePolls()).toBe(before + 2)
      expect(result.current.page!.recent_activity).toEqual([])
      unmount()
    })
  })

  const failing = async (path: string) => path.endsWith('summary')
    ? { data: { active_visitors: 1, visitors_last_30m: 1 }, response: { status: 200 } }
    : { error: { status: 503, title: 'Service unavailable' }, response: { status: 503 } }

  it.each([['first', false], ['a later', true]])('recovers without a visit when %s answer for the page fails', async (_, later) => {
    const works = get.getMockImplementation()!
    if (!later) get.mockImplementation(failing)
    const { result, unmount } = setup()
    await wait(10)
    if (later) get.mockImplementation(failing)
    await send('snapshot', snapshot(7, 1))
    await wait(12_000)
    await send('heartbeat', {})
    expect(pagePolls()).toBeGreaterThan(1)
    get.mockImplementation(works)
    polled = 3
    await wait(6_000)
    expect(result.current.state).toBe('live')
    expect(result.current.page!.top_sources).toEqual([{ source: 'source 3', visitors: 3 }])
    unmount()
  })

  it.each([401, 403, 404])('shows no late frame after the page was refused with status %i, until it is allowed again', async (status) => {
    const works = get.getMockImplementation()!
    const { client, result, unmount } = await live()
    await wait(6_000)
    get.mockImplementation(async () => ({ error: { status, title: 'Refused' }, response: { status } }))
    await act(() => client.refetchQueries({ queryKey: realtimePageKey(7) }))
    const states = () => [realtimePageKey(7), liveSummaryKey(7)].map((key) => client.getQueryState(key)!.status)
    await send('snapshot', snapshot(7, 66))
    await send('delta', { site_id: 7, active_visitors: 67 })
    await wait(3_000)
    await send('delta', { site_id: 7, active_visitors: 68 })
    expect(states()).toEqual(['error', 'error'])
    expect(result.current.state).toBe('polling')
    expect([result.current.page?.active_visitors, result.current.summary?.active_visitors]).not.toContain(68)

    get.mockImplementation(works)
    polled = 5
    await wait(6_000)
    await send('delta', { site_id: 7, active_visitors: 6 })
    expect(states()).toEqual(['success', 'success'])
    expect(result.current.state).toBe('live')
    expect(result.current.page!.active_visitors).toBe(6)
    expect(result.current.summary!.active_visitors).toBe(6)
    unmount()
  })

  it('fetches the page once after every connection, for what no count shows', async () => {
    const { result, unmount } = await live()
    await wait(12_000)
    const before = pagePolls()
    server.last.end()
    polled = 2
    await wait()
    for (let i = 0; i < 100 && server.open.length === 0; i++) await wait(100)
    await send('snapshot', snapshot(7, 1))
    await wait(200)
    expect(pagePolls()).toBe(before + 1)
    expect(result.current.page!.top_sources).toEqual([{ source: 'source 2', visitors: 2 }])
    await waitConnected(60_000)
    expect(pagePolls()).toBe(before + 1)
    unmount()
  })

  it('fetches after a short time in the background what happened there', async () => {
    const { result, unmount } = await live()
    await wait(6_000)
    const before = pagePolls()
    setHidden(true)
    polled = 2
    await send('event', { site_id: 7, items: [], skipped: 1 })
    await wait(3_000)
    expect(pagePolls()).toBe(before)
    act(() => setHidden(false))
    await send('heartbeat', {})
    await wait(5_000)
    expect(result.current.page!.top_sources).toEqual([{ source: 'source 2', visitors: 2 }])
    unmount()
  })

  it('leaves statistics with filters and date ranges alone', async () => {
    const view = await live()
    const key = ['stats', 7, { filters: [{ dimension: 'country', operator: 'is', values: ['DE'] }] }]
    view.client.setQueryData(key, { rows: [{ visitors: 1 }] })
    const before = view.client.getQueryState(key)
    await send('snapshot', snapshot(7, 99))
    expect(view.client.getQueryState(key)).toEqual(before)
    view.unmount()
  })

  it('does not let an older frame replace a newer answer', async () => {
    const { client, result, unmount } = await live()
    const old = new Date().toISOString()
    await wait(6_000)
    polled = 8
    await act(() => client.refetchQueries({ queryKey: realtimePageKey(7) }))
    await wait()
    await send('delta', { site_id: 7, active_visitors: 2 }, old)
    expect(result.current.page!.active_visitors).toBe(8)
    expect(result.current.summary!.active_visitors).toBe(8)
    await send('delta', { site_id: 7, active_visitors: 9 })
    expect(result.current.page!.active_visitors).toBe(9)
    unmount()
  })

  it('does not let a slow answer replace newer frames', async () => {
    const { client, result, unmount } = await live()
    let answer: () => void = () => undefined
    get.mockImplementation(() => new Promise((resolve) => { answer = () => resolve({ data: page(), response: { status: 200 } }) }))
    void client.refetchQueries({ queryKey: realtimePageKey(7) })
    await wait(1_000)
    await send('delta', { site_id: 7, active_visitors: 5 })
    answer()
    await wait()
    expect(result.current.page!.active_visitors).toBe(5)
    expect(result.current.summary!.active_visitors).toBe(5)
    unmount()
  })

  it('polls again once the stream is down for 10 s, and stops when it is back', async () => {
    const { result, unmount } = await live()
    await wait(6_000)
    const before = pagePolls()
    server.refuse = 'offline'
    server.last.end()
    await wait(5_900)
    expect(result.current.state).toBe('live')
    await wait(200)
    expect(result.current.state).toBe('reconnecting')
    expect(pagePolls()).toBe(before)
    polled = 4
    await wait(4_000)
    expect(result.current.state).toBe('polling')
    expect(result.current.page!.active_visitors).toBe(4)
    await wait(10_000)
    expect(pagePolls()).toBeGreaterThanOrEqual(before + 3)

    server.refuse = undefined
    // Until the next attempt; the client gives up on a connection that stays silent.
    for (let second = 0; second < 60 && server.open.length === 0; second++) await wait(1_000)
    await send('snapshot', snapshot(7, 3))
    expect(result.current.state).toBe('live')
    expect(result.current.page!.active_visitors).toBe(3)
    unmount()
  })

  it('says nothing about an ordinary reconnect', async () => {
    server.retryMs = 5_000
    const { result, unmount } = await live()
    const states = new Set<string>()
    server.last.end()
    await wait()
    for (let i = 0; i < 100 && server.open.length === 0; i++) { await wait(100); states.add(result.current.state) }
    await wait(900)
    await send('snapshot', snapshot(7, 1))
    states.add(result.current.state)
    expect([...states]).toEqual(['live'])
    unmount()
  })

  it('keeps polling when the connection opens but nothing arrives', async () => {
    const { result, unmount } = setup()
    await wait(12_000)
    expect(result.current.state).toBe('polling')
    expect(pagePolls()).toBeGreaterThanOrEqual(3)
    unmount()
  })

  it.each([401, 403, 404, 429])('polls at once and sends no further requests after status %i', async (status) => {
    server.refuse = { status, headers: { 'Retry-After': '30' } }
    const { result, unmount } = setup()
    await wait(20_000)
    expect(result.current.state).toBe('polling')
    expect(server.connections).toHaveLength(1)
    expect(pagePolls()).toBeGreaterThanOrEqual(4)
    unmount()
  })

  it('closes the stream 60 s after the tab is hidden and resumes with fresh data', async () => {
    const { result, unmount } = await live()
    setHidden(true)
    await waitConnected(59_000)
    expect(server.open).toHaveLength(1)
    await wait(1_100)
    expect(server.open).toHaveLength(0)
    const before = pagePolls()
    await wait(600_000)
    expect(server.connections).toHaveLength(1)
    expect(pagePolls()).toBe(before)

    polled = 7
    act(() => setHidden(false))
    await wait(10)
    expect(server.open).toHaveLength(1)
    await send('snapshot', snapshot(7, 7))
    expect(result.current.state).toBe('live')
    expect(result.current.page!.top_sources).toEqual([{ source: 'source 7', visitors: 7 }])
    unmount()
  })

  it('keeps the stream when the tab is hidden only briefly', async () => {
    const { unmount } = await live()
    setHidden(true)
    await waitConnected(30_000)
    act(() => setHidden(false))
    await send('heartbeat', {})
    await waitConnected(60_000)
    expect(server.connections).toHaveLength(1)
    unmount()
  })

  it('follows a switch of the site and ignores late frames of the old one', async () => {
    const { client, result, rerender, unmount } = await live()
    const old = server.last
    old.send('snapshot', snapshot(7, 50))
    rerender({ ...scope, siteId: 8 })
    expect(result.current.state).toBe('connecting')
    await wait(10)
    expect(old.open).toBe(false)
    expect(server.last.url.search).toBe('?site_id=8')
    expect(client.getQueryData(liveSummaryKey(7))).toMatchObject({ active_visitors: 1 })
    await send('snapshot', snapshot(8, 3))
    expect(client.getQueryData(liveSummaryKey(8))).toMatchObject({ active_visitors: 3 })
    unmount()
  })

  it.each<Partial<LiveScope>>([{ userId: 2 }, { session: 'as another user' }, { orgId: 4 }])('opens a new connection for %o', async (change) => {
    const { rerender, unmount } = await live()
    const old = server.last
    rerender({ ...scope, ...change })
    await wait(10)
    expect(old.open).toBe(false)
    expect(server.open).toHaveLength(1)
    expect(server.last.headers.get('X-Supermetry-Org')).toBe(String(change.orgId ?? 3))
    unmount()
  })

  it('stops with the session and does not refill the cleared cache', async () => {
    const { client, unmount } = await live()
    const seen: unknown[] = []
    client.getQueryCache().subscribe(({ query }) => seen.push((query.state.data as { active_visitors?: number } | undefined)?.active_visitors))
    server.last.send('snapshot', snapshot(7, 77))
    act(() => resetAfterLogin())
    await wait(10_000)
    expect(server.open).toHaveLength(0)
    expect(seen).not.toContain(77)
    unmount()
  })
})
