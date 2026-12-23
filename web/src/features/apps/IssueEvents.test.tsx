import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest, copyText } = vi.hoisted(() => ({ privateRequest: vi.fn(), copyText: vi.fn() }))
vi.mock('@/lib/clipboard', () => ({ copyText }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))
vi.mock('@tanstack/react-router', () => ({
  Link: ({ children, to, params }: { children: React.ReactNode; to: string; params: Record<string, string> }) => <a href={Object.entries(params).reduce((href, [key, value]) => href.replace('$' + key, value), to)}>{children}</a>,
}))

import { IssueEvents } from './IssueEvents'
import { renderWithQuery } from './testing'

const sample = (n: number) => ({
  event_id: `ev${n}`, ts: `2026-11-14T10:00:${String(59 - n).padStart(2, '0')}Z`, release: `1.0.${n}`, platform: 'linux', os_version: '', arch: '', device_class: '', runtime: '',
  exit_reason: '', signal: '', exit_code: null, frames: `frame of ${n}`, tags: {},
})
const newest = Array.from({ length: 25 }, (_, n) => sample(n))

/** 25 events served ten at a time; the cursor is the index of the next event. */
function serve(events = newest) {
  privateRequest.mockImplementation((_method: string, path: string) => {
    if (path.includes('/app/events/')) return Promise.reject(new Error('404')) // no stored body
    if (!path.includes('/issues/11/events?')) return Promise.reject(new Error(`unexpected ${path}`))
    const query = new URLSearchParams(path.split('?')[1])
    const list = query.get('order') === 'oldest' ? [...events].reverse() : events
    const from = Number(query.get('cursor') ?? 0)
    const to = from + Number(query.get('limit'))
    return Promise.resolve({ events: list.slice(from, to), next_cursor: to < list.length ? String(to) : null })
  })
}
const show = () => renderWithQuery(<IssueEvents org="acme" site="desk" siteId={7} issueId={11} timezone="UTC" search={{ period: '30d', release: '2.0' }} />)
const releases = () => within(screen.getByRole('list', { name: 'Events' })).getAllByRole('button', { name: /linux/ }).map((row) => row.textContent?.match(/1\.0\.\d+/)?.[0])

describe('IssueEvents', () => {
  beforeEach(() => vi.clearAllMocks())
  afterEach(cleanup)

  it.each([[true, 'Copied'], [false, 'Select the text and press Ctrl+C to copy.']])('says whether the frames were copied: %s', async (works, message) => {
    copyText.mockResolvedValue(works)
    serve(newest.slice(0, 1))
    show()
    fireEvent.click(await screen.findByRole('button', { name: /linux/ }))
    fireEvent.click(await screen.findByRole('button', { name: 'Copy frames' }))
    expect(await screen.findByText(message)).toHaveAttribute('role', 'status')
    expect(copyText).toHaveBeenCalledExactlyOnceWith('frame of 0')
  })

  it('pages to the last event and back, keeping the filters', async () => {
    serve()
    show()
    expect(await screen.findByText('Events 1–10')).toHaveAttribute('role', 'status')
    expect(screen.getByRole('button', { name: 'Previous page' })).toHaveAttribute('aria-disabled', 'true')
    fireEvent.click(screen.getByRole('button', { name: 'Next page' }))
    await screen.findByText('Events 11–20')
    fireEvent.click(screen.getByRole('button', { name: 'Next page' }))
    await screen.findByText('Events 21–25')
    expect(releases()).toEqual(['1.0.20', '1.0.21', '1.0.22', '1.0.23', '1.0.24'])
    expect(screen.getByRole('button', { name: 'Next page' })).toHaveAttribute('aria-disabled', 'true')
    fireEvent.click(screen.getByRole('button', { name: 'Previous page' }))
    await screen.findByText('Events 11–20')
    for (const path of privateRequest.mock.calls.map((call) => String(call[1])).filter((path) => path.includes('/events?'))) expect(new URLSearchParams(path.split('?')[1]).get('release')).toBe('2.0')
  })

  it('keeps the focus on the button through the last page and back to the first', async () => {
    serve(newest.slice(0, 15))
    show()
    const status = await screen.findByText('Events 1–10')
    const next = screen.getByRole('button', { name: 'Next page' })
    const previous = screen.getByRole('button', { name: 'Previous page' })
    next.focus()
    fireEvent.click(next)
    expect(document.activeElement).toBe(next)
    await screen.findByText('Events 11–15')
    expect(document.activeElement).toBe(next)
    // Nowhere to go: pressing it again asks for nothing and moves nothing.
    const calls = privateRequest.mock.calls.length
    fireEvent.click(next)
    expect(privateRequest.mock.calls.length).toBe(calls)
    previous.focus()
    fireEvent.click(previous)
    await screen.findByText('Events 1–10')
    expect(document.activeElement).toBe(previous)
    fireEvent.click(previous)
    expect(screen.getByText('Events 1–10')).toBe(status) // One live region the whole time, so changes are read out.
    expect(status).toHaveAttribute('role', 'status')
  })

  it('starts again from the first page when the order changes', async () => {
    serve()
    show()
    await screen.findByText('Events 1–10')
    fireEvent.click(screen.getByRole('button', { name: 'Next page' }))
    await screen.findByText('Events 11–20')
    fireEvent.change(screen.getByLabelText('Order'), { target: { value: 'oldest' } })
    await waitFor(() => expect(releases()[0]).toBe('1.0.24'))
    expect(screen.getByText('Events 1–10')).toBeInTheDocument()
  })

  it('offers no paging for a single page and says when there is nothing', async () => {
    serve(newest.slice(0, 2))
    show()
    expect(await screen.findAllByRole('button', { name: /linux/ })).toHaveLength(2)
    expect(screen.queryByRole('navigation', { name: 'Event pages' })).not.toBeInTheDocument()
    cleanup()
    serve([])
    show()
    expect(await screen.findByText('No events in this period.')).toBeInTheDocument()
  })

  it('reports a failed page', async () => {
    privateRequest.mockRejectedValue(new Error('500 Internal Server Error'))
    show()
    expect(await screen.findByRole('alert')).toHaveTextContent('500 Internal Server Error')
  })
})
