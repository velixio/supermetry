import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))
vi.mock('@tanstack/react-router', () => ({ Link: ({ children, to }: { children: React.ReactNode; to: string }) => <a href={to}>{children}</a> }))

import { ApiProblem } from '@/lib/apiProblem'

import { IssueEvents } from './IssueEvents'
import { renderWithQuery } from './testing'

const sample = (id: string) => ({
  event_id: id, ts: '2026-11-14T10:00:00Z', release: id, platform: 'web', os_version: '', arch: '', device_class: '', runtime: '',
  exit_reason: '', signal: '', exit_code: null, frames: `plain frames of ${id}`, tags: {},
})
const cart = { filename: 'src/cart.js', function: 'pay', lineno: 3, colno: 9, in_app: true, pre_context: ['// cart', 'export function pay(cart) {'], context_line: '  return cart.total.value()', post_context: ['}'] }
const lib = { filename: 'node_modules/lib/index.js', function: 'dispatch', lineno: 10, in_app: false }

function serve(body: unknown) {
  privateRequest.mockImplementation((_method: string, path: string) => {
    if (path.includes('/issues/11/events?')) return Promise.resolve({ events: [sample('newest'), sample('older')], next_cursor: null })
    if (path.endsWith('/app/events/newest') && body) return Promise.resolve({ event_id: 'newest', ts: '2026-11-14T10:00:00Z', body })
    return Promise.reject(new ApiProblem(404, { detail: 'issue not found' }))
  })
}
const show = (timezone = 'UTC') => renderWithQuery(<IssueEvents org="acme" site="desk" siteId={7} issueId={11} timezone={timezone} search={{ period: '30d' }} />)
const bodyCalls = () => privateRequest.mock.calls.map(([, path]) => String(path)).filter((path) => path.includes('/app/events/'))

describe('the stack of an event on the issue page', () => {
  beforeEach(() => vi.clearAllMocks())
  afterEach(cleanup)

  it('opens the newest event with numbered source lines and marks the failing one', async () => {
    serve({ exceptions: [{ type: 'TypeError', value: 'total is undefined', frames: [lib, cart] }] })
    show()
    const source = await screen.findByRole('group', { name: 'Source code at src/cart.js:3:9' })
    expect(source.textContent).toBe('1// cart\n2export function pay(cart) {\n3  return cart.total.value()\n4}\n')
    expect(source.querySelector('[data-current]')).toHaveTextContent('3 return cart.total.value()')
    expect(source).toHaveAttribute('tabindex', '0')
    expect(source).toHaveAttribute('dir', 'ltr') // Code reads left to right in Arabic too.
    expect(screen.getByText('TypeError')).toBeInTheDocument()
    // The older event is closed and its body is not requested.
    expect(bodyCalls()).toEqual(['/api/private/sites/7/app/events/newest'])
  })

  it('lists the events with their time in the time zone of the project', async () => {
    serve(null)
    show('America/New_York')
    expect(await screen.findByRole('button', { name: /^Nov 14, 2026, 5:00:00 AM · newest/ })).toBeInTheDocument()
  })

  it('starts with the frames of the app and shows the others on request', async () => {
    serve({ exceptions: [{ type: 'TypeError', frames: [lib, cart] }] })
    show()
    const frames = within(await screen.findByRole('list', { name: 'Stack frames for TypeError' }))
    expect(frames.getAllByRole('listitem')).toHaveLength(1)
    fireEvent.click(screen.getByRole('button', { name: 'Show all 2 frames' }))
    expect(frames.getAllByRole('listitem').map((item) => item.dataset.inApp)).toEqual(['true', 'false'])
    expect(screen.getByRole('button', { name: 'Show fewer frames' })).toHaveAttribute('aria-expanded', 'true')
  })

  it('says when source maps are missing', async () => {
    serve({ release: '1.4.2', symbolication: 'missing', exceptions: [{ type: 'TypeError', frames: [{ ...cart, context_line: undefined }] }] })
    show()
    expect(await screen.findByRole('status', { name: 'Source maps' })).toHaveTextContent('Source maps missing for release 1.4.2')
    expect(screen.queryByRole('group', { name: /Source code/ })).not.toBeInTheDocument()
  })

  it('says that the stack took too long to load instead of showing the fallback', async () => {
    serve({ exceptions: [{ type: 'TypeError', frames: [cart] }] })
    const answer = privateRequest.getMockImplementation()!
    let refuse = true
    privateRequest.mockImplementation((method: string, path: string) => refuse && path.includes('/app/events/') ? Promise.reject(new ApiProblem(503, { type: 'https://supermetry.com/problems/query-timeout', detail: 'This took too long' })) : answer(method, path))
    show()
    expect(await screen.findByText('This took too long')).toBeInTheDocument()
    expect(screen.queryByText('plain frames of newest')).not.toBeInTheDocument()
    refuse = false
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByRole('group', { name: 'Source code at src/cart.js:3:9' })).toBeInTheDocument()
  })

  it('falls back to the stored frame text when the event has no body', async () => {
    serve(null)
    show()
    expect(await screen.findByText('plain frames of newest')).toBeInTheDocument()
    expect(screen.getByRole('group', { name: 'Stack frames' })).toHaveAttribute('dir', 'ltr')
    expect(bodyCalls()).toHaveLength(1)
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })
})
