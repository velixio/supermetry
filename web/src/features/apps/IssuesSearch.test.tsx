import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiProblem } from '@/lib/apiProblem'

const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))
vi.mock('@tanstack/react-router', () => ({
  Link: ({ children, to, params }: { children: React.ReactNode; to: string; params: Record<string, string> }) => <a href={Object.entries(params).reduce((href, [key, value]) => href.replace('$' + key, value), to)}>{children}</a>,
}))

import { IssuesTable } from './IssuesTable'
import { parseAppIssuesSearch, type AppIssuesSearch } from './search'
import { choose, issueRow, renderWithQuery } from './testing'

function Harness({ initial = parseAppIssuesSearch({}), canEdit = true, canSearchUsers = true }: { initial?: AppIssuesSearch; canEdit?: boolean; canSearchUsers?: boolean }) {
  const [search, setSearch] = useState(initial)
  return <IssuesTable org="acme" site="desk" siteId={7} timezone="UTC" search={search} onSearch={setSearch} canEdit={canEdit} canSearchUsers={canSearchUsers} />
}

const views = [
  { id: 1, name: 'Fatal crashes', sort: 'events_asc', query: 'level:fatal', shared: true, mine: false, owner_name: 'Ann', created_at: '2026-11-01T10:00:00Z' },
  { id: 2, name: 'Mine', query: 'assigned:me', shared: false, mine: true, owner_name: 'Me', created_at: '2026-11-01T10:00:00Z' },
]

describe('issue search, saved views and bulk actions', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    privateRequest.mockImplementation((method: string, path: string) => {
      if (path.includes('/issues/bulk')) return Promise.resolve({ updated: [11, 12], skipped: [] })
      if (path.includes('/views')) return method === 'GET' ? Promise.resolve({ views }) : Promise.resolve(views[1])
      if (path.includes('/assignees')) return Promise.resolve({ members: [{ user_id: 5, name: 'Ann' }] })
      if (path.includes('/issues')) return Promise.resolve({ issues: [issueRow(), issueRow({ id: 12, title: 'Timeout in sync' })], total: 120, next_offset: 50 })
      return Promise.resolve({ releases: [] })
    })
  })
  afterEach(cleanup)

  const issueCalls = () => privateRequest.mock.calls.filter(([method, path]) => method === 'GET' && String(path).includes('/issues?')).map(([, path]) => String(path))
  const bulkCalls = () => privateRequest.mock.calls.filter(([, path]) => String(path).includes('/issues/bulk'))

  it('sends the typed query and keeps it in the request', async () => {
    renderWithQuery(<Harness />)
    await screen.findByRole('link', { name: 'Segfault in renderer' })
    fireEvent.change(screen.getByLabelText('Search query'), { target: { value: 'is:unresolved !level:info' } })
    fireEvent.click(screen.getByRole('button', { name: 'Search' }))
    await waitFor(() => expect(issueCalls().some((path) => new URLSearchParams(path.split('?')[1]).get('query') === 'is:unresolved !level:info')).toBe(true))
  })

  it('explains tag and user searches, and which user fields cannot be searched', async () => {
    renderWithQuery(<Harness />)
    fireEvent.click(await screen.findByRole('button', { name: 'Syntax help' }))
    expect(screen.getByText('tag:plan:enterprise')).toBeInTheDocument()
    expect(screen.getByText('user:4821')).toBeInTheDocument()
    expect(screen.getByText(/Emails, usernames and IP addresses are not stored/)).toBeInTheDocument()
  })

  it('does not offer a user search to someone who may not use it', async () => {
    renderWithQuery(<Harness canSearchUsers={false} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Syntax help' }))
    expect(screen.getByText('tag:plan:enterprise')).toBeInTheDocument()
    expect(screen.getByLabelText('Search syntax')).not.toHaveTextContent('user:')
  })

  it.each([
    ['user_search_forbidden', /needs the “Read profiles” permission/],
    ['user_search_anonymous', /anonymous tracking mode/],
  ])('explains a refused user search in its own words (%s)', async (code, text) => {
    privateRequest.mockImplementation((_method: string, path: string) => {
      if (path.includes('/issues?')) return Promise.reject(new ApiProblem(403, { detail: 'server text', code }))
      return Promise.resolve({ views: [], members: [], releases: [] })
    })
    renderWithQuery(<Harness initial={parseAppIssuesSearch({ query: 'user:4821' })} canSearchUsers={false} />)
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent(text)
    expect(alert).not.toHaveTextContent('server text')
    expect(screen.queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument()
  })

  it('shows the syntax error and marks its position', async () => {
    privateRequest.mockImplementation((_method: string, path: string) => {
      if (path.includes('/issues?')) return Promise.reject(new ApiProblem(400, { detail: 'unknown search key "bogus"', position: 8 }))
      return Promise.resolve({ views: [], members: [], releases: [] })
    })
    renderWithQuery(<Harness initial={parseAppIssuesSearch({ query: 'timeout bogus:1' })} />)
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('unknown search key "bogus"')
    expect(alert.querySelector('mark')).toHaveTextContent('b')
    expect(alert.querySelector('mark')?.parentElement?.textContent).toBe('timeout bogus:1')
  })

  it('offers to load the list again after an error of the server', async () => {
    const answer = privateRequest.getMockImplementation()!
    let fail = true
    privateRequest.mockImplementation((method: string, path: string) => fail && path.includes('/issues?') ? Promise.reject(new ApiProblem(503, { detail: 'This took too long' })) : answer(method, path))
    renderWithQuery(<Harness />)
    expect(await screen.findByRole('alert')).toHaveTextContent('This took too long')
    fail = false
    const retry = screen.getByRole('button', { name: 'Retry' })
    retry.focus()
    fireEvent.click(retry)
    expect(await screen.findByRole('link', { name: 'Segfault in renderer' })).toBeInTheDocument()
    await waitFor(() => expect(screen.getByRole('heading', { level: 1 })).toHaveFocus())
  })

  it('applies a saved view and saves the current query as a new one', async () => {
    renderWithQuery(<Harness />)
    await screen.findByRole('link', { name: 'Segfault in renderer' })
    const menu = screen.getByRole('combobox', { name: 'Saved views' })
    await waitFor(() => expect(menu).toBeEnabled())
    Element.prototype.scrollIntoView ??= () => undefined // jsdom does not scroll
    menu.focus()
    const before = issueCalls().length
    fireEvent.keyDown(menu, { key: 'f' })
    fireEvent.keyDown(menu, { key: 'ArrowDown' })
    expect(await screen.findByRole('listbox')).toBeInTheDocument()
    expect(issueCalls()).toHaveLength(before)
    fireEvent.keyDown(screen.getByRole('listbox'), { key: 'Escape' })
    await choose('Saved views', 'Fatal crashes (shared)')
    await waitFor(() => expect(issueCalls().some((path) => path.includes('query=level%3Afatal'))).toBe(true))
    expect(issueCalls().at(-1)).toContain('sort=events_asc')
    fireEvent.click(screen.getByRole('button', { name: 'Save view' }))
    fireEvent.change(screen.getByLabelText('View name'), { target: { value: 'Triage' } })
    fireEvent.click(screen.getByLabelText('Share with the project'))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('POST', '/api/private/sites/7/app/views', { body: { name: 'Triage', query: 'level:fatal', shared: true, sort: 'events_asc' } }))
  })

  it('keeps the focus on the menu after a view is chosen, and shows its query', async () => {
    renderWithQuery(<Harness />)
    const menu = await screen.findByRole('combobox', { name: 'Saved views' })
    await waitFor(() => expect(menu).toBeEnabled())
    await choose('Saved views', 'Fatal crashes (shared)')
    await waitFor(() => expect(screen.getByLabelText('Search query')).toHaveValue('level:fatal'))
    expect(menu).toBeInTheDocument()
    await waitFor(() => expect(menu).toHaveFocus())
  })

  it('asks before it deletes a view', async () => {
    const answer = privateRequest.getMockImplementation()!
    privateRequest.mockImplementation((method: string, path: string) => method === 'GET' && path.includes('/views') ? Promise.resolve({ views: [{ ...views[0], mine: true }] }) : answer(method, path))
    renderWithQuery(<Harness />)
    await waitFor(() => expect(screen.getByRole('combobox', { name: 'Saved views' })).toBeEnabled())
    await choose('Saved views', 'Fatal crashes (shared)')
    fireEvent.click(await screen.findByRole('button', { name: 'Delete view' }))
    const dialog = await screen.findByRole('alertdialog', { name: 'Delete the view “Fatal crashes”?' })
    expect(dialog).toHaveTextContent('Everyone in the project loses this view.')
    expect(privateRequest).not.toHaveBeenCalledWith('DELETE', expect.anything())
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('DELETE', '/api/private/sites/7/app/views/1'))
  })

  it('bulk-resolves the checked rows by id', async () => {
    renderWithQuery(<Harness />)
    fireEvent.click(await screen.findByRole('checkbox', { name: 'Select Segfault in renderer' }))
    fireEvent.click(screen.getByRole('checkbox', { name: 'Select Timeout in sync' }))
    expect(screen.getByText('2 selected')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Resolve' }))
    await waitFor(() => expect(bulkCalls()).toHaveLength(1))
    expect(bulkCalls()[0]).toEqual(['POST', '/api/private/sites/7/issues/bulk'.replace('/issues', '/app/issues'), { body: { ids: [11, 12], change: { status: 'resolved' } } }])
    const note = await screen.findByText('Updated 2.')
    expect(note).toHaveAttribute('role', 'status')
    expect(note).toHaveFocus()
    expect(screen.queryByRole('toolbar', { name: 'Bulk actions' })).not.toBeInTheDocument()
  })

  it('offers to act on every matching issue and sends the search, not ids', async () => {
    renderWithQuery(<Harness initial={parseAppIssuesSearch({ query: 'level:fatal', status: 'all' })} />)
    fireEvent.click(await screen.findByRole('checkbox', { name: 'Select all issues on this page' }))
    fireEvent.click(screen.getByRole('button', { name: 'Select all 120 matching issues' }))
    expect(screen.getByText('All 120 matching issues')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Resolve' })).toHaveFocus()
    await choose('Set priority of selected', 'High')
    await waitFor(() => expect(bulkCalls()).toHaveLength(1))
    const [, path, options] = bulkCalls()[0]
    expect(options).toEqual({ body: { query: 'level:fatal', change: { priority: 'high' } } })
    expect(new URLSearchParams(String(path).split('?')[1]).get('status')).toBeNull()
  })

  it('shows no checkboxes or save button to viewers', async () => {
    renderWithQuery(<Harness canEdit={false} />)
    await screen.findByRole('link', { name: 'Segfault in renderer' })
    expect(screen.queryAllByRole('checkbox')).toHaveLength(0)
    expect(screen.queryByRole('button', { name: 'Save view' })).not.toBeInTheDocument()
    expect(screen.getByLabelText('Search query')).toBeInTheDocument()
  })

  it('lists the syntax in the help panel', async () => {
    renderWithQuery(<Harness />)
    fireEvent.click(await screen.findByRole('button', { name: 'Syntax help' }))
    expect(screen.getByLabelText('Search syntax')).toHaveTextContent('first-seen:-24h')
  })
})
