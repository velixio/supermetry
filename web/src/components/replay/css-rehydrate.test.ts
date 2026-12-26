import { afterEach, describe, expect, it, vi } from 'vitest'

import { rehydrateCSS, styleSheetWait } from './css-rehydrate'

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
    expect(fetchCSS).toHaveBeenCalledWith('abc123')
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
})
