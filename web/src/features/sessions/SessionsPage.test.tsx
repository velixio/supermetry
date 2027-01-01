import { renderAuthorized as render } from '@/test/authorization'
import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

const { useSession, useSessions } = vi.hoisted(() => ({
  useSession: vi.fn(),
  useSessions: vi.fn(),
}))
vi.mock('./api', () => ({ useSession, useSessions }))

import { SourcesKeptContext } from '@/lib/sources-kept'
import { SessionsPage } from './SessionsPage'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const summary = {
  id: '301',
  started_at: '2026-10-08T08:00:00Z',
  duration_ms: 120000,
  pageviews: 2,
  events: 1,
  entry_page: '/',
  exit_page: '/pricing',
  source: 'Google',
  country: 'US',
  city: 'San Francisco',
  device: 'desktop',
  browser: 'Chrome',
  os: 'Linux',
  external_id: 'ada-42',
  has_replay: true,
}

describe('SessionsPage', () => {
  it('says from when on the activity of a filtered cohort counts', () => {
    useSessions.mockReturnValue({ data: { data: [summary], cohort_available_from: '2026-09-30' }, isPending: false, isError: false, isFetching: false })
    useSession.mockReturnValue({ isPending: false, isError: false })
    render(<SessionsPage timeZone="UTC" cursor={undefined} dateRange={{ from: '2026-10-01', to: '2026-10-08' }} filters={[]} page={1} onFirst={() => undefined} onNext={() => undefined} onPrevious={() => undefined} onSelect={() => undefined} selectedSessionId={undefined} siteId={7} />)
    expect(screen.getByText('Activity is available from Sep 30, 2026. Earlier activity in this window is not counted.')).toBeVisible()
  })

  it('renders full visitor dimensions and selects a timeline', async () => {
    const onSelect = vi.fn()
    useSessions.mockReturnValue({
      data: { data: [summary], next_cursor: 'next-page' },
      isPending: false,
      isError: false,
      isFetching: false,
    })
    useSession.mockReturnValue({ isPending: false, isError: false })

    render(<SessionsPage timeZone="UTC" cursor={undefined} dateRange={{ from: '2026-10-01', to: '2026-10-08' }} filters={[]} page={1} onFirst={() => undefined} onNext={() => undefined} onPrevious={() => undefined} onSelect={onSelect} selectedSessionId={undefined} siteId={7} />)

    const table = screen.getByRole('table', { name: 'Sessions' })
    expect(within(table).getByRole('cell', { name: 'ada-42' })).toBeVisible()
    expect(within(table).getByRole('cell', { name: '/ → /pricing' })).toBeVisible()
    expect(within(table).getByRole('columnheader', { name: 'Browser' })).toBeVisible()
    expect(within(table).getByRole('columnheader', { name: 'OS' })).toBeVisible()
    expect(within(table).getByRole('columnheader', { name: 'Device' })).toBeVisible()
    expect(within(table).getByText('San Francisco, United States')).toBeVisible()
    expect(within(table).queryByText('US')).not.toBeInTheDocument()
    expect(within(table).getByRole('img', { name: 'Chrome' })).toBeVisible()
    expect(within(table).getByRole('img', { name: 'Linux' })).toBeVisible()
    expect(within(table).getByRole('img', { name: 'Desktop' })).toBeVisible()
    for (const name of ['Chrome', 'Linux', 'Desktop']) {
      const icon = within(table).getByRole('img', { name })
      expect(icon).not.toHaveAttribute('tabindex')
      expect(icon).toHaveAttribute('title', name)
    }
    for (const value of ['San Francisco, United States', 'Google', 'Oct 8, 2026, 8:00 AM', '2m 0s', '2 / 1']) {
      const text = within(table).getByText(value)
      expect(text).toHaveClass('truncate')
      expect(text).toHaveAttribute('title', value)
    }
    fireEvent.click(within(table).getByRole('button', { name: 'View session 301' }))
    expect(onSelect).toHaveBeenCalledWith('301')
  })

  it('shows a single page once and keeps the full path in the title', () => {
    const path = '/docs/' + 'long-path-'.repeat(20)
    useSessions.mockReturnValue({ data: { data: [{ ...summary, entry_page: path, exit_page: path, pageviews: 1, browser: 'Vivaldi' }] } })
    useSession.mockReturnValue({ isPending: false, isError: false })
    const page = <SessionsPage timeZone="UTC" cursor={undefined} dateRange={{ from: '2026-10-01', to: '2026-10-08' }} filters={[]} page={1} onFirst={() => undefined} onNext={() => undefined} onPrevious={() => undefined} onSelect={() => undefined} selectedSessionId={undefined} siteId={7} />
    const { unmount } = render(page)

    const table = screen.getByRole('table', { name: 'Sessions' })
    expect(table).toHaveClass('table-fixed')
    expect(within(table).getByRole('img', { name: 'Vivaldi' }).querySelector('svg')).toBeVisible()
    expect(within(table).getByRole('cell', { name: path })).toHaveTextContent(path)
    expect(within(table).getByTitle(path)).toContainElement(within(table).getByText(path))
    expect(within(table).getByText(path)).toHaveClass('truncate')
    expect(screen.queryByRole('list', { name: 'Sessions' })).not.toBeInTheDocument()
    unmount()

    vi.stubGlobal('innerWidth', 767)
    render(page)
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
    expect(within(screen.getByRole('list', { name: 'Sessions' })).getByText(path)).toBeVisible()
  })

  function openSession(session: typeof summary) {
    useSessions.mockReturnValue({ data: { data: [session] } })
    useSession.mockReturnValue({ data: { session, timeline: [] } })
    render(<SessionsPage timeZone="UTC" dateRange={{ from: '2026-10-01', to: '2026-10-08' }} filters={[]} page={1} onFirst={() => undefined} onNext={() => undefined} onPrevious={() => undefined} onSelect={() => undefined} selectedSessionId={session.id} siteId={7} />)
    return within(screen.getByRole('dialog'))
  }

  it('shows visitor labels without hover in session details', () => {
    const details = openSession({ ...summary, browser: 'Vivaldi' })
    expect(details.getByText('Vivaldi')).toBeVisible()
    expect(details.getByText('Linux')).toBeVisible()
    expect(details.getByText('Desktop')).toBeVisible()
  })

  it('wraps full paths, source and profile in session details', () => {
    const prefix = 'a'.repeat(100)
    const details = openSession({ ...summary, entry_page: `/${prefix}1`, exit_page: `/${prefix}2`, source: prefix + '3', external_id: prefix + '4' })
    expect(details.getByText(`/${prefix}1 → /${prefix}2`)).toHaveClass('wrap-anywhere')
    expect(details.getByText(prefix + '3')).toHaveClass('[overflow-wrap:anywhere]')
    expect(details.getByText(prefix + '4')).toHaveClass('[overflow-wrap:anywhere]')
  })

  it('calls a session without a source direct only where the project keeps sources', () => {
    useSessions.mockReturnValue({ data: { data: [{ ...summary, source: '' }] }, isPending: false, isError: false, isFetching: false })
    useSession.mockReturnValue({ isPending: false, isError: false })
    const page = <SessionsPage timeZone="UTC" cursor={undefined} dateRange={{ from: '2026-10-01', to: '2026-10-08' }} filters={[]} page={1} onFirst={() => undefined} onNext={() => undefined} onPrevious={() => undefined} onSelect={() => undefined} selectedSessionId={undefined} siteId={7} />

    const { unmount } = render(page)
    expect(screen.getAllByText('Direct').length).toBeGreaterThan(0)
    unmount()

    render(<SourcesKeptContext.Provider value={false}>{page}</SourcesKeptContext.Provider>)
    expect(screen.queryByText('Direct')).toBeNull()
    expect(screen.getAllByText('—').length).toBeGreaterThan(0)
  })

  it('shows times in the zone of the project, in the list and in the timeline', () => {
    useSessions.mockReturnValue({ data: { data: [{ ...summary, started_at: '2026-10-08T23:30:00Z' }] }, isPending: false, isError: false, isFetching: false })
    useSession.mockReturnValue({ data: { session: summary, timeline: [{ ts: '2026-10-08T23:31:00Z', kind: 'pageview', name: 'pageview', page: '/', props: null }] }, isPending: false, isError: false })
    const view = render(<SessionsPage timeZone="Asia/Tokyo" cursor={undefined} dateRange={{ from: '2026-10-01', to: '2026-10-08' }} filters={[]} page={1} onFirst={() => undefined} onNext={() => undefined} onPrevious={() => undefined} onSelect={() => undefined} selectedSessionId={undefined} siteId={7} />)
    expect(within(screen.getByRole('table')).getByText('Oct 9, 2026, 8:30 AM')).toBeVisible()
    expect(screen.getByText('Times in Asia/Tokyo')).toBeVisible()

    view.rerender(<SessionsPage timeZone="Asia/Tokyo" cursor={undefined} dateRange={{ from: '2026-10-01', to: '2026-10-08' }} filters={[]} page={1} onFirst={() => undefined} onNext={() => undefined} onPrevious={() => undefined} onSelect={() => undefined} selectedSessionId="301" siteId={7} />)
    const timeline = within(screen.getByRole('dialog'))
    expect(timeline.getByText('Oct 9, 2026, 8:31 AM')).toBeVisible()
    expect(timeline.getByText('Times in Asia/Tokyo')).toBeVisible()
  })

  it('shows the selected session timeline in an accessible drawer', () => {
    useSessions.mockReturnValue({ data: { data: [summary] }, isPending: false, isError: false, isFetching: false })
    useSession.mockReturnValue({
      data: {
        session: summary,
        timeline: [
          { ts: '2026-10-08T08:00:00Z', kind: 'pageview', name: 'pageview', page: '/', props: null },
          { ts: '2026-10-08T08:01:00Z', kind: 'event', name: 'signup', page: '/pricing', props: { plan: 'pro' } },
        ],
      },
      isPending: false,
      isError: false,
    })

    render(<SessionsPage timeZone="UTC" cursor={undefined} dateRange={{ from: '2026-10-01', to: '2026-10-08' }} filters={[]} page={1} onFirst={() => undefined} onNext={() => undefined} onPrevious={() => undefined} onSelect={() => undefined} selectedSessionId="301" siteId={7} />)

    expect(screen.getByRole('dialog', { name: 'Session timeline' })).toBeVisible()
    expect(screen.getByText('signup')).toBeVisible()
    expect(screen.getByText('plan: pro')).toBeVisible()
    expect(screen.getByText(/session IDs reset daily/i)).toBeVisible()
  })

  it('keeps cards visible at 800px with a 20px default font', async () => {
    vi.stubGlobal('innerWidth', 800)
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: query !== '(min-width: 48rem)',
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
    useSessions.mockReturnValue({ data: { data: [summary] }, isPending: false, isError: false, isFetching: false })
    useSession.mockReturnValue({ isPending: false, isError: false })

    render(<SessionsPage timeZone="UTC" cursor={undefined} dateRange={{ from: '2026-10-01', to: '2026-10-08' }} filters={[]} page={1} onFirst={() => undefined} onNext={() => undefined} onPrevious={() => undefined} onSelect={() => undefined} selectedSessionId={undefined} siteId={7} />)

    expect(await screen.findByRole('list', { name: 'Sessions' })).toBeVisible()
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
  })

  it('renders every session dimension in an accessible mobile card', () => {
    const onSelect = vi.fn()
    vi.stubGlobal('innerWidth', 360)
    const onReplayChange = vi.fn()
    useSessions.mockReturnValue({ data: { data: [summary] }, isPending: false, isError: false, isFetching: false })
    useSession.mockReturnValue({ isPending: false, isError: false })

    render(<SessionsPage timeZone="UTC" cursor={undefined} dateRange={{ from: '2026-10-01', to: '2026-10-08' }} filters={[]} page={1} onFirst={() => undefined} onNext={() => undefined} onPrevious={() => undefined} onSelect={onSelect} selectedSessionId={undefined} siteId={7} org="acme" site="example" onReplayChange={onReplayChange} />)

    const cards = screen.getByRole('list', { name: 'Sessions' })
    expect(cards).toHaveClass('md:hidden')
    const card = within(cards).getByRole('listitem', { name: /session started/i })
    expect(within(card).getByText('/ → /pricing')).toBeVisible()
    expect(within(card).getByText('San Francisco, United States')).toBeVisible()
    expect(within(card).getByText('Google')).toBeVisible()
    expect(within(card).getByText('Chrome')).toBeVisible()
    expect(within(card).getByText('Linux')).toBeVisible()
    expect(within(card).getByText('Desktop')).toBeVisible()
    expect(within(card).getByText('ada-42')).toBeVisible()
    expect(within(card).getByText('2m 0s')).toBeVisible()
    expect(within(card).getByText('2 pages')).toBeVisible()
    expect(within(card).getByText('1 event')).toBeVisible()

    const timelineButton = within(card).getByRole('button', { name: 'View session 301' })
    const replayButton = within(card).getByRole('button', { name: 'Play replay' })
    expect(timelineButton).toHaveClass('max-sm:min-h-11')
    expect(replayButton).toHaveClass('max-sm:size-11')
    fireEvent.click(timelineButton)
    fireEvent.click(replayButton)
    expect(onSelect).toHaveBeenCalledWith('301')
    expect(onReplayChange).toHaveBeenCalledWith('301')
  })

  it('keeps the first table column sticky and defers lower-priority columns', () => {
    useSessions.mockReturnValue({ data: { data: [summary] }, isPending: false, isError: false, isFetching: false })
    useSession.mockReturnValue({ isPending: false, isError: false })

    render(<SessionsPage timeZone="UTC" cursor={undefined} dateRange={{ from: '2026-10-01', to: '2026-10-08' }} filters={[]} page={1} onFirst={() => undefined} onNext={() => undefined} onPrevious={() => undefined} onSelect={() => undefined} selectedSessionId={undefined} siteId={7} />)

    expect(screen.getByRole('table', { name: 'Sessions' })).toHaveClass('min-w-[680px]')
    expect(screen.getByRole('columnheader', { name: 'Started' })).toHaveClass('sticky', 'inset-s-0')
    expect(screen.getByRole('columnheader', { name: 'Browser' })).toHaveClass('hidden', 'lg:table-cell')
    expect(screen.getByRole('columnheader', { name: 'Location' })).toHaveClass('hidden', 'lg:table-cell')
    expect(screen.getByRole('columnheader', { name: 'Source' })).toHaveClass('hidden', 'xl:table-cell')
    expect(screen.getByRole('columnheader', { name: 'Profile' })).toHaveClass('hidden', 'xl:table-cell')
  })
})
