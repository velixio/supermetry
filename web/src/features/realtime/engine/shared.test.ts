import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from 'vitest'

import type { LiveScope } from '../liveConnection'
import { fakeTime, FakeServer, sentMessages, shareBrowser, snapshot } from './fakes'
import type { Frame } from './frames'
import { joinStream } from './shared'

type Tab = { frames: Frame[]; onDown: Mock; onRefused: Mock; leave: () => void; active: () => number | undefined }
const scope: LiveScope = { userId: 1, session: '', orgId: 3, siteId: 7 }

describe('joinStream', () => {
  let server: FakeServer
  let tabs: Tab[]
  const wait = (ms = 0) => vi.advanceTimersByTimeAsync(ms)

  function tab(overrides: Partial<LiveScope> = {}): Tab {
    const frames: Frame[] = []
    const onDown = vi.fn()
    const onRefused = vi.fn()
    const leave = joinStream({ ...scope, ...overrides }, { onFrame: (frame) => frames.push(frame), onDown, onRefused })
    const created = { frames, onDown, onRefused, leave, active: () => (frames.at(-1)?.data as { active_visitors?: number } | undefined)?.active_visitors }
    tabs.push(created)
    return created
  }

  beforeEach(() => {
    fakeTime()
    tabs = []
    server = new FakeServer()
    vi.stubGlobal('fetch', server.fetch)
    shareBrowser()
  })
  afterEach(() => {
    tabs.forEach(({ leave }) => leave())
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it('shares one connection, and a later tab gets the current state at once', async () => {
    const first = tab()
    await wait()
    server.last.send('snapshot', snapshot(7, 2))
    server.last.send('delta', { site_id: 7, active_visitors: 3 })
    await wait()
    const second = tab()
    await wait(1_000)
    expect(server.connections).toHaveLength(1)
    expect(second.active()).toBe(3)

    server.last.send('delta', { site_id: 7, active_visitors: 4 })
    await wait()
    expect([first.active(), second.active()]).toEqual([4, 4])
  })

  it('hands over to the next tab when the leader closes', async () => {
    const first = tab()
    const second = tab()
    const third = tab()
    await wait(1_000)
    expect(server.open).toHaveLength(1)
    first.leave()
    await wait()
    expect(server.connections).toHaveLength(2)
    expect(server.open).toHaveLength(1)
    server.last.send('snapshot', snapshot(7, 5))
    await wait()
    expect([first.active(), second.active(), third.active()]).toEqual([undefined, 5, 5])

    second.leave()
    third.leave()
    await wait()
    expect(server.open).toHaveLength(0)
  })

  it('asks for the sites of all tabs, and gives each tab only its own', async () => {
    const first = tab()
    await wait()
    const other = tab({ siteId: 8 })
    await wait(300)
    expect(server.open).toHaveLength(1)
    expect(server.last.url.searchParams.getAll('site_id')).toEqual(['7', '8'])
    expect(first.onDown).not.toHaveBeenCalled()
    server.last.send('snapshot', snapshot(7, 1))
    server.last.send('snapshot', snapshot(8, 9))
    await wait()
    expect(first.frames.map((frame) => frame.data.site_id)).toEqual([7])
    expect(other.frames.map((frame) => frame.data.site_id)).toEqual([8])
  })

  it('never crosses users, sessions as another user, or organizations', async () => {
    const mine = tab()
    const others = [tab({ userId: 2 }), tab({ session: '2026-01-01T01:00:00Z' }), tab({ orgId: 4 })]
    await wait(1_000)
    expect(server.open).toHaveLength(4)
    server.connections[0]!.send('snapshot', snapshot(7, 42))
    await wait()
    expect(mine.active()).toBe(42)
    for (const other of others) expect(other.frames).toEqual([])
    const carriers = sentMessages.filter(({ data }) => (data as { type: string }).type === 'frame')
    expect(new Set(carriers.map(({ channel }) => channel)).size).toBe(1)
  })

  it('sends nothing after leaving, even when a frame was on its way', async () => {
    const first = tab()
    tab()
    await wait(1_000)
    server.last.send('snapshot', snapshot(7, 1))
    sentMessages.length = 0
    first.leave()
    await wait()
    expect(sentMessages).toEqual([])
    expect(first.frames).toEqual([])
  })

  const refuseSite = (site: number) => { server.refuse = (url) => url.searchParams.getAll('site_id').includes(String(site)) ? { status: 404 } : undefined }
  const askedSites = () => server.last.url.searchParams.getAll('site_id')
  /** Until a connection is open; the delay before a retry is random. */
  const opened = async () => {
    for (let i = 0; i < 100 && server.open.length === 0; i++) await wait(100)
    expect(server.open).toHaveLength(1)
  }

  it('goes on without a site that the server refuses, and tells only its tabs', async () => {
    refuseSite(8)
    const other = tab()
    const denied = tab({ siteId: 8 })
    await wait()
    await opened()
    expect(server.probes.sort()).toEqual(['7', '8'])
    expect(askedSites()).toEqual(['7'])
    server.last.send('snapshot', snapshot(7, 1))
    server.last.send('heartbeat', {})
    await wait(20_000)
    expect(other.frames).toHaveLength(2)
    expect(other.onRefused).not.toHaveBeenCalled()
    expect(denied.frames).toEqual([])
    expect(denied.onRefused).toHaveBeenCalledTimes(1)
  })

  it('waits longer each time when the stream is refused but every site is allowed', async () => {
    const other = tab()
    tab({ siteId: 8 })
    const fetch = server.fetch
    vi.stubGlobal('fetch', async (...args: Parameters<FakeServer['fetch']>) => {
      server.refuse = args[1]?.method === 'HEAD' ? undefined : { status: 404 }
      return fetch(...args)
    })
    await wait(100)
    expect(server.connections).toHaveLength(1)
    expect(other.onRefused).toHaveBeenCalledTimes(1)
    await wait(29_000)
    expect(server.connections).toHaveLength(1)
    // 30 s and at most half more, then 60, 120, 240 and from there on 300.
    await wait(16_100)
    expect(server.connections).toHaveLength(2)
    await wait(58_000 - 15_100)
    expect(server.connections).toHaveLength(2)
    await wait(3_600_000)
    const count = server.connections.length
    expect(count).toBeGreaterThanOrEqual(9)
    expect(count).toBeLessThanOrEqual(16)

    vi.stubGlobal('fetch', fetch)
    server.refuse = undefined
    for (let second = 0; second < 450 && server.open.length === 0; second++) await wait(1_000)
    expect(server.open).toHaveLength(1)
  })

  it('keeps the connection when a tab without access joins, again and again', async () => {
    const allowed = tab()
    await wait(1_000)
    server.last.send('snapshot', snapshot(7, 1))
    refuseSite(8)
    for (let i = 1; i <= 3; i++) {
      const denied = tab({ siteId: 8 })
      await wait(1_000)
      expect(denied.onRefused).toHaveBeenCalledTimes(1)
    }
    expect(server.connections).toHaveLength(1)
    expect(server.open).toHaveLength(1)
    expect(allowed.onDown).not.toHaveBeenCalled()
    // An allowed one that joins together with it is served.
    const late = tab({ siteId: 9 })
    tab({ siteId: 8 })
    await wait(1_000)
    expect(server.connections).toHaveLength(2)
    expect(askedSites()).toEqual(['7', '9'])
    server.last.send('snapshot', snapshot(9, 4))
    await wait()
    expect(late.active()).toBe(4)
  })

  it('hands over when the leader loses access to its own site', async () => {
    const lost = tab()
    const allowed = tab({ siteId: 8 })
    await wait(1_000)
    expect(askedSites()).toEqual(['7', '8'])
    refuseSite(7)
    server.last.end()
    await wait()
    await opened()
    expect(askedSites()).toEqual(['8'])
    expect(lost.onRefused).toHaveBeenCalledTimes(1)
    expect(allowed.onRefused).not.toHaveBeenCalled()
    server.last.send('snapshot', snapshot(8, 3))
    await wait()
    expect(allowed.active()).toBe(3)
  })

  it('takes in a tab on another site after one was refused, and the refused site once it is allowed', async () => {
    refuseSite(8)
    tab()
    const denied = tab({ siteId: 8 })
    await wait()
    await opened()
    denied.leave()
    tab({ siteId: 9 })
    await wait(1_000)
    expect(server.open).toHaveLength(1)
    expect(askedSites()).toEqual(['7', '9'])
    server.refuse = undefined
    tab({ siteId: 8 })
    await wait(1_000)
    expect(askedSites()).toEqual(['7', '9', '8'])
  })

  it('takes in a tab that joined while the server took its time to answer', async () => {
    vi.stubGlobal('fetch', async (...args: Parameters<FakeServer['fetch']>) => {
      await new Promise((resolve) => setTimeout(resolve, 5_000))
      return server.fetch(...args)
    })
    tab()
    await wait(1_000)
    const late = tab({ siteId: 8 })
    // The first answer, the check of the new site and the second connection take 5 s each.
    await wait(15_000)
    expect(server.connections).toHaveLength(2)
    expect(server.open).toHaveLength(1)
    expect(askedSites()).toEqual(['7', '8'])
    server.last.send('snapshot', snapshot(8, 2))
    await wait()
    expect(late.active()).toBe(2)
  })

  it('stays within the sites of one stream without reconnecting forever', async () => {
    for (let site = 100; site < 160; site++) tab({ siteId: site })
    await wait(20_000)
    expect(askedSites()).toHaveLength(50)
    expect(server.connections.length).toBeLessThanOrEqual(2)
  })

  it('asks once for all tabs, and once for a later tab, when the server refuses', async () => {
    server.refuse = { status: 404 }
    const first = tab()
    const second = tab()
    await wait(600_000)
    expect(server.connections).toHaveLength(1)
    const third = tab()
    await wait(600_000)
    expect(server.connections).toHaveLength(2)
    for (const { onRefused } of [first, second, third]) expect(onRefused).toHaveBeenCalledTimes(1)
  })

  it('does not shorten a wait the server asked for when a tab joins', async () => {
    server.refuse = { status: 429, headers: { 'Retry-After': '30' } }
    tab()
    await wait()
    tab({ siteId: 8 })
    tab({ siteId: 9 })
    await wait(29_000)
    expect(server.connections).toHaveLength(1)
  })

  it('uses a connection per tab without Web Locks', async () => {
    Object.defineProperty(navigator, 'locks', { configurable: true, value: undefined })
    tab()
    tab()
    await wait()
    expect(server.open).toHaveLength(2)
  })
})
