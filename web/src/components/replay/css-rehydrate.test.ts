import { afterEach, describe, expect, it, vi } from 'vitest'

import { rehydrateCSS, styleSheetLimit, styleSheetWait, type FetchCSS } from './css-rehydrate'

afterEach(() => { vi.useRealTimers() })

describe('rehydrateCSS', () => {
  it('round-trips snapshots and fetches each stylesheet once', async () => {
    const css = '.shared { color: rebeccapurple; }'
    const original = [
      {
        type: 2,
        data: {
          node: {
            type: 0,
            childNodes: [
              { type: 2, attributes: { rel: 'stylesheet', _cssText: css } },
              { type: 2, attributes: { media: 'screen', _cssText: css } },
            ],
          },
        },
        timestamp: 1,
      },
    ]
    const deduplicated = structuredClone(original)
    for (const node of deduplicated[0].data.node.childNodes) {
      delete (node.attributes as { _cssText?: string })._cssText
      Object.assign(node.attributes, { _cssRef: 'abc123' })
    }
    const fetchCSS = vi.fn().mockResolvedValue(css)

    const restored = await rehydrateCSS(deduplicated, fetchCSS)

    expect(restored).toEqual({ events: original, complete: true })
    expect(fetchCSS).toHaveBeenCalledOnce()
    expect(fetchCSS).toHaveBeenCalledWith('abc123', expect.any(AbortSignal), expect.any(Function))
  })

  it('plays without a stylesheet that cannot be fetched instead of failing the replay', async () => {
    const events = [
      { type: 2, data: { node: { attributes: { _cssRef: 'missing' }, childNodes: [{ attributes: { _cssRef: 'ok' } }] } } },
    ]
    const { events: result, complete } = await rehydrateCSS(events, async (hash) => {
      if (hash === 'missing') throw new Error('Request failed (404)')
      return 'body{color:red}'
    })
    const root = result[0].data.node as { attributes: Record<string, unknown>; childNodes: { attributes: Record<string, unknown> }[] }
    expect(root.attributes).not.toHaveProperty('_cssRef')
    expect(root.attributes).not.toHaveProperty('_cssText')
    expect(root.childNodes[0].attributes._cssText).toBe('body{color:red}')
    expect(complete).toBe(false)
  })

  it('does not wait long for a stylesheet that does not come', async () => {
    vi.useFakeTimers()
    const node = (hash: string) => ({ attributes: { _cssRef: hash } as Record<string, unknown> })
    const events = [node('slow'), node('silent')]
    let slow = (_: string) => {}
    let silent = (_: string) => {}
    const fetchCSS = (hash: string) => new Promise<string>((resolve) => { if (hash === 'slow') slow = resolve; else silent = resolve })
    const done = vi.fn()
    const result = rehydrateCSS(events, fetchCSS).then((value) => { done(); return value })

    await vi.advanceTimersByTimeAsync(styleSheetWait - 1)
    slow('a{}') // one that arrives gives the others new time
    await vi.advanceTimersByTimeAsync(styleSheetWait - 1)
    expect(done).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1)

    expect(done).toHaveBeenCalled()
    expect(await result).toEqual({ events: [{ attributes: { _cssText: 'a{}' } }, { attributes: {} }], complete: false })
    silent('b{}') // the player already has the events
    await vi.advanceTimersByTimeAsync(1)
    expect(events[1].attributes).toEqual({})
  })

  /** A server that sends one piece a second, `pieces` of them, and closes after the last one if `closes`. */
  function slowServer(pieces: number, closes = true) {
    const cancelled: string[] = []
    const fetchCSS = vi.fn<FetchCSS>((hash, signal, arrived) => new Promise((resolve, reject) => {
      let sent = 0
      const timer = setInterval(() => {
        if (sent === pieces) return
        sent += 1
        arrived()
        if (sent === pieces && closes) { clearInterval(timer); resolve(`${hash}{}`) }
      }, 1_000)
      signal.addEventListener('abort', () => { clearInterval(timer); cancelled.push(hash); reject(signal.reason as Error) })
    }))
    return { fetchCSS, cancelled }
  }
  const sheet = (hash: string) => ({ attributes: { _cssRef: hash } as Record<string, unknown> })

  it('waits for style sheets that come slowly but steadily', async () => {
    vi.useFakeTimers()
    const events = [sheet('a'), sheet('b')]
    const result = rehydrateCSS(events, slowServer(20).fetchCSS)
    await vi.advanceTimersByTimeAsync(20_000)
    expect(await result).toEqual({ events: [{ attributes: { _cssText: 'a{}' } }, { attributes: { _cssText: 'b{}' } }], complete: true })
  })

  it('cancels a style sheet that stops in the middle, and keeps those that arrived for the next try', async () => {
    vi.useFakeTimers()
    const whole = slowServer(1)
    const stuck = slowServer(3, false)
    const fetchCSS: FetchCSS = (hash, ...rest) => (hash === 'whole' ? whole : stuck).fetchCSS(hash, ...rest)
    const sheets = new Map<string, string>()
    const done = vi.fn()
    const result = rehydrateCSS([sheet('whole'), sheet('stuck')], fetchCSS, { sheets })
    void result.then(done)
    await vi.advanceTimersByTimeAsync(3_000 + styleSheetWait - 1)
    expect(done).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1)
    expect(await result).toEqual({ events: [{ attributes: { _cssText: 'whole{}' } }, { attributes: {} }], complete: false })
    expect(stuck.cancelled).toEqual(['stuck'])

    const next = vi.fn<FetchCSS>().mockResolvedValue('stuck{}')
    expect(await rehydrateCSS([sheet('whole'), sheet('stuck')], next, { sheets })).toEqual({
      events: [{ attributes: { _cssText: 'whole{}' } }, { attributes: { _cssText: 'stuck{}' } }], complete: true,
    })
    expect(next.mock.calls.map(([hash]) => hash)).toEqual(['stuck'])
  })

  it('does not wait for ever for a style sheet that trickles in', async () => {
    vi.useFakeTimers()
    const { fetchCSS, cancelled } = slowServer(Infinity)
    const done = vi.fn()
    void rehydrateCSS([sheet('endless')], fetchCSS).then(done)
    await vi.advanceTimersByTimeAsync(styleSheetLimit - 1)
    expect(done).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1)
    expect(done).toHaveBeenCalledWith(expect.objectContaining({ complete: false }))
    expect(cancelled).toEqual(['endless'])
  })

  it('cancels the downloads when the player closes', async () => {
    const { fetchCSS, cancelled } = slowServer(1, false)
    const player = new AbortController()
    const result = rehydrateCSS([sheet('a')], fetchCSS, { signal: player.signal })
    player.abort()
    expect((await result).complete).toBe(false)
    expect(cancelled).toEqual(['a'])
  })
})
