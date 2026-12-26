import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { getReplayData, parseReplayNDJSON } from '@/lib/replay-api'

import { ReplayPlayer } from './ReplayPlayer'

let resizeCallback: ResizeObserverCallback | undefined
const disconnect = vi.fn()

beforeEach(() => {
  resizeCallback = undefined
  disconnect.mockClear()
  vi.stubGlobal('ResizeObserver', class {
    constructor(callback: ResizeObserverCallback) {
      resizeCallback = callback
    }

    observe() {}
    disconnect() { disconnect() }
  })
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const loadRecording = (signal: AbortSignal) => getReplayData(7, '123', signal)

describe('ReplayPlayer', () => {
  it('shows a truncation warning while retaining valid replay events', async () => {
    const mountPlayer = vi.fn(() => () => undefined)
    render(
      <ReplayPlayer
        load={() => Promise.resolve({ events: [{ type: 4, timestamp: 1 }], truncated: true })}
        mountPlayer={mountPlayer}
      />,
    )

    expect(await screen.findByText('Recording truncated')).toBeVisible()
    expect(mountPlayer).toHaveBeenCalledWith(expect.any(HTMLElement), [{ type: 4, timestamp: 1 }])
  })

  it('shows that the recording could not be loaded when the connection breaks', async () => {
    const mountPlayer = vi.fn(() => () => undefined)
    const parts = [new TextEncoder().encode('{"type":4,"timestamp":1}\n')]
    const cutOff = new Response(new ReadableStream({
      pull(stream) {
        const part = parts.shift()
        if (part) stream.enqueue(part)
        else stream.error(new TypeError('network error'))
      },
    }))
    render(<ReplayPlayer load={async () => parseReplayNDJSON(await cutOff.text())} mountPlayer={mountPlayer} />)

    expect(await screen.findByRole('alert')).toHaveTextContent('Could not load replay.')
    expect(screen.queryByLabelText('Loading replay')).not.toBeInTheDocument()
    expect(mountPlayer).not.toHaveBeenCalled()
  })

  it.each([
    ['cannot be reached', 503, 'replay_storage_unavailable', 'The storage for recordings cannot be reached at the moment. Try again in a few minutes.'],
    ['does not have the recording', 404, 'recording_not_found', 'This recording was not found.'],
  ])('says so when the storage %s', async (_, status, code, text) => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ title: 'Title', status, detail: 'English detail', code }), {
      status, headers: { 'Content-Type': 'application/problem+json' },
    })))
    render(<ReplayPlayer load={loadRecording} mountPlayer={() => undefined} />)

    expect(await screen.findByRole('alert')).toHaveTextContent(text)
  })

  it('loads the recording again with the button of the error', async () => {
    const recording = parseReplayNDJSON('{"type":4,"data":{"width":800,"height":600},"timestamp":1}\n')
    const load = vi.fn<() => Promise<typeof recording>>().mockRejectedValueOnce(new Error('The storage is away.')).mockResolvedValue(recording)
    const mountPlayer = vi.fn(() => () => undefined)
    render(<ReplayPlayer load={load} mountPlayer={mountPlayer} />)

    fireEvent.click(await screen.findByRole('button', { name: 'Try again' }))

    await waitFor(() => expect(mountPlayer).toHaveBeenCalledTimes(1))
    expect(load).toHaveBeenCalledTimes(2)
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('resizes the mounted replay when its available stage changes', async () => {
    const resize = vi.fn()
    const mountPlayer = vi.fn(() => ({ goto: vi.fn(), resize }))
    const view = render(
      <ReplayPlayer
        load={() => Promise.resolve({
          events: [{ type: 4, timestamp: 1, data: { width: 1440, height: 900 } }],
          truncated: false,
        })}
        mountPlayer={mountPlayer}
      />,
    )
    await waitFor(() => expect(mountPlayer).toHaveBeenCalled())

    resizeCallback?.(
      [{ contentRect: { width: 800, height: 600 } } as ResizeObserverEntry],
      {} as ResizeObserver,
    )

    expect(resize).toHaveBeenCalledWith({ width: 800, height: 600 })
    view.unmount()
    expect(disconnect).toHaveBeenCalledOnce()
  })

	 it('rehydrates referenced stylesheets before mounting playback', async () => {
		const mountPlayer = vi.fn(() => () => undefined)
		const fetchCSS = vi.fn().mockResolvedValue('body { color: navy; }')
		render(
			<ReplayPlayer
				load={() => Promise.resolve({
					events: [{ type: 2, data: { node: { attributes: { _cssRef: 'abc123' } } } }],
					truncated: false,
				})}
				fetchCSS={fetchCSS}
				mountPlayer={mountPlayer}
			/>,
		)

		await waitFor(() => {
			expect(fetchCSS).toHaveBeenCalledWith('abc123', expect.any(AbortSignal), expect.any(Function))
			expect(mountPlayer).toHaveBeenCalledWith(expect.any(HTMLElement), [
				{ type: 2, data: { node: { attributes: { _cssText: 'body { color: navy; }' } } } },
			])
		})
	})

  it('plays without the style sheets that cannot be loaded, says so and loads them again', async () => {
    const mountPlayer = vi.fn(() => () => undefined)
    const fetchCSS = vi.fn<(hash: string) => Promise<string>>().mockRejectedValueOnce(new Error('The storage is away.')).mockResolvedValue('a{}')
    const load = () => Promise.resolve({ events: [{ type: 2, data: { node: { attributes: { _cssRef: 'abc123' } } } }], truncated: false })
    render(<ReplayPlayer load={load} fetchCSS={fetchCSS} mountPlayer={mountPlayer} />)

    expect(await screen.findByRole('status')).toHaveTextContent('the page may look different')
    expect(mountPlayer).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))

    await waitFor(() => expect(mountPlayer).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(screen.queryByLabelText('Loading replay')).not.toBeInTheDocument())
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  })

  it('asks only for the missing style sheets again, and stops their download when it closes', async () => {
    const signals: AbortSignal[] = []
    const fetchCSS = vi.fn((hash: string, signal: AbortSignal) => {
      if (hash === 'here') return Promise.resolve('a{}')
      signals.push(signal)
      return signals.length === 1 ? Promise.reject(new Error('The storage is away.')) : new Promise<string>(() => {})
    })
    const load = () => Promise.resolve({ events: ['here', 'away'].map((hash) => ({ attributes: { _cssRef: hash } })), truncated: false })
    const view = render(<ReplayPlayer load={load} fetchCSS={fetchCSS} mountPlayer={() => () => undefined} />)

    fireEvent.click(await screen.findByRole('button', { name: 'Try again' }))

    await waitFor(() => expect(signals).toHaveLength(2))
    expect(fetchCSS.mock.calls.map(([hash]) => hash)).toEqual(['here', 'away', 'away'])
    expect(signals[1].aborted).toBe(false)
    view.unmount()
    expect(signals[1].aborted).toBe(true)
  })
})
