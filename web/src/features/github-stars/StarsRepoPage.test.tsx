import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  Link: ({ to, params, children, ...rest }: { to: string; params?: Record<string, string>; children: React.ReactNode }) => (
    <a href={to.replace(/\$(\w+)/g, (_m, key: string) => params?.[key] ?? '').replace(/\/$/, '')} {...rest}>{children}</a>
  ),
}))

const api = vi.hoisted(() => ({
  useStarsSummary: vi.fn(), useStarsSeries: vi.fn(), useStarsEvents: vi.fn(), useStarsAnnotations: vi.fn(),
  useAddStarsAnnotation: vi.fn(), useDeleteStarsAnnotation: vi.fn(), useEraseStarsUser: vi.fn(),
  useStarsRepos: vi.fn(), useAddStarsRepo: vi.fn(), useUpdateStarsRepo: vi.fn(), useDeleteStarsRepo: vi.fn(),
  useRotateStarsSecret: vi.fn(), useSyncStarsRepo: vi.fn(),
}))
vi.mock('./githubStarsApi', async (importOriginal) => ({ ...(await importOriginal<typeof import('./githubStarsApi')>()), ...api }))

vi.mock('@/lib/localTime', async (original) => ({ ...await original<typeof import('@/lib/localTime')>(), browserZone: () => 'Europe/Berlin' }))
vi.mock('./StarsTrending', () => ({ StarsTrending: () => null }))
vi.mock('./StarsAlerts', () => ({ StarsAlerts: () => null }))

import { StarsRepoPage } from './StarsRepoPage'
import { markerBucket } from './StarsChart'

const point = (bucket: string, gained: number, lost: number, cumulative: number) => ({ bucket, gained, lost, net: gained - lost, cumulative })
const days = [
  point('2026-10-01T00:00:00+05:45', 1, 0, 2),
  point('2026-10-02T00:00:00+05:45', 1, 1, 2),
  point('2026-10-03T00:00:00+05:45', 0, 0, 2),
]

const mutation = (overrides: Record<string, unknown> = {}) => ({ mutate: vi.fn(), reset: vi.fn(), isPending: false, error: null, ...overrides })

const repo = (over: Record<string, unknown> = {}) => ({
  id: 1, org_id: 1, repo: 'velixio/supermetry', public_counter: true, enabled: true, time_zone: 'Asia/Kathmandu', has_token: true,
  webhook_url: 'https://stats.example.test/api/github/webhook/abcd1234efgh5678', public_count_url: 'https://stats.example.test/api/github/stars/velixio/supermetry', created_at: '2026-10-01T00:00:00Z',
  last_webhook_at: '2026-10-02T05:00:00Z', last_reconcile_at: '2026-10-03T00:00:00Z', last_error: null, history_complete: true, ...over,
})

type Overrides = {
  repos?: unknown[]; events?: unknown; annotations?: unknown[]; erase?: ReturnType<typeof mutation>; add?: ReturnType<typeof mutation>
  remove?: ReturnType<typeof mutation>; addRepo?: ReturnType<typeof mutation>; updateRepo?: ReturnType<typeof mutation>
  deleteRepo?: ReturnType<typeof mutation>; rotate?: ReturnType<typeof mutation>; sync?: ReturnType<typeof mutation>
}

function ready(overrides: Overrides = {}) {
  api.useStarsRepos.mockReturnValue({ isPending: false, isError: false, data: { data: overrides.repos ?? [repo()] } })
  api.useAddStarsRepo.mockReturnValue(overrides.addRepo ?? mutation())
  api.useUpdateStarsRepo.mockReturnValue(overrides.updateRepo ?? mutation())
  api.useDeleteStarsRepo.mockReturnValue(overrides.deleteRepo ?? mutation())
  api.useRotateStarsSecret.mockReturnValue(overrides.rotate ?? mutation())
  api.useSyncStarsRepo.mockReturnValue(overrides.sync ?? mutation())
  api.useStarsSummary.mockReturnValue({
    isPending: false, isError: false, error: null,
    data: { stars: 1234, forks: 5, watchers: 6, open_issues: 7, updated_at: '2026-10-03T00:00:00Z', net_24h: 3, net_7d: -2, recorded: 1234 },
  })
  api.useStarsSeries.mockReturnValue({ isPending: false, isError: false, data: { time_zone: 'Asia/Kathmandu', data: days } })
  api.useStarsAnnotations.mockReturnValue({ data: { data: overrides.annotations ?? [{ id: 9, at: '2026-10-02T04:00:00Z', label: 'Launch', created_by: 1 }] } })
  api.useStarsEvents.mockReturnValue(overrides.events ?? {
    isSuccess: true, isError: false, hasNextPage: true, isFetchingNextPage: false, fetchNextPage: vi.fn(),
    data: { pages: [{ data: [
      { id: 2, user_id: 2, login: 'bob', action: 'unstarred', occurred_at: '2026-10-02T05:00:00Z', source: 'webhook' },
      { id: 1, user_id: 1, login: 'alice', action: 'starred', occurred_at: '2026-10-02T03:00:00Z', source: 'backfill' },
    ], next_cursor: 'c1' }] },
  })
  api.useAddStarsAnnotation.mockReturnValue(overrides.add ?? mutation())
  api.useDeleteStarsAnnotation.mockReturnValue(overrides.remove ?? mutation())
  api.useEraseStarsUser.mockReturnValue(overrides.erase ?? mutation())
}

const removed = vi.fn()
function Detail({ owner = 'Velixio', name = 'SuperMetry', canManage = true }: { owner?: string; name?: string; canManage?: boolean }) {
  return <StarsRepoPage org="acme" orgId={1} canManage={canManage} owner={owner} name={name} onRemoved={removed} />
}

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

describe('markerBucket', () => {
  it('maps an instant to the bucket that contains it', () => {
    expect(markerBucket(days, 'day', '2026-10-02T04:00:00Z', 'Asia/Kathmandu')).toBe(days[1].bucket)
    expect(markerBucket(days, 'day', '2026-10-03T10:00:00Z', 'Asia/Kathmandu')).toBe(days[2].bucket)
  })
  it('ignores instants outside the range', () => {
    expect(markerBucket(days, 'day', '2026-09-01T00:00:00Z', 'Asia/Kathmandu')).toBeUndefined()
    expect(markerBucket(days, 'day', '2026-10-05T00:00:00Z', 'Asia/Kathmandu')).toBeUndefined()
    expect(markerBucket([], 'day', '2026-10-02T00:00:00Z', 'Asia/Kathmandu')).toBeUndefined()
  })
})

describe('markerBucket when the clock changes', () => {
  const zone = 'America/New_York'
  // 1 November 2026 has 25 hours in New York, 8 March 2026 has 23.
  const autumn = [point('2026-10-31T00:00:00-04:00', 1, 0, 1), point('2026-11-01T00:00:00-04:00', 1, 0, 2), point('2026-11-02T00:00:00-05:00', 1, 0, 3)]
  it('keeps the last hour of a day of 25 hours', () => {
    expect(markerBucket(autumn, 'day', '2026-11-01T23:30:00-05:00', zone)).toBe(autumn[1].bucket)
    expect(markerBucket(autumn, 'day', '2026-11-02T00:00:00-05:00', zone)).toBe(autumn[2].bucket)
  })
  it('keeps it when that day is the last one of the chart', () => {
    expect(markerBucket(autumn.slice(0, 2), 'day', '2026-11-01T23:30:00-05:00', zone)).toBe(autumn[1].bucket)
    expect(markerBucket(autumn.slice(0, 2), 'day', '2026-11-02T00:00:00-05:00', zone)).toBeUndefined()
  })
  it('ends a last day of 23 hours at midnight', () => {
    const spring = [point('2026-03-08T00:00:00-05:00', 1, 0, 1)]
    expect(markerBucket(spring, 'day', '2026-03-08T23:30:00-04:00', zone)).toBe(spring[0].bucket)
    expect(markerBucket(spring, 'day', '2026-03-09T00:30:00-04:00', zone)).toBeUndefined()
  })
  it('puts both passes of a repeated hour in its one bucket', () => {
    const hours = [point('2026-11-01T01:00:00-04:00', 1, 0, 1), point('2026-11-01T02:00:00-05:00', 1, 0, 2)]
    expect(markerBucket(hours, 'hour', '2026-11-01T01:30:00-05:00', zone)).toBe(hours[0].bucket)
    expect(markerBucket(hours.slice(0, 1), 'hour', '2026-11-01T01:30:00-05:00', zone)).toBe(hours[0].bucket)
  })
})

describe('markerBucket in the hours that the server sends', () => {
  // Berlin repeats 02:00 on 25 October 2026 and skips it on 29 March, Auckland repeats it on 5 April.
  it.each([
    ['Europe/Berlin', '2026-10-25T02:30:00+02:00', ['2026-10-25T01:00:00+02:00', '2026-10-25T02:00:00+02:00', '2026-10-25T03:00:00+01:00']],
    ['Europe/Berlin', '2026-10-25T02:30:00+01:00', ['2026-10-25T01:00:00+02:00', '2026-10-25T02:00:00+02:00', '2026-10-25T03:00:00+01:00']],
    ['Pacific/Auckland', '2026-04-05T02:30:00+13:00', ['2026-04-05T01:00:00+13:00', '2026-04-05T02:00:00+13:00', '2026-04-05T03:00:00+12:00']],
    ['Pacific/Auckland', '2026-04-05T02:30:00+12:00', ['2026-04-05T01:00:00+13:00', '2026-04-05T02:00:00+13:00', '2026-04-05T03:00:00+12:00']],
    ['Europe/Berlin', '2026-03-29T03:30:00+02:00', ['2026-03-29T01:00:00+01:00', '2026-03-29T03:00:00+02:00', '2026-03-29T04:00:00+02:00']],
  ])('%s at %s', (zone, at, starts) => {
    expect(markerBucket(starts.map((start) => point(start, 0, 0, 1)), 'hour', at, zone)).toBe(starts[1])
  })
})

describe('markerBucket in months', () => {
  it('ends a month bucket where the next one starts', () => {
    const months = [point('2026-08-01T00:00:00+05:30', 1, 0, 1), point('2026-09-01T00:00:00+05:30', 1, 0, 2)]
    expect(markerBucket(months, 'month', '2026-08-31T12:00:00+05:30', 'Asia/Kolkata')).toBe(months[0].bucket)
    expect(markerBucket(months, 'month', '2026-09-15T00:00:00+05:30', 'Asia/Kolkata')).toBe(months[1].bucket)
    expect(markerBucket(months, 'month', '2026-11-15T00:00:00+05:30', 'Asia/Kolkata')).toBeUndefined()
  })
})

describe('StarsRepoPage', () => {
  it('shows the live counters and the accessible chart table', () => {
    ready()
    render(<Detail />)

    expect(screen.getByRole('heading', { level: 1, name: 'velixio/supermetry' })).toBeVisible()
    expect(screen.getByText('1,234')).toBeVisible()
    expect(screen.getByText('+3')).toBeVisible()
    expect(screen.getByText('-2')).toBeVisible()
    const table = screen.getByRole('table', { name: 'Star changes per bucket' })
    const rows = within(table).getAllByRole('row')
    expect(rows).toHaveLength(4)
    expect(rows[2]).toHaveTextContent('Marker: Launch')
    expect(within(rows[2]).getAllByRole('cell').map((cell) => cell.textContent)).toEqual(['1', '1', '2'])
  })

  it('switches the chart between hour and day buckets', () => {
    ready()
    render(<Detail />)
    expect(api.useStarsSeries).toHaveBeenLastCalledWith(1, 'day')
    fireEvent.click(screen.getByRole('radio', { name: 'Hour' }))
    expect(api.useStarsSeries).toHaveBeenLastCalledWith(1, 'hour')
  })

  it('shows the gain per hour in hour mode and per day in day mode', () => {
    ready()
    const hours = [2, 0, 5, -1, 3].map((net, i) => ({ bucket: `2026-10-23T${String(9 + i).padStart(2, '0')}:00:00+05:30`, gained: Math.max(net, 0), lost: Math.max(-net, 0), net, cumulative: 100 + i }))
    const daily = [4, 10].map((net, i) => ({ bucket: `2026-10-${22 + i}T00:00:00+05:30`, gained: net, lost: 0, net, cumulative: 200 + i }))
    api.useStarsSeries.mockImplementation((_id: number, granularity: string) => ({ isPending: false, isError: false, data: { time_zone: 'Asia/Kolkata', data: granularity === 'hour' ? hours : daily } }))
    render(<Detail />)
    const day = screen.getByRole('group', { name: 'Gain per day' })
    expect(within(day).getByText('Today').nextSibling).toHaveTextContent('+10')
    expect(within(day).getByText('Yesterday').nextSibling).toHaveTextContent('+4')
    expect(within(day).getByText('Average per day').nextSibling).toHaveTextContent('+7')
    fireEvent.click(screen.getByRole('radio', { name: 'Hour' }))
    const hour = screen.getByRole('group', { name: 'Gain per hour' })
    expect(within(hour).getByText('This hour').nextSibling).toHaveTextContent('+3')
    expect(within(hour).getByText('Previous hour').nextSibling).toHaveTextContent('-1')
    expect(within(hour).getByText('Average per hour').nextSibling).toHaveTextContent('+1.8')
    expect(within(hour).getByText('Peak hour').nextSibling).toHaveTextContent('+5')
    expect(screen.queryByRole('group', { name: 'Gain per day' })).toBeNull()
  })

  it('reports other failures with a retry', () => {
    ready()
    const refetch = vi.fn()
    api.useStarsSummary.mockReturnValue({ isPending: false, isError: true, error: new Error('boom'), refetch })
    render(<Detail />)
    expect(screen.getByRole('alert', { name: '' })).toHaveTextContent('boom')
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(refetch).toHaveBeenCalled()
  })

  it('shows empty states for events and annotations', () => {
    ready({ annotations: [], events: { isSuccess: true, isError: false, hasNextPage: false, data: { pages: [{ data: [], next_cursor: null }] } } })
    render(<Detail />)
    expect(screen.getByText('No star events recorded yet.')).toBeVisible()
    expect(screen.getByText('No annotations yet.')).toBeVisible()
  })

  it('adds an annotation at a time on the clocks of the repository, but not at one that they skip', () => {
    const add = mutation()
    ready({ add, repos: [repo({ time_zone: 'America/New_York' })] })
    render(<Detail />)
    const at = screen.getByLabelText('Date and time')
    fireEvent.change(screen.getByLabelText('Label'), { target: { value: 'Release' } })
    fireEvent.change(at, { target: { value: '2030-03-10T02:30' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add annotation' }))
    expect(at).toBeInvalid()
    expect(add.mutate).not.toHaveBeenCalled()
    fireEvent.change(at, { target: { value: '2030-03-10T03:30' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add annotation' }))
    expect(add.mutate).toHaveBeenCalledWith({ at: '2030-03-10T07:30:00.000Z', label: 'Release' }, expect.anything())
  })

  it('lists the annotations in the zone of the chart, and names it when the browser has another one', () => {
    ready({ annotations: [{ id: 9, at: '2026-10-02T20:00:00Z', label: 'Launch', created_by: 1 }] })
    const { unmount } = render(<Detail />)
    const section = () => within(screen.getByRole('region', { name: 'Annotations' }))
    expect(section().getByRole('listitem')).toHaveTextContent(/Oct 3, 2026, 1:45\sAM/)
    expect(section().getByText('Times in Asia/Kathmandu')).toBeVisible()
    unmount()
    ready({ repos: [repo({ time_zone: 'Europe/Berlin' })] })
    render(<Detail />)
    expect(section().queryByText(/^Times in/)).toBeNull()
  })

  it('shows every time of the repository on its clocks, like the pages of a project', () => {
    ready()
    const { unmount } = render(<Detail />)
    const status = within(screen.getByRole('region', { name: 'Status of velixio/supermetry' }))
    expect(status.getByText(/Oct 2, 2026, 10:45\sAM/)).toBeVisible()
    expect(status.getByText(/Oct 3, 2026, 5:45\sAM/)).toBeVisible()
    const counters = within(screen.getByRole('region', { name: 'Stars' }))
    expect(counters.getByText(/^Updated Oct 3, 2026, 5:45\sAM/)).toBeVisible()
    expect(counters.getByText('Times in Asia/Kathmandu')).toBeVisible()
    const events = within(screen.getByRole('region', { name: 'Star events' }))
    expect(events.getByRole('cell', { name: /Oct 2, 2026, 8:45\sAM/ })).toBeVisible()
    expect(events.getByText('Times in Asia/Kathmandu')).toBeVisible()
    unmount()
    ready({ repos: [repo({ time_zone: 'Europe/Berlin' })] })
    render(<Detail />)
    expect(screen.queryByText(/^Times in/)).toBeNull()
  })

  it('loads more events with the cursor', () => {
    const fetchNextPage = vi.fn(async () => ({ error: null, isFetchNextPageError: false }))
    ready({ events: {
      isSuccess: true, isError: false, hasNextPage: true, isFetchingNextPage: false, fetchNextPage,
      data: { pages: [{ data: [{ id: 1, user_id: 1, login: 'alice', action: 'starred', occurred_at: '2026-10-02T03:00:00Z', source: 'webhook' }], next_cursor: 'c1' }] },
    } })
    render(<Detail />)
    fireEvent.click(screen.getByRole('button', { name: 'Load more' }))
    expect(fetchNextPage).toHaveBeenCalled()
  })

  it('adds and deletes annotations', () => {
    const add = mutation()
    const remove = mutation()
    ready({ add, remove })
    render(<Detail />)
    const submit = screen.getByRole('button', { name: 'Add annotation' })
    expect(submit).toBeDisabled()
    fireEvent.change(screen.getByLabelText('Label'), { target: { value: '  Show HN  ' } })
    fireEvent.change(screen.getByLabelText('Date and time'), { target: { value: '2026-10-02T10:30' } })
    fireEvent.click(submit)
    expect(add.mutate).toHaveBeenCalledWith({ at: '2026-10-02T04:45:00.000Z', label: 'Show HN' }, expect.any(Object))
    fireEvent.click(screen.getByRole('button', { name: 'Delete annotation Launch' }))
    expect(remove.mutate).toHaveBeenCalledWith(9)
  })

  it('erases a user only after confirmation', () => {
    const erase = mutation()
    ready({ erase })
    render(<Detail />)
    fireEvent.click(screen.getByRole('button', { name: 'Erase user data (alice)' }))
    const dialog = screen.getByRole('alertdialog', { name: 'Erase events of alice?' })
    expect(erase.mutate).not.toHaveBeenCalled()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Erase events' }))
    expect(erase.mutate).toHaveBeenCalledWith('alice', expect.any(Object))
    expect(within(dialog).getByText(/ignores their future stars/)).toBeVisible()
  })

  it('validates the login before opening the erase dialog', () => {
    ready()
    render(<Detail />)
    const submit = screen.getByRole('button', { name: 'Erase user data' })
    expect(submit).toBeDisabled()
    fireEvent.change(screen.getByLabelText('GitHub login'), { target: { value: 'bad login' } })
    expect(submit).toBeDisabled()
    fireEvent.change(screen.getByLabelText('GitHub login'), { target: { value: 'carol' } })
    fireEvent.click(submit)
    expect(screen.getByRole('alertdialog', { name: 'Erase events of carol?' })).toBeVisible()
  })

  it('resolves the repository from the URL case-insensitively and links back to the overview', () => {
    ready({ repos: [repo(), repo({ id: 2, repo: 'velixio/docs' })] })
    render(<Detail />)
    expect(screen.getByRole('heading', { level: 1, name: 'velixio/supermetry' })).toBeVisible()
    expect(api.useStarsSummary).toHaveBeenLastCalledWith(1)
    expect(screen.getByRole('link', { name: 'All repositories' })).toHaveAttribute('href', '/app/acme/github-stars')
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
  })

  it('shows a not-found state with a link back for an unknown repository', () => {
    ready()
    render(<Detail name="missing" />)
    expect(screen.getByText('Repository not found')).toBeVisible()
    expect(screen.getByText('velixio/missing is not a tracked repository.')).toBeVisible()
    expect(screen.getByRole('link', { name: 'All repositories' })).toHaveAttribute('href', '/app/acme/github-stars')
    expect(screen.queryByRole('region', { name: /^Status of/ })).not.toBeInTheDocument()
  })

  it('shows the rotated secret on the repository page', () => {
    const rotate = mutation()
    rotate.mutate.mockImplementation((_id, options) => options.onSuccess({ repo: repo(), webhook_secret: 'rot', webhook_url: 'https://stats.example.test/x' }))
    ready({ rotate })
    render(<Detail />)
    fireEvent.click(screen.getByRole('button', { name: 'Rotate secret' }))
    fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Rotate secret' }))
    expect(screen.getByRole('region', { name: 'Webhook for velixio/supermetry' })).toBeVisible()
  })

  it('shows the status line and the last error', () => {
    ready({ repos: [repo({ last_error: 'github rate limit or access denied', last_webhook_at: null })] })
    render(<Detail />)
    const status = screen.getByRole('region', { name: 'Status of velixio/supermetry' })
    expect(within(status).getByText('none received yet')).toBeVisible()
    expect(within(status).getByRole('alert')).toHaveTextContent('github rate limit or access denied')
    expect(within(status).getByText('Asia/Kathmandu')).toBeVisible()
  })

  it('gives sibling sections distinct keys, so an update never duplicates the status card', () => {
    const error = vi.spyOn(console, 'error').mockImplementation(() => undefined)
    ready({ sync: mutation({ isSuccess: false }) })
    const { rerender } = render(<Detail />)
    ready({ sync: mutation({ isSuccess: true }) })
    rerender(<Detail />)
    expect(screen.getAllByRole('region', { name: 'Status of velixio/supermetry' })).toHaveLength(1)
    const duplicateKeys = error.mock.calls.filter((call) => String(call[0]).includes('same key'))
    error.mockRestore()
    expect(duplicateKeys).toHaveLength(0)
  })

  it('toggles enabled and starts a sync', () => {
    const updateRepo = mutation()
    const sync = mutation()
    ready({ updateRepo, sync })
    render(<Detail />)
    fireEvent.click(screen.getByRole('switch', { name: 'Enabled' }))
    expect(updateRepo.mutate).toHaveBeenCalledWith({ id: 1, patch: { enabled: false } })
    fireEvent.click(screen.getByRole('button', { name: 'Sync now' }))
    expect(sync.mutate).toHaveBeenCalledWith(1)
  })

  it('saves the time zone and can clear the token', () => {
    const updateRepo = mutation()
    ready({ updateRepo })
    render(<Detail />)
    fireEvent.click(screen.getByRole('button', { name: 'Settings' }))
    const dialog = screen.getByRole('dialog', { name: 'Settings for velixio/supermetry' })
    fireEvent.change(within(dialog).getByLabelText(/^Time zone/), { target: { value: 'UTC' } })
    fireEvent.click(within(dialog).getByRole('checkbox', { name: 'Remove the stored token' }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save' }))
    expect(updateRepo.mutate).toHaveBeenCalledWith({ id: 1, patch: { time_zone: 'UTC', public_counter: true, clear_token: true } }, expect.any(Object))
  })

  it('rotates the secret only after confirmation and shows the new one', () => {
    const rotate = mutation()
    rotate.mutate.mockImplementation((_id, options) => options.onSuccess({ repo: repo(), webhook_secret: 'newsecret', webhook_url: 'https://stats.example.test/x' }))
    ready({ rotate })
    render(<Detail />)
    fireEvent.click(screen.getByRole('button', { name: 'Rotate secret' }))
    expect(rotate.mutate).not.toHaveBeenCalled()
    fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Rotate secret' }))
    expect(rotate.mutate).toHaveBeenCalledWith(1, expect.any(Object))
    expect(screen.getByText('newsecret')).toBeVisible()
  })

  it('offers disable as the safe default and asks twice before removing data', () => {
    const deleteRepo = mutation()
    deleteRepo.mutate.mockImplementation((_vars, options) => options.onSuccess())
    ready({ deleteRepo })
    render(<Detail />)
    fireEvent.click(screen.getByRole('button', { name: 'Remove' }))
    const dialog = screen.getByRole('dialog', { name: 'Remove velixio/supermetry' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Remove repository and all its data' }))
    expect(deleteRepo.mutate).not.toHaveBeenCalled()
    const confirm = screen.getByRole('dialog', { name: 'Remove velixio/supermetry and all its data?' })
    fireEvent.click(within(confirm).getByRole('button', { name: 'Back' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Disable and keep history' }))
    expect(deleteRepo.mutate).toHaveBeenCalledWith({ id: 1, deleteData: false }, expect.any(Object))
    expect(removed).not.toHaveBeenCalled() // a plain disable keeps the repository and the page
    fireEvent.click(screen.getByRole('button', { name: 'Remove' }))
    fireEvent.click(screen.getByRole('button', { name: 'Remove repository and all its data' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove with data' }))
    expect(deleteRepo.mutate).toHaveBeenLastCalledWith({ id: 1, deleteData: true }, expect.any(Object))
    expect(removed).toHaveBeenCalledTimes(1) // removing with data returns to the overview
  })

  it('shows full numbers with thousands separators, never compact ones', () => {
    ready()
    api.useStarsSummary.mockReturnValue({
      isPending: false, isError: false, error: null,
      data: { stars: 82412, forks: 12345, watchers: 20000, open_issues: 10001, updated_at: '2026-10-03T00:00:00Z', net_24h: 15000, net_7d: -23456, recorded: 82412 },
    })
    render(<Detail />)
    for (const text of ['82,412', '12,345', '20,000', '10,001', '+15,000', '-23,456']) expect(screen.getByText(text)).toBeVisible()
    expect(screen.queryByText(/\d[.,]?\d*K/)).not.toBeInTheDocument()
  })

  it('shows the public count URL with a copy button', () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    ready()
    render(<Detail />)
    const status = screen.getByRole('region', { name: 'Status of velixio/supermetry' })
    expect(within(status).getByText('Public count URL')).toBeVisible()
    expect(within(status).getByText('https://stats.example.test/api/github/stars/velixio/supermetry')).toBeVisible()
    fireEvent.click(within(status).getByRole('button', { name: 'Copy Public count URL' }))
    expect(writeText).toHaveBeenCalledWith('https://stats.example.test/api/github/stars/velixio/supermetry')
  })

  it('shows the history import progress with full numbers while it is unfinished', () => {
    ready({ repos: [repo({ history_complete: false })] })
    api.useStarsSummary.mockReturnValue({
      isPending: false, isError: false, error: null,
      data: { stars: 82418, forks: 1, watchers: 1, open_issues: 1, updated_at: '2026-10-03T00:00:00Z', net_24h: 0, net_7d: 0, recorded: 31200 },
    })
    render(<Detail />)
    expect(screen.getByRole('status', { name: '' })).toHaveTextContent('History import: 31,200 of 82,418 stars (resumes automatically)')
  })

  it('says a large repository needs a token for its history import', () => {
    ready({ repos: [repo({ history_complete: false, has_token: false })] })
    api.useStarsSummary.mockReturnValue({
      isPending: false, isError: false, error: null,
      data: { stars: 82418, forks: 1, watchers: 1, open_issues: 1, updated_at: null, net_24h: 0, net_7d: 0, recorded: 10 },
    })
    render(<Detail />)
    expect(screen.getByText('History import needs a GitHub token')).toBeVisible()
    expect(screen.queryByText(/resumes automatically/)).not.toBeInTheDocument()
  })

  it('hides the import line once the history is complete or fully recorded', () => {
    ready()
    render(<Detail />)
    expect(screen.queryByText(/History import/)).not.toBeInTheDocument()
    ready({ repos: [repo({ history_complete: false })] })
    api.useStarsSummary.mockReturnValue({
      isPending: false, isError: false, error: null,
      data: { stars: 5, forks: 1, watchers: 1, open_issues: 1, updated_at: null, net_24h: 0, net_7d: 0, recorded: 5 },
    })
    cleanup()
    render(<Detail />)
    expect(screen.queryByText(/History import/)).not.toBeInTheDocument()
  })

  it('can switch the public counter on from the settings', () => {
    const updateRepo = mutation()
    ready({ repos: [repo({ public_counter: false })], updateRepo })
    render(<Detail />)
    const status = screen.getByRole('region', { name: 'Status of velixio/supermetry' })
    expect(within(status).getByText(/Star count is private/)).toBeVisible()
    expect(within(status).queryByText('Public count URL')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Settings' }))
    const dialog = screen.getByRole('dialog', { name: 'Settings for velixio/supermetry' })
    fireEvent.click(within(dialog).getByRole('checkbox', { name: /Public star counter/ }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save' }))
    expect(updateRepo.mutate).toHaveBeenCalledWith({ id: 1, patch: { time_zone: 'Asia/Kathmandu', public_counter: true } }, expect.any(Object))
  })

  it('is view-only for plain members: every management control is hidden, the data stays', () => {
    ready()
    render(<Detail canManage={false} />)
    expect(screen.getByText('1,234')).toBeVisible()
    expect(screen.getByRole('table', { name: 'Star changes per bucket' })).toBeVisible()
    expect(screen.getByText('Launch', { selector: 'strong' })).toBeVisible()
    expect(screen.getByText('alice')).toBeVisible()
    for (const name of ['Sync now', 'Settings', 'Rotate secret', 'Remove', 'Add annotation', 'Erase user data', 'Delete annotation Launch', 'Erase user data (alice)']) {
      expect(screen.queryByRole('button', { name })).not.toBeInTheDocument()
    }
    expect(screen.queryByRole('switch', { name: 'Enabled' })).not.toBeInTheDocument()
    expect(screen.queryByLabelText('GitHub login')).not.toBeInTheDocument()
    expect(screen.queryByText('Payload URL')).not.toBeInTheDocument()
    expect(screen.getByText(/Owners and admins can change repositories/)).toBeVisible()
  })

  it('offers a month mode with per-month gain figures', () => {
    ready()
    const months = [3, 8, -2].map((net, i) => ({ bucket: `2026-0${8 + i}-01T00:00:00+05:30`, gained: Math.max(net, 0), lost: Math.max(-net, 0), net, cumulative: [3, 11, 9][i] }))
    api.useStarsSeries.mockImplementation((_id: number, granularity: string) => ({ isPending: false, isError: false, data: { time_zone: 'Asia/Kolkata', data: granularity === 'month' ? months : days } }))
    render(<Detail />)
    fireEvent.click(screen.getByRole('radio', { name: 'Month' }))
    expect(api.useStarsSeries).toHaveBeenLastCalledWith(1, 'month')
    expect(screen.getByText(/Last 12 months/)).toBeVisible()
    const group = screen.getByRole('group', { name: 'Gain per month' })
    expect(within(group).getByText('This month').nextSibling).toHaveTextContent('-2')
    expect(within(group).getByText('Previous month').nextSibling).toHaveTextContent('+8')
    expect(within(group).getByText('Average per month').nextSibling).toHaveTextContent('+3')
    expect(within(group).getByText('Best month').nextSibling).toHaveTextContent('+8')
  })
})
