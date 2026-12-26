import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, createEvent, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))
const { copyText } = vi.hoisted(() => ({ copyText: vi.fn(async () => true) }))
vi.mock('@/lib/clipboard', () => ({ copyText }))
vi.mock('@tanstack/react-router', () => ({
  Link: ({ children, to }: { children: React.ReactNode; to: string }) => <a href={to}>{children}</a>,
}))

import { ApiProblem } from '@/lib/apiProblem'

import { IssueDetail } from './IssueDetail'
import { choose, renderWithQuery } from './testing'

const detail = (status = 'open') => ({
  id: 11, title: 'Segfault in renderer', kind: 'crash', error_type: 'SIGSEGV', status,
  first_seen: '2026-11-01T10:00:00Z', last_seen: '2026-11-14T10:00:00Z', first_release: '1.0.0', last_release: '1.2.0',
  resolved_in_release: null, resolved_next: false, event_count: 42,
  assignee_user_id: null, assignee_name: '', priority: 'medium', snooze_until: null, snooze_events: null, snooze_users: null, archived_until_escalating: false, github_url: null,
  series: [{ day: '2026-11-14', events: 5, installs: 3 }],
  breakdowns: {
    release: [{ value: '1.2.0', events: 30, users: 7 }, { value: '1.1.0', events: 12, users: 4 }],
    platform: [{ value: 'windows', events: 42, users: 9 }],
    'tag:channel': [{ value: 'beta', events: 10, users: 2 }],
  },
  latest_events: [],
})

const eventPage = (over = {}) => ({ next_cursor: null, events: [{ event_id: 'e1', ts: '2026-11-14T10:00:00Z', release: '1.2.0', platform: 'windows', os_version: '11', arch: 'x64', device_class: 'desktop', runtime: '', exit_reason: '', signal: 'SIGSEGV', exit_code: null, frames: 'render::paint\nrender::flush', tags: {}, ...over }] })

const activityRows = [
  { id: 9, at: '2026-11-14T10:00:00Z', kind: 'status', actor_user_id: 3, actor_name: 'Ada', data: { from: 'open', to: 'resolved', resolved_next: true } },
  { id: 8, at: '2026-11-14T09:00:00Z', kind: 'assigned', actor_user_id: 3, actor_name: 'Ada', data: { assignee: 4 } },
  { id: 7, at: '2026-11-14T08:50:00Z', kind: 'unassigned', actor_user_id: 3, actor_name: 'Ada', data: { from: 4 } },
  { id: 6, at: '2026-11-14T08:40:00Z', kind: 'priority', actor_user_id: 3, actor_name: 'Ada', data: { from: 'medium', to: 'high' } },
  { id: 5, at: '2026-11-14T08:30:00Z', kind: 'snoozed', actor_user_id: 3, actor_name: 'Ada', data: { until: '2026-11-15T08:30:00Z', users: 10 } },
  { id: 4, at: '2026-11-14T08:20:00Z', kind: 'archived', actor_user_id: 3, actor_name: 'Ada', data: { archived: true } },
  { id: 3, at: '2026-11-14T08:10:00Z', kind: 'commented', actor_user_id: 4, actor_name: 'Grace', data: { comment_id: 1 } },
  { id: 2, at: '2026-11-14T08:00:00Z', kind: 'regressed', actor_user_id: null, actor_name: '', data: { release: '1.2.0' } },
  { id: 1, at: '2026-11-01T10:00:00Z', kind: 'first_seen', actor_user_id: null, actor_name: '', data: { release: '1.0.0' } },
]
const feedbackRows = [{ id: 1, at: '2026-11-14T09:00:00Z', issue_id: 11, event_id: 'e1', name: null, has_contact: true, message: 'It froze when I saved', url: '/save' }]
const comments = [{ id: 1, issue_id: 11, author_user_id: 4, author_name: 'Grace', body: 'Looks like the renderer', created_at: '2026-11-14T08:10:00Z', edited_at: null }]

function mockApi(patch: () => Promise<unknown>) {
  privateRequest.mockImplementation((method: string, path: string) => {
    if (method === 'PATCH' || method === 'POST' || method === 'DELETE') return patch()
    if (path.includes('/app/events/')) return Promise.reject(new Error('404'))
    if (path.includes('/events?')) return Promise.resolve(eventPage())
    if (path.includes('/releases')) return Promise.resolve({ releases: [] })
    if (path.includes('/assignees')) return Promise.resolve({ members: [{ user_id: 3, name: 'Ada' }, { user_id: 4, name: 'Grace' }] })
    if (path.includes('/feedback')) return Promise.resolve({ feedback: feedbackRows })
    if (path.includes('/comments')) return Promise.resolve({ comments })
    if (path.includes('/activity')) return Promise.resolve({ activity: activityRows })
    return Promise.resolve(detail())
  })
}
const props = { org: 'acme', site: 'desk', siteId: 7, issueId: 11, timezone: 'UTC', search: { period: '30d' as const }, onSearch: vi.fn() }

function splitIssue(breakdowns: () => Promise<unknown>, issue: () => Promise<unknown> = async () => ({ ...detail(), breakdowns: {} })) {
  mockApi(async () => ({}))
  const answer = privateRequest.getMockImplementation()!
  privateRequest.mockImplementation((method: string, path: string) => {
    if (path.includes('/issues/11/breakdowns?')) return breakdowns()
    if (path.includes('/issues/11?')) return issue()
    return answer(method, path)
  })
}

describe('IssueDetail', () => {
  beforeEach(() => vi.clearAllMocks())
  afterEach(cleanup)

  it('shows the issue while tags are pending, and counts them only after it', async () => {
    let showIssue!: (value: unknown) => void
    let showCards!: (value: unknown) => void
    splitIssue(() => new Promise((resolve) => { showCards = resolve }), () => new Promise((resolve) => { showIssue = resolve }))
    const { container } = renderWithQuery(<IssueDetail {...props} canEdit />)
    const paths = privateRequest.mock.calls.map(([, path]) => path as string)
    const path = paths.find((path) => path.includes('/issues/11?'))!
    expect(path).toContain('&breakdowns=false')
    expect(paths.some((path) => path.includes('/breakdowns?'))).toBe(false)
    showIssue({ ...detail(), breakdowns: {} })
    expect(await screen.findByRole('heading', { name: 'Segfault in renderer' })).toBeVisible()
    expect(screen.getByText('Events per day')).toBeVisible()
    expect(screen.getByRole('button', { name: 'Resolve' })).toBeEnabled()
    expect(await screen.findByText(/render::paint/)).toBeVisible()
    expect(container.querySelector('[aria-busy="true"] [data-slot="skeleton"]')).toBeInTheDocument()
    expect(privateRequest.mock.calls.map(([, path]) => path)).toContain(path.replace('/11?', '/11/breakdowns?').replace('&breakdowns=false', ''))
    // Nothing of the page comes after them, so nothing moves when they arrive.
    expect(screen.getByRole('region', { name: 'Tags' }).nextElementSibling).toBeNull()
    showCards({ breakdowns: detail().breakdowns })
    expect(await screen.findByText('beta')).toBeVisible()
    expect(screen.getByText('beta').closest('[aria-busy]')).toHaveAttribute('aria-busy', 'false')
  })

  it('retries just the failed breakdowns', async () => {
    const cards = vi.fn().mockRejectedValueOnce(new Error('Tags timed out')).mockResolvedValue({ breakdowns: detail().breakdowns })
    splitIssue(cards)
    renderWithQuery(<IssueDetail {...props} canEdit />)
    expect(await screen.findByText('Tags timed out')).toBeVisible()
    expect(screen.getByText('Events per day')).toBeVisible()
    screen.getByRole('button', { name: 'Retry' }).focus()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByText('beta')).toBeVisible()
    expect(cards).toHaveBeenCalledTimes(2)
    await waitFor(() => expect(screen.getByRole('heading', { name: 'Tags' })).toHaveFocus())
    expect(privateRequest.mock.calls.filter(([, path]) => path.includes('/issues/11?'))).toHaveLength(1)
  })

  it('uses inline tags when an older server has no breakdown endpoint', async () => {
    const cards = vi.fn().mockRejectedValue(new Error('404'))
    splitIssue(cards, async () => detail())
    renderWithQuery(<IssueDetail {...props} canEdit />)
    expect(await screen.findByText('beta')).toBeVisible()
    expect(cards).not.toHaveBeenCalled()
    expect(screen.queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument()
  })

  it('refreshes the issue without counting tags again after resolving or assigning', async () => {
    const cards = vi.fn().mockResolvedValue({ breakdowns: detail().breakdowns })
    const issue = vi.fn().mockResolvedValue({ ...detail(), breakdowns: {} })
    splitIssue(cards, issue)
    renderWithQuery(<IssueDetail {...props} canEdit />)
    await screen.findByText('beta')
    fireEvent.click(screen.getByRole('button', { name: 'Resolve' }))
    await waitFor(() => expect(issue).toHaveBeenCalledTimes(2))
    await choose('Assignee', 'Grace')
    await waitFor(() => expect(issue).toHaveBeenCalledTimes(3))
    expect(cards).toHaveBeenCalledOnce()
    expect(screen.getByText('beta')).toBeVisible()
  })

  it('replaces an in-flight count when a merge moves events', async () => {
    const cards = vi.fn().mockImplementationOnce(() => new Promise(() => undefined)).mockResolvedValue({ breakdowns: detail().breakdowns })
    splitIssue(cards)
    renderWithQuery(<IssueDetail {...props} canEdit />)
    fireEvent.change(await screen.findByLabelText('Numbers of the issues to merge in'), { target: { value: '12' } })
    const first = privateRequest.mock.calls.find(([, path]) => path.includes('/breakdowns?'))!
    fireEvent.click(screen.getByRole('button', { name: 'Merge' }))
    expect(await screen.findByText('beta')).toBeVisible()
    expect(first[2].signal.aborted).toBe(true)
    expect(cards).toHaveBeenCalledTimes(2)
  })

  it('shows no part for tags when the period has no events', async () => {
    splitIssue(async () => ({ breakdowns: { release: [], platform: [] } }))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    expect(await screen.findByRole('region', { name: 'Tags' })).toHaveAttribute('aria-busy', 'true')
    await waitFor(() => expect(screen.queryByRole('region', { name: 'Tags' })).not.toBeInTheDocument())
  })

  it('keeps the old cards on the page while a merge counts them again', async () => {
    const cards = vi.fn().mockResolvedValueOnce({ breakdowns: detail().breakdowns }).mockImplementation(() => new Promise(() => undefined))
    splitIssue(cards)
    renderWithQuery(<IssueDetail {...props} canEdit />)
    await screen.findByText('beta')
    fireEvent.change(screen.getByLabelText('Numbers of the issues to merge in'), { target: { value: '12' } })
    fireEvent.click(screen.getByRole('button', { name: 'Merge' }))
    await waitFor(() => expect(cards).toHaveBeenCalledTimes(2))
    expect(screen.getByText('beta')).toBeVisible()
    expect(screen.getByRole('region', { name: 'Tags' })).toHaveAttribute('aria-busy', 'true')
  })

  it('keeps the filters and offers another try when the server refuses the issue', async () => {
    mockApi(() => Promise.resolve({}))
    const answer = privateRequest.getMockImplementation()!
    let refuse = true
    privateRequest.mockImplementation((method: string, path: string) => refuse && path.includes('/issues/11?') ? Promise.reject(new ApiProblem(503, { type: 'https://supermetry.com/problems/query-timeout', detail: 'This took too long' })) : answer(method, path))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    expect(await screen.findByText('This took too long')).toBeInTheDocument()
    expect(screen.getByRole('combobox', { name: 'Period' })).toBeInTheDocument()
    refuse = false
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByRole('heading', { name: 'Segfault in renderer' })).toBeInTheDocument()
    expect(screen.getByRole('combobox', { name: 'Period' })).toBeInTheDocument()
  })

  it('keeps a comment that is being written while other filters load or are refused', async () => {
    mockApi(() => Promise.resolve({}))
    const answer = privateRequest.getMockImplementation()!
    let settle: { resolve: (value: unknown) => void; reject: (error: Error) => void } | undefined
    privateRequest.mockImplementation((method: string, path: string) => path.includes('/issues/11?') && path.includes('platform=linux')
      ? new Promise((resolve, reject) => { settle = { resolve, reject } })
      : answer(method, path))
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const page = (platform?: string) => <QueryClientProvider client={client}><IssueDetail {...props} search={{ period: '30d', platform }} canEdit /></QueryClientProvider>
    const { rerender } = render(page())
    const field = await screen.findByRole('textbox', { name: 'Add a comment' })
    fireEvent.change(field, { target: { value: 'Half a thought' } })

    rerender(page('linux'))
    expect(await screen.findByText('Loading issue…')).toBeInTheDocument()
    expect(screen.queryByText('Events per day')).not.toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'Add a comment' })).toBe(field)

    settle!.reject(new ApiProblem(503, { type: 'https://supermetry.com/problems/query-timeout', detail: 'This took too long' }))
    expect(await screen.findByText('This took too long')).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Segfault in renderer' })).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect(screen.queryByText('This took too long')).not.toBeInTheDocument())
    settle!.resolve(detail())
    expect(await screen.findByText('Events per day')).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'Add a comment' })).toBe(field)
    expect(field).toHaveValue('Half a thought')
  })
  it('shows every change of the issue at once, also while the filters are refused', async () => {
    mockApi(() => Promise.resolve({}))
    const answer = privateRequest.getMockImplementation()!
    privateRequest.mockImplementation((method: string, path: string) => path.includes('/issues/11?') && path.includes('platform=linux') ? Promise.reject(new ApiProblem(503, { type: 'https://supermetry.com/problems/query-timeout', detail: 'This took too long' })) : answer(method, path))
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const page = (platform?: string) => <QueryClientProvider client={client}><IssueDetail {...props} search={{ period: '30d', platform }} canEdit /></QueryClientProvider>
    const { rerender } = render(page())
    await screen.findByLabelText('Assignee')
    rerender(page('linux'))
    await screen.findByText('This took too long')

    await choose('Assignee', 'Grace')
    await waitFor(() => expect(screen.getByLabelText('Assignee')).toHaveTextContent('Grace'))
    await waitFor(() => expect(screen.getByLabelText('Assignee')).not.toHaveAttribute('aria-disabled'))
    expect(screen.getByLabelText('Assignee')).toHaveTextContent('Grace')
    await choose('Snooze', 'Until 100 more events')
    expect(await screen.findByRole('button', { name: 'Reopen' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Reopen' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Archive until escalating' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Unarchive' }))
    expect(await screen.findByRole('button', { name: 'Resolve' })).toBeInTheDocument()
    expect(screen.getByText('This took too long')).toBeInTheDocument()
  })
  it('shows the introducing release and suspect commits, and nothing when empty', async () => {
    mockApi(() => Promise.resolve({}))
    const base = detail()
    privateRequest.mockImplementation((method: string, path: string) => {
      if (method !== 'GET') return Promise.resolve({})
      if (path.includes('/app/events/')) return Promise.reject(new Error('404'))
    if (path.includes('/events?')) return Promise.resolve(eventPage())
      if (path.includes('/releases')) return Promise.resolve({ releases: [] })
      if (path.includes('/assignees')) return Promise.resolve({ members: [] })
      if (path.includes('/feedback')) return Promise.resolve({ feedback: [] })
      if (path.includes('/comments')) return Promise.resolve({ comments: [] })
      if (path.includes('/activity')) return Promise.resolve({ activity: [] })
      return Promise.resolve({
        ...base,
        introduced_in: { release: '1.1.0', first_seen: '2026-11-15T09:00:00Z', deploy_at: '2026-11-15T10:00:00Z' },
        suspect_commits: [{ sha: 'abc1234def', repository: 'acme/app', message: 'Fix pay\n\nlong body', author_name: 'Dev One', at: null, path: 'src/pay.ts', score: 20 }],
      })
    })
    renderWithQuery(<IssueDetail {...props} canEdit />)
    expect(await screen.findByTestId('introduced-in')).toHaveTextContent('Introduced in 1.1.0 · deployed')
    const list = screen.getByRole('list', { name: 'Suspect commits' })
    expect(list).toHaveTextContent('abc1234')
    expect(list).not.toHaveTextContent('abc1234d')
    expect(list).toHaveTextContent('Fix pay')
    expect(list).not.toHaveTextContent('long body')
    expect(list).toHaveTextContent('Dev One')
    expect(list).toHaveTextContent('src/pay.ts')
  })

  it('labels an event made from an error log record using the API sdk_name', async () => {
    mockApi(() => Promise.resolve({}))
    const base = detail()
    privateRequest.mockImplementation((method: string, path: string) => {
      if (method !== 'GET') return Promise.resolve({})
      if (path.includes('/events?')) return Promise.resolve(eventPage({ sdk_name: 'otlp-logs' }))
      if (path.includes('/releases')) return Promise.resolve({ releases: [] })
      if (path.includes('/assignees')) return Promise.resolve({ members: [] })
      if (path.includes('/feedback')) return Promise.resolve({ feedback: [] })
      if (path.includes('/comments')) return Promise.resolve({ comments: [] })
      if (path.includes('/activity')) return Promise.resolve({ activity: [] })
      return Promise.resolve(base)
    })
    renderWithQuery(<IssueDetail {...props} canEdit />)
    expect(await screen.findByText('From logs')).toBeInTheDocument()
  })

  it('shows no introduced-in line or suspect card when there is nothing to show', async () => {
    mockApi(() => Promise.resolve({}))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    await screen.findByRole('heading', { name: 'Segfault in renderer' })
    expect(screen.queryByTestId('introduced-in')).not.toBeInTheDocument()
    expect(screen.queryByRole('list', { name: 'Suspect commits' })).not.toBeInTheDocument()
  })

  it('shows the time of the user feedback in the zone of the project', async () => {
    mockApi(() => Promise.resolve({}))
    renderWithQuery(<IssueDetail {...props} timezone="Asia/Kathmandu" canEdit />)
    const report = (await screen.findByText('It froze when I saved')).closest('li')
    // 09:00 UTC
    expect(report).toHaveTextContent(/Nov 14, 2026, 0?2:45 PM/)
  })

  it('lists the user feedback of the issue', async () => {
    mockApi(() => Promise.resolve({}))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    expect(await screen.findByText('It froze when I saved')).toBeInTheDocument()
    const list = screen.getByRole('list', { name: 'User feedback' })
    expect(list).toHaveTextContent('It froze when I saved')
    expect(list).toHaveTextContent('on /save')
    expect(list).toHaveTextContent('left a contact address')
    expect(list).not.toHaveTextContent('@')
  })

  it('asks before it deletes a comment', async () => {
    mockApi(() => Promise.resolve({}))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    fireEvent.click(await screen.findByRole('button', { name: 'Delete comment 1' }))
    const dialog = await screen.findByRole('alertdialog', { name: 'Delete this comment?' })
    expect(privateRequest).not.toHaveBeenCalledWith('DELETE', expect.anything())
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('DELETE', '/api/private/sites/7/app/issues/11/comments/1'))
  })

  it('renders the header, breakdowns and expandable frames with a copy button', async () => {
    mockApi(() => Promise.resolve({}))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    expect(await screen.findByRole('heading', { name: 'Segfault in renderer' })).toBeInTheDocument()
    // Once in the header and once below it, for windows where the header has no room.
    const [inHeader, below] = screen.getAllByText('Crash', { selector: '[data-slot="badge"]' })
    expect(inHeader.closest('header')).not.toBeNull()
    const phone = below.closest<HTMLElement>('.md\\:hidden')!
    expect(phone).toHaveTextContent(/Open.*SIGSEGV.*events.*first.*last/i)
    expect(screen.getByText('1.1.0')).toBeInTheDocument()
    expect(screen.getByText('channel')).toBeInTheDocument()
    // The newest event is open from the start.
    expect(await screen.findByText(/render::paint/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /windows/ }))
    expect(screen.queryByText(/render::paint/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /windows/ }))
    expect(await screen.findByText(/render::paint/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Copy frames' }))
    expect(copyText).toHaveBeenCalledWith('render::paint\nrender::flush')
  })

  it('updates the status optimistically and rolls back when the PATCH fails', async () => {
    let fail: (error: Error) => void = () => undefined
    mockApi(() => new Promise((_resolve, reject) => { fail = reject }))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    await screen.findByRole('heading', { name: 'Segfault in renderer' })
    fireEvent.click(screen.getByRole('button', { name: 'Resolve' }))
    // Optimistic: reopen is offered while the request is still pending.
    expect(await screen.findByRole('button', { name: 'Reopen' })).toBeInTheDocument()
    expect(privateRequest).toHaveBeenCalledWith('PATCH', '/api/private/sites/7/app/issues/11', { body: { status: 'resolved' } })
    fail(new Error('500 Internal Server Error'))
    expect(await screen.findByRole('button', { name: 'Resolve' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Reopen' })).not.toBeInTheDocument()
    expect(await screen.findByRole('alert')).toHaveTextContent('500 Internal Server Error')
  })

  it('takes the second click of a double click for the same click, and moves the focus along', async () => {
    mockApi(() => new Promise(() => undefined))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    const archive = await screen.findByRole('button', { name: 'Archive until escalating' })
    // The time of the click itself, not of this test, which may be slow.
    const clickAt = (button: HTMLElement, time: number, count: number) => {
      const event = createEvent.click(button, { detail: count })
      Object.defineProperty(event, 'timeStamp', { value: time })
      fireEvent(button, event)
    }
    archive.focus()
    clickAt(archive, 1_000, 1)
    const unarchive = await screen.findByRole('button', { name: 'Unarchive' })
    await waitFor(() => expect(unarchive).toHaveFocus())
    clickAt(unarchive, 1_600, 2)
    // A touch screen counts every tap as the first.
    clickAt(unarchive, 1_300, 1)
    // A held Enter key repeats; the browser makes no click of a repetition that is prevented.
    expect(fireEvent.keyDown(unarchive, { key: 'Enter', repeat: true })).toBe(false)
    expect(fireEvent.keyDown(unarchive, { key: 'Enter' })).toBe(true)
    const patches = () => privateRequest.mock.calls.filter(([method]) => method === 'PATCH').map(([, , options]) => options.body)
    expect(patches()).toEqual([{ archive: true }])
    fireEvent.click(unarchive) // by keyboard: no detail
    await waitFor(() => expect(patches()).toEqual([{ archive: true }, { archive: false }]))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Resolve' })).toHaveFocus())
  })

  it('gives the focus back when a change by keyboard fails', async () => {
    let fail: (error: Error) => void = () => undefined
    mockApi(() => new Promise((_resolve, reject) => { fail = reject }))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    const ignore = await screen.findByRole('button', { name: 'Ignore' })
    ignore.focus()
    fireEvent.click(ignore)
    await waitFor(() => expect(screen.getByRole('button', { name: 'Reopen' })).toHaveFocus())
    fail(new Error('busy'))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Resolve' })).toHaveFocus())
  })

  it('a failed change takes back its own fields only', async () => {
    const fail: Record<string, (error: Error) => void> = {}
    mockApi(() => Promise.resolve({}))
    const answer = privateRequest.getMockImplementation()!
    let loaded = false
    privateRequest.mockImplementation((method: string, path: string, options?: { body: object }) => {
      if (method === 'PATCH') return new Promise((_resolve, reject) => { fail[Object.keys(options!.body)[0]] = reject })
      // Only the first load is answered, so the page shows what the changes themselves left behind.
      if (path.includes('/issues/11?')) { if (loaded) return new Promise(() => undefined); loaded = true }
      return answer(method, path)
    })
    renderWithQuery(<IssueDetail {...props} canEdit />)
    await screen.findByLabelText('Assignee')
    await choose('Priority', 'High')
    await waitFor(() => expect(fail.priority).toBeDefined())
    fireEvent.click(screen.getByRole('button', { name: 'Resolve' }))
    await screen.findByRole('button', { name: 'Reopen' })
    fail.priority(new Error('busy'))
    await waitFor(() => expect(screen.getByLabelText('Priority')).toHaveTextContent('Medium'))
    expect(screen.getByRole('button', { name: 'Reopen' })).toBeInTheDocument()
  })

  it('shows the end of a snooze in UTC, whatever offset the server sends', async () => {
    mockApi(() => Promise.resolve({}))
    const answer = privateRequest.getMockImplementation()!
    privateRequest.mockImplementation((method: string, path: string) => path.includes('/issues/11?') ? Promise.resolve({ ...detail('ignored'), snooze_until: '2026-11-15T10:30:00+02:00' }) : answer(method, path))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    expect(await screen.findByText(/^Snoozed until Nov 15, 2026, 8:30 AM/)).toBeInTheDocument()
  })

  it('resolves in the next release and ignores', async () => {
    mockApi(() => Promise.resolve({}))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    await screen.findByRole('heading', { name: 'Segfault in renderer' })
    fireEvent.click(screen.getByRole('button', { name: 'Resolve in next release' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('PATCH', expect.any(String), { body: { status: 'resolved', resolved_in_release: 'next' } }))
  })

  it('hides the actions from viewers', async () => {
    mockApi(() => Promise.resolve({}))
    renderWithQuery(<IssueDetail {...props} canEdit={false} />)
    await screen.findByRole('heading', { name: 'Segfault in renderer' })
    for (const name of ['Resolve', 'Resolve in next release', 'Ignore', 'Reopen']) expect(screen.queryByRole('button', { name })).not.toBeInTheDocument()
  })

  it('shows the number that merging asks for', async () => {
    mockApi(() => Promise.resolve({}))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    expect(await screen.findByText('Issue #11')).toBeInTheDocument()
    expect(screen.getByText(/their numbers, for example #12, #15/)).toBeInTheDocument()
  })

  it('assigns the issue to a member and changes the priority', async () => {
    mockApi(() => Promise.resolve({}))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    await screen.findByRole('heading', { name: 'Segfault in renderer' })
    await screen.findByLabelText('Assignee')
    await choose('Assignee', 'Grace')
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('PATCH', '/api/private/sites/7/app/issues/11', { body: { assignee: 4 } }))
    await choose('Priority', 'High')
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('PATCH', '/api/private/sites/7/app/issues/11', { body: { priority: 'high' } }))
  })

  it('sends nothing while a keyboard user moves through the choices, only the one that is chosen', async () => {
    mockApi(() => Promise.resolve({}))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    const assignee = await screen.findByRole('combobox', { name: 'Assignee' })
    const patches = () => privateRequest.mock.calls.filter(([method]) => method === 'PATCH')
    fireEvent.keyDown(assignee, { key: 'g' })
    fireEvent.keyDown(assignee, { key: 'ArrowDown' })
    const list = await screen.findByRole('listbox')
    fireEvent.keyDown(list, { key: 'ArrowDown' })
    fireEvent.keyDown(list, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('listbox')).not.toBeInTheDocument())
    expect(patches()).toHaveLength(0)
    await choose('Assignee', 'Grace')
    await waitFor(() => expect(patches()).toHaveLength(1))
  })

  it('archives and snoozes from the status controls', async () => {
    mockApi(() => Promise.resolve({}))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    await screen.findByRole('heading', { name: 'Segfault in renderer' })
    fireEvent.click(screen.getByRole('button', { name: 'Archive until escalating' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('PATCH', expect.any(String), { body: { archive: true } }))
    await choose('Snooze', 'Until 10 more users')
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('PATCH', expect.any(String), { body: { snooze: { users: 10 } } }))
  })

  it('posts a comment and lists existing ones', async () => {
    mockApi(() => Promise.resolve({}))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    expect(await screen.findByText('Looks like the renderer')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Comment' })).toBeDisabled()
    fireEvent.change(screen.getByLabelText('Add a comment'), { target: { value: '  Reproduced on 1.2.0  ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Comment' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('POST', '/api/private/sites/7/app/issues/11/comments', { body: { body: 'Reproduced on 1.2.0' } }))
    await waitFor(() => expect(screen.getByLabelText('Add a comment')).toHaveValue(''))
  })

  it('renders every kind of activity on the timeline', async () => {
    mockApi(() => Promise.resolve({}))
    renderWithQuery(<IssueDetail {...props} canEdit />)
    await screen.findByText(/first seen in 1\.0\.0/)
    const timeline = screen.getByRole('list', { name: 'Activity timeline' })
    const text = timeline.textContent ?? ''
    for (const expected of [
      'changed the status from Open to Resolved in the next release', 'assigned the issue to Grace', 'removed the assignee',
      'changed the priority from Medium to High', 'snoozed the issue until Nov 15, 2026, 8:30 AM or for 10 more users',
      'archived the issue until it escalates', 'commented', 'regressed in 1.2.0', 'first seen in 1.0.0',
    ]) expect(text).toContain(expected)
    expect(text).toContain('System regressed')
  })

  it('shows the workflow read-only to viewers', async () => {
    mockApi(() => Promise.resolve({}))
    renderWithQuery(<IssueDetail {...props} canEdit={false} />)
    await screen.findByRole('heading', { name: 'Segfault in renderer' })
    expect(screen.getByLabelText('Assignee')).toBeDisabled()
    expect(screen.getByLabelText('Priority')).toBeDisabled()
    expect(screen.queryByLabelText('Snooze')).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Add a comment')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Archive until escalating' })).not.toBeInTheDocument()
  })

  it('renders the GitHub link only for https github.com URLs', async () => {
    privateRequest.mockImplementation((method: string, path: string) => {
      if (method !== 'GET') return Promise.resolve({})
      if (path.includes('/app/events/')) return Promise.reject(new Error('404'))
    if (path.includes('/events?')) return Promise.resolve(eventPage())
      if (path.includes('/releases')) return Promise.resolve({ releases: [] })
      if (path.includes('/assignees')) return Promise.resolve({ members: [] })
      if (path.includes('/comments')) return Promise.resolve({ comments: [] })
      if (path.includes('/activity')) return Promise.resolve({ activity: [] })
      return Promise.resolve({ ...detail(), github_url: 'javascript:alert(1)' })
    })
    renderWithQuery(<IssueDetail {...props} canEdit />)
    await screen.findByRole('heading', { name: 'Segfault in renderer' })
    expect(screen.queryByRole('link', { name: 'GitHub issue' })).not.toBeInTheDocument()
  })
})
