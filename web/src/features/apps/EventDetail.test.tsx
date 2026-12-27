import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

vi.mock('@tanstack/react-router', () => ({ Link: ({ children, to }: { children: React.ReactNode; to: string }) => <a href={to}>{children}</a> }))
const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))

import { ApiProblem } from '@/lib/apiProblem'
import { browserZone } from '@/lib/localTime'

import { EventBodyView, EventDetail } from './EventDetail'
import { renderWithQuery } from './testing'

const body = {
  message: 'checkout failed',
  exceptions: [
    { type: 'TypeError', value: 'x is undefined', mechanism: { type: 'onerror', handled: false }, frames: [
      { filename: 'node_modules/lib/index.js', function: 'dispatch', lineno: 10, in_app: false },
      { filename: 'src/cart.ts', function: 'pay', lineno: 42, colno: 7, in_app: true, context_line: 'total.value()', pre_context: ['const total = cart.total'], post_context: ['return 1'] },
    ] },
    { type: 'RangeError', value: 'cause value', frames: [] },
  ],
  breadcrumbs: [{ timestamp: '2026-11-14T10:00:01Z', type: 'navigation', category: 'navigation', level: 'info', message: 'to /cart' }],
  contexts: { os: { name: 'Windows', version: '11' }, browser: { name: 'Chrome' } },
  request: { method: 'GET', url: '/cart' },
  tags: { channel: 'beta' },
  attachments: [{ name: 'log.txt', type: 'text/plain', size: 12 }],
  sdk: { name: 'sentry.javascript.browser', version: '8.0.0' },
}

afterEach(cleanup)

// As minified code arrives: no source lines.
const minified = { ...body, exceptions: [{ type: 'TypeError', frames: [{ filename: 'app.min.js', lineno: 1, colno: 4242, in_app: true }] }] }

describe('EventBodyView', () => {
  it('renders the exception chain with in-app frames highlighted, breadcrumbs, contexts and tags', () => {
    render(<EventBodyView body={body} />)
    expect(screen.getByText('TypeError')).toBeInTheDocument()
    expect(screen.getByText('unhandled')).toBeInTheDocument()
    expect(screen.getByText('RangeError')).toBeInTheDocument()
    const frames = within(screen.getByLabelText('Stack frames for TypeError')).getAllByRole('listitem')
    // The crash site comes first.
    expect(frames[0]).toHaveAttribute('data-in-app', 'true')
    expect(frames[0]).toHaveTextContent('src/cart.ts:42:7')
    expect(frames[0]).toHaveTextContent('total.value()')
    expect(frames[1]).toHaveAttribute('data-in-app', 'false')
    expect(within(screen.getByLabelText('Breadcrumbs')).getByText('to /cart')).toBeInTheDocument()
    expect(screen.getByText('Windows')).toBeInTheDocument()
    expect(screen.getByText('Chrome')).toBeInTheDocument()
    expect(screen.getByLabelText('Tags')).toHaveTextContent('channel: beta')
    expect(screen.getByText(/log\.txt/)).toBeInTheDocument()
    expect(screen.getByText(/sentry\.javascript\.browser 8\.0\.0/)).toBeInTheDocument()
  })

  it('warns when source maps are missing for the release and links to the upload guide', () => {
    render(<EventBodyView body={{ ...minified, release: '1.4.2', symbolication: 'missing' }} />)
    const banner = screen.getByRole('status', { name: 'Source maps' })
    expect(banner).toHaveTextContent('Source maps missing for release 1.4.2')
    expect(within(banner).getByRole('link', { name: /upload source maps/i })).toHaveAttribute('href', expect.stringContaining('docs/guide/source-maps.md'))
    cleanup()
    render(<EventBodyView body={{ ...minified, release: '1.4.2', symbolication: 'partial' }} />)
    expect(screen.getByRole('status', { name: 'Source maps' })).toHaveTextContent('Some frames could not be resolved')
    cleanup()
    render(<EventBodyView body={{ ...minified, release: '1.4.2', symbolication: 'ok' }} />)
    expect(screen.queryByRole('status', { name: 'Source maps' })).not.toBeInTheDocument()
    cleanup()
    render(<EventBodyView body={{ ...minified, symbolication: 'missing' }} />)
    expect(screen.getByRole('status', { name: 'Source maps' })).toHaveTextContent('Source maps missing for this release')
  })

  it('does not ask for source maps when the frames already show their source', () => {
    const banner = (contextLine: string, symbolication = 'missing') => {
      cleanup()
      render(<EventBodyView body={{ symbolication, exceptions: [{ type: 'Error', frames: [{ filename: 'node_modules/lib.js', lineno: 1, in_app: false }, { filename: 'src/cart.js', lineno: 3, in_app: true, context_line: contextLine }] }] }} />)
      return screen.queryByRole('status', { name: 'Source maps' })
    }
    expect(banner('  return cart.total.value()')).not.toBeInTheDocument()
    expect(banner('  return cart.total.value()', 'partial')).not.toBeInTheDocument()
    // A minified line is cut by the server or by the SDK: it is there, but nobody can read it.
    expect(banner('a'.repeat(200))).toBeInTheDocument()
    expect(banner('{snip} e.exports=function(t){return t.total.value()} {snip}')).toBeInTheDocument()
    cleanup()
    render(<EventBodyView body={{ symbolication: 'partial', exceptions: [{ frames: [{ in_app: true, context_line: 'pay()' }, { in_app: true, filename: 'app.min.js', lineno: 1 }] }] }} />)
    expect(screen.getByRole('status', { name: 'Source maps' })).toBeInTheDocument()
  })

  it('shows the stack of a message without calling it an error with no message', () => {
    render(<EventBodyView body={{ message: 'cart is empty', exceptions: [{ thread: {}, frames: [{ filename: 'main.go', function: 'handleCheckout', lineno: 67 }] }] }} />)
    expect(screen.getByLabelText('Stack frames for error')).toHaveTextContent('main.go:67')
    expect(screen.getByLabelText('Stack frames for error')).toHaveTextContent('handleCheckout')
    expect(screen.queryByText('No message')).not.toBeInTheDocument()
    cleanup()
    render(<EventBodyView body={{ message: 'm', exceptions: [{ thread: { name: 'worker-1' }, frames: [{}] }] }} />)
    expect(screen.getByText('worker-1')).toBeInTheDocument()
  })

  it('tolerates missing fields', () => {
    render(<EventBodyView body={{ exceptions: [{ frames: [{}] }], breadcrumbs: 'bad', contexts: { os: null } }} />)
    expect(screen.getByText('Error')).toBeInTheDocument()
    expect(screen.getByText('<unknown>')).toBeInTheDocument()
    cleanup()
    render(<EventBodyView body={null} />)
    expect(screen.getByText('This event has no stored detail.')).toBeInTheDocument()
  })
})

describe('EventDetail', () => {
  it('loads the body from the private API', async () => {
    privateRequest.mockResolvedValue({ event_id: 'abc123', ts: '2026-11-14T10:00:00Z', body })
    renderWithQuery(<EventDetail org="acme" site="web" siteId={7} issueId={3} timezone="America/New_York" eventId="abc123" />)
    expect(await screen.findByText('checkout failed')).toBeInTheDocument()
    expect(privateRequest).toHaveBeenCalledWith('GET', '/api/private/sites/7/app/events/abc123', { signal: expect.any(AbortSignal) })
  })

  it('shows breadcrumbs in the time zone of the project, like the event itself', async () => {
    privateRequest.mockResolvedValue({ event_id: 'abc123', ts: '2026-11-14T15:45:02+05:45', body: { breadcrumbs: [{ timestamp: 1794650401, message: 'to /cart' }, { timestamp: 1794632400, message: 'midnight' }] } })
    renderWithQuery(<EventDetail org="acme" site="web" siteId={7} issueId={3} timezone="America/New_York" eventId="abc123" />)
    const crumbs = within(await screen.findByLabelText('Breadcrumbs')).getAllByRole('listitem')
    expect(screen.getByText(/Nov 14, 2026, 5:00:02 AM/)).toBeInTheDocument()
    expect(crumbs[0]).toHaveTextContent('05:00:01')
    expect(crumbs[1]).toHaveTextContent('00:00:00')
  })

  it('names the zone of the project once, only when the browser has another time', async () => {
    privateRequest.mockResolvedValue({ event_id: 'abc123', ts: '2026-11-14T10:00:00Z', body })
    const first = renderWithQuery(<EventDetail org="acme" site="web" siteId={7} issueId={3} timezone="Asia/Kolkata" eventId="abc123" />)
    expect(await screen.findAllByText('Times in Asia/Kolkata')).toHaveLength(1)
    first.unmount()
    renderWithQuery(<EventDetail org="acme" site="web" siteId={7} issueId={3} timezone={browserZone()} eventId="abc123" />)
    expect(await screen.findByText('checkout failed')).toBeInTheDocument()
    expect(screen.queryByText(/^Times in/)).not.toBeInTheDocument()
  })

  it('offers "View trace" only when the event has a trace id', async () => {
    privateRequest.mockResolvedValue({ event_id: 'abc123', ts: '2026-11-14T10:00:00Z', trace_id: 'a'.repeat(32), body })
    const first = renderWithQuery(<EventDetail org="acme" site="web" siteId={7} issueId={3} timezone="America/New_York" eventId="abc123" />)
    expect(await screen.findByRole('link', { name: 'View trace' })).toHaveAttribute('href', '/app/$org/$site/traces/$trace')
    expect(screen.getByRole('link', { name: 'View logs' })).toHaveAttribute('href', '/app/$org/$site/obs/logs')
    first.unmount()
    privateRequest.mockResolvedValue({ event_id: 'def456', ts: '2026-11-14T10:00:00Z', body })
    renderWithQuery(<EventDetail org="acme" site="web" siteId={7} issueId={3} timezone="America/New_York" eventId="def456" />)
    expect(await screen.findByText('checkout failed')).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'View trace' })).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'View logs' })).not.toBeInTheDocument()
  })

  it('does not call an event missing when loading it took too long', async () => {
    privateRequest.mockRejectedValueOnce(new ApiProblem(503, { type: 'https://supermetry.com/problems/query-timeout', detail: 'This took too long' })).mockResolvedValue({ event_id: 'abc123', ts: '2026-11-14T10:00:00Z', body })
    renderWithQuery(<EventDetail org="acme" site="web" siteId={7} issueId={3} timezone="America/New_York" eventId="abc123" />)
    expect((await screen.findByRole('alert')).querySelector('p')?.textContent).toBe('This took too long')
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByText('checkout failed')).toBeInTheDocument()
  })

  it('explains an event whose body has aged out', async () => {
    privateRequest.mockRejectedValue(new Error('event not found'))
    renderWithQuery(<EventDetail org="acme" site="web" siteId={7} issueId={3} timezone="America/New_York" eventId="old" />)
    expect(await screen.findByRole('alert')).toHaveTextContent('kept for 30 days')
  })
})

describe('ProGuard preview', () => {
  const source = { siteId: 7, eventId: 'crash' }
  const mapping = { kind: 'proguard', debug_id: '6a1b8c0e-3d5f-3e2a-9b47-0c1d2e3f4a5b' }
  const stored = {
    platform: 'java', symbolication: 'missing', missing_debug: [mapping],
    exceptions: [{ type: 'f', frames: [{ module: 'a.b.c', function: 'd' }] }],
  }

  it('resolves only on request, keeps focus and switches traces locally', async () => {
    let finish!: (value: unknown) => void
    privateRequest.mockClear().mockReturnValueOnce(new Promise((resolve) => { finish = resolve }))
    const { rerender } = render(<EventBodyView body={stored} source={source} />)
    const button = screen.getByRole('button', { name: 'Resolve stack trace' })
    expect(privateRequest).not.toHaveBeenCalled()
    button.focus()
    expect(button).toBeInstanceOf(HTMLButtonElement)
    expect(fireEvent.keyDown(button, { key: 'Enter', repeat: true })).toBe(false)
    expect(fireEvent.keyDown(button, { key: 'Enter' })).toBe(true)
    fireEvent.click(button, { detail: 0 })
    expect(button).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByText('Resolving stack trace…')).toHaveAttribute('role', 'status')
    fireEvent.click(button)
    expect(privateRequest).toHaveBeenCalledOnce()
    expect(privateRequest).toHaveBeenCalledWith('GET', '/api/private/sites/7/app/events/crash?resolve=proguard', { signal: expect.any(AbortSignal) })
    finish({ event_id: 'crash', preview: { outcome: 'resolved', exceptions: [{ type: 'PaymentException', frames: [{ filename: 'Checkout.kt', lineno: 42 }] }] } })
    expect(await screen.findByText('Checkout.kt:42')).toBeInTheDocument()
    expect(screen.getByText('Showing preview frames.')).toHaveAttribute('role', 'status')
    expect(screen.getByText('Issue groups and counts stay the same.')).toBeInTheDocument()
    expect(screen.queryByText('a.b.c')).toBeNull()
    expect(button).toHaveFocus()
    expect(button).toHaveAccessibleName('Show stored trace')
    fireEvent.click(button)
    expect(screen.getByText('a.b.c')).toBeInTheDocument()
    expect(button).toHaveFocus()
    expect(button).toHaveAccessibleName('Show preview')
    fireEvent.click(button)
    expect(screen.getByText('Checkout.kt:42')).toBeInTheDocument()
    expect(privateRequest).toHaveBeenCalledOnce()
    rerender(<EventBodyView body={stored} source={{ ...source, eventId: 'other' }} />)
    expect(screen.queryByText('Checkout.kt:42')).toBeNull()
  })

  it('keeps the stored frames and announces failures without retrying', async () => {
    privateRequest.mockClear().mockResolvedValueOnce({ event_id: 'crash', preview: { outcome: 'missing' } })
      .mockResolvedValueOnce({ event_id: 'crash', preview: { outcome: 'timeout' } }).mockRejectedValueOnce(new Error())
    render(<EventBodyView body={stored} source={source} />)
    const button = screen.getByRole('button', { name: 'Resolve stack trace' })
    button.focus()
    for (const message of ['The mapping is not available yet.', 'The mapping lookup timed out.', 'Could not resolve this stack trace.']) {
      fireEvent.click(button)
      expect(await screen.findByText(message)).toHaveAttribute('role', 'status')
      expect(screen.getByText('a.b.c')).toBeInTheDocument()
      expect(button).toHaveFocus()
    }
    expect(privateRequest).toHaveBeenCalledTimes(3)
  })

  it('hides the action for unsupported or ambiguous traces', () => {
    for (const change of [
      { unfinished: true }, { symbolication: 'partial' }, { symbolication: 'ok' }, { platform: 'javascript' }, { platform: 'native' },
      { missing_debug: [] }, { missing_debug: [mapping, { ...mapping, debug_id: '11111111-2222-3333-4444-555555555555' }] }, { missing_debug: [{ ...mapping, kind: 'elf' }] },
      { missing_debug: [{ ...mapping, debug_id: 'bad' }] }, { exceptions: [{ frames: [{}] }] },
      { exceptions: [{ frames: [{ module: 'a', instruction_addr: '0x123' }] }] },
      { exceptions: [{ frames: [{ module: 'a', abs_path: 'app.min.js' }] }] },
      { exceptions: [{ frames: Array(257).fill({ module: 'a' }) }] },
    ]) {
      const view = render(<EventBodyView body={{ ...stored, ...change }} source={source} />)
      expect(screen.queryByRole('button', { name: 'Resolve stack trace' })).toBeNull()
      view.unmount()
    }
  })
})
