import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))
vi.mock('@tanstack/react-router', () => ({
  Link: ({ children, to, params }: { children: React.ReactNode; to: string; params: Record<string, string> }) => <a href={to.replace(/\$(\w+)/g, (_, key: string) => params[key]!)}>{children}</a>,
}))

import type { AppFeedback } from './api'
import { FeedbackPage } from './FeedbackPage'
import { feedbackSearchInput, type FeedbackFilter } from './search'
import { renderWithQuery } from './testing'

const report = (over: Partial<AppFeedback> = {}): AppFeedback => ({
  id: 1, at: '2026-11-14T09:00:00Z', issue_id: null, issue_title: null, event_id: null, name: null, has_contact: false,
  message: 'It froze', url: null, release: null, environment: null, ...over,
})
const onFilter = vi.fn()
const show = (filter: FeedbackFilter = 'all') => renderWithQuery(<FeedbackPage org="acme" site="desk" siteId={7} timezone="Europe/Berlin" filter={filter} onFilter={onFilter} />)
const requests = () => privateRequest.mock.calls.map((call) => new URL(call[1] as string, 'http://x'))

describe('FeedbackPage', () => {
  beforeEach(() => vi.clearAllMocks())
  afterEach(cleanup)

  it('shows each report with what is stored, and links to its issue', async () => {
    privateRequest.mockResolvedValue({ feedback: [
      report({ id: 2, issue_id: 11, issue_title: 'TypeError: x is undefined', has_contact: true, url: '/save', release: '1.2.0', environment: 'production' }),
      report({ message: 'Love it' }),
    ] })
    show()
    expect(screen.getByRole('status')).toHaveTextContent('Loading feedback')
    const [first, second] = await screen.findAllByRole('listitem')
    for (const text of ['It froze', 'on /save', 'left a contact address', 'Release: 1.2.0', 'Environment: production', '10:00']) expect(first).toHaveTextContent(text)
    expect(screen.getByRole('link', { name: 'TypeError: x is undefined' })).toHaveAttribute('href', '/app/acme/desk/issues/11')
    expect(second).toHaveTextContent('Love it')
    expect(second).toHaveTextContent('No issue')
    expect(second).not.toHaveTextContent('Release')
  })

  it('shows hostile text as text', async () => {
    const message = '<img src=x onerror=alert(1)> javascript:alert(1) https://evil.example'
    privateRequest.mockResolvedValue({ feedback: [report({ message, url: 'javascript:alert(1)', issue_id: 3, issue_title: '<b>bold</b>' })] })
    const { container } = show()
    expect(await screen.findByText(message)).toBeInTheDocument()
    expect(container.querySelector('img, b')).toBeNull()
    expect(screen.getAllByRole('link')).toHaveLength(1)
    expect(screen.getByRole('link', { name: '<b>bold</b>' })).toHaveAttribute('href', '/app/acme/desk/issues/3')
  })

  it('loads older reports after the last one and moves the focus to the first of them', async () => {
    const page = Array.from({ length: 20 }, (_, i) => report({ id: 100 - i, message: `Report ${100 - i}` }))
    privateRequest.mockResolvedValueOnce({ feedback: page }).mockResolvedValueOnce({ feedback: [report({ id: 80, message: 'Report 80' })] })
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Load older feedback' }))
    await waitFor(() => expect(screen.getByText('Report 80').closest('li')).toHaveFocus())
    expect(screen.queryByRole('button', { name: 'Load older feedback' })).not.toBeInTheDocument()
    expect(Object.fromEntries(requests()[1]!.searchParams)).toEqual({ limit: '20', before: '2026-11-14T09:00:00Z', before_id: '81' })
  })

  it('keeps the list when the next page fails, and can try again', async () => {
    const page = Array.from({ length: 20 }, (_, i) => report({ id: 100 - i, message: `Report ${100 - i}` }))
    privateRequest.mockResolvedValueOnce({ feedback: page }).mockRejectedValueOnce(new Error('boom')).mockResolvedValueOnce({ feedback: [report({ id: 80, message: 'Report 80' })] })
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Load older feedback' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Could not load the feedback.')
    expect(screen.getByText('Report 100')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Load older feedback' }))
    expect(await screen.findByText('Report 80')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('says how to send feedback when there is none', async () => {
    privateRequest.mockResolvedValue({ feedback: [] })
    show()
    expect(await screen.findByRole('heading', { name: 'No feedback yet' })).toBeInTheDocument()
    expect(screen.getByText(/feedbackIntegration/)).toBeInTheDocument()
    expect(screen.getByText(/captureFeedback/)).toBeInTheDocument()
    expect(screen.getByText('showReportDialog')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Set up the SDK' })).toHaveAttribute('href', '/app/acme/desk/settings/installation')
  })

  it('does not claim that there is no feedback when only the filter finds none', async () => {
    privateRequest.mockResolvedValue({ feedback: [] })
    show('unlinked')
    expect(await screen.findByText('All feedback is linked to an issue.')).toBeInTheDocument()
    expect(requests()[0]!.searchParams.get('linked')).toBe('false')
    fireEvent.click(screen.getByRole('button', { name: 'Show all feedback' }))
    expect(onFilter).toHaveBeenCalledWith('all')
  })

  it('shows an error with a retry', async () => {
    privateRequest.mockRejectedValueOnce(new Error('boom')).mockResolvedValueOnce({ feedback: [report()] })
    show()
    expect(await screen.findByRole('alert')).toHaveTextContent('Could not load the feedback.')
    fireEvent.click(screen.getByRole('button', { name: /try again|retry/i }))
    expect(await screen.findByText('It froze')).toBeInTheDocument()
  })
})

it('keeps only a known filter in the address', () => {
  expect(feedbackSearchInput({ show: 'unlinked' })).toEqual({ show: 'unlinked' })
  for (const show of ['all', 'other', 3, undefined]) expect(feedbackSearchInput({ show })).toEqual({})
})
