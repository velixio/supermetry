import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { switchLocale } from '@/lib/i18n'
import { browserZone } from '@/lib/localTime'
import { uiFlows } from '@/messages/uiFlows'

import { createShareApi } from './api'
import {
  ShareProblem,
  SharedDashboard,
  type ShareSummary,
} from './SharedDashboard'

const summary: ShareSummary = {
  sections: ['kpis', 'pages'],
  theme: 'system',
  date_label: 'Last 7 days',
  transparent_background: false,
  read_only: true,
  data: { totals: { visitors: 123, visits: 147, pageviews: 302 }, rows: [], columns: [] },
}

function renderDashboard(
  loadSummary = vi.fn().mockResolvedValue(summary),
  openShare = vi.fn().mockResolvedValue(undefined),
  loadSection = vi.fn().mockResolvedValue({ totals: {}, columns: ['page', 'visitors'], rows: [{ page: '/docs', visitors: 42 }] }),
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <SharedDashboard
        slug="weekly-review"
        loadSummary={loadSummary}
        openShare={openShare}
        loadSection={loadSection}
      />
    </QueryClientProvider>,
  )
  return { client, loadSummary, openShare, loadSection }
}

afterEach(cleanup)

describe('shared dashboard', () => {
  it('labels devices and unknown traffic sources without adding columns', async () => {
    const load = vi.fn().mockResolvedValue({ columns: ['device', 'source'], rows: [{ device: 'desktop', source: '' }] })
    renderDashboard(undefined, undefined, load)
    expect(await screen.findByRole('cell', { name: 'Desktop' })).toBeVisible()
    expect(screen.getByRole('cell', { name: 'Direct or unknown' })).toBeVisible()
    expect(screen.getAllByRole('cell')).toHaveLength(2)
  })

  it('uses current names when available and returns to goal numbers on the next request', async () => {
    const rows = [{ goal: '41', conversions: 8 }, { goal: '42', conversions: 7 }]
    const load = vi.fn()
      .mockResolvedValueOnce({ totals: {}, columns: ['goal', 'goal_name', 'conversions'], rows: [{ ...rows[0], goal_name: 'Registration' }, rows[1]] })
      .mockResolvedValueOnce({ totals: {}, columns: ['goal', 'conversions'], rows })
    const { client } = renderDashboard(vi.fn().mockResolvedValue({ ...summary, sections: ['goals'] }), undefined, load)
    expect(await screen.findByRole('cell', { name: 'Registration' })).toBeVisible()
    expect(screen.getByRole('cell', { name: '42' })).toBeVisible()
    expect(screen.getAllByRole('columnheader')).toHaveLength(2)
    await act(async () => { await client.invalidateQueries({ queryKey: ['share', 'weekly-review', 'section'] }) })
    expect(await screen.findByRole('cell', { name: '41' })).toBeVisible()
    expect(screen.queryByText('Registration')).not.toBeInTheDocument()
  })

  it('allows unbroken goal names to wrap while keeping counts on one line', async () => {
    const name = 'x'.repeat(150)
    const load = vi.fn().mockResolvedValue({
      totals: {}, columns: ['goal', 'goal_name', 'conversions'], rows: [{ goal: '41', goal_name: name, conversions: 87 }],
    })
    renderDashboard(vi.fn().mockResolvedValue({ ...summary, sections: ['goals'] }), undefined, load)
    expect(await screen.findByRole('cell', { name })).toHaveClass('wrap-anywhere')
    expect(screen.getByRole('cell', { name: '87' })).toHaveClass('whitespace-nowrap')
  })

  it('renders a read-only report without application navigation', async () => {
    renderDashboard()

    expect(await screen.findByRole('heading', { name: 'Shared dashboard' })).toBeVisible()
    expect(screen.queryByRole('navigation')).not.toBeInTheDocument()
    expect(screen.queryByText('Settings')).not.toBeInTheDocument()
    expect(await screen.findByText('123')).toBeVisible()
    expect(await screen.findByRole('heading', { name: 'Pages' })).toBeVisible()
    expect(await screen.findByText('/docs')).toBeVisible()
    expect(screen.queryByRole('heading', { name: 'Sources' })).not.toBeInTheDocument()
  })

  it('writes the range, the columns and the weekly rhythm in the language of the page', async () => {
    const rhythm = vi.fn().mockResolvedValue({ totals: {}, columns: ['weekday', 'hour_of_day', 'visitors'], rows: [{ weekday: 5, hour_of_day: 16, visitors: 42 }] })
    const rolling = { ...summary, sections: ['weekly_rhythm'] as ShareSummary['sections'], date: { mode: 'rolling' as const, days: 7 } }
    await switchLocale('de')
    try {
      renderDashboard(vi.fn().mockResolvedValue(rolling), undefined, rhythm)
      expect(await screen.findByText('Letzte 7 Tage')).toBeVisible()
      expect(await screen.findByRole('row', { name: 'Freitag 16:00 42' })).toBeVisible()
      expect(screen.getByRole('row', { name: 'Wochentag Stunde Besucher' })).toBeVisible()
      cleanup()
      renderDashboard(vi.fn().mockResolvedValue({ ...rolling, date: { mode: 'fixed', from: '2026-10-01', to: '2026-10-07' } }), undefined, rhythm)
      expect(await screen.findByText('1. Okt. 2026 – 7. Okt. 2026')).toBeVisible()
    } finally {
      await switchLocale('en')
    }
  })

  it('names the zone of the project only when the browser has another one', async () => {
    renderDashboard(vi.fn().mockResolvedValue({ ...summary, timezone: 'Asia/Kathmandu' }))
    expect(await screen.findByText(/Asia\/Kathmandu/)).toBeVisible()
    cleanup()
    renderDashboard(vi.fn().mockResolvedValue({ ...summary, timezone: browserZone() }))
    expect(await screen.findByText('123')).toBeVisible()
    expect(screen.queryByText(uiFlows.common.timesIn(browserZone()))).not.toBeInTheDocument()
  })

  it('opens a password-protected share and then renders its data', async () => {
    const loadSummary = vi
      .fn()
      .mockRejectedValueOnce(
        new ShareProblem('share-password-required', 'Enter the dashboard password.'),
      )
      .mockResolvedValue(summary)
    const openShare = vi.fn().mockResolvedValue(undefined)
    renderDashboard(loadSummary, openShare)

    fireEvent.change(await screen.findByLabelText('Password'), {
      target: { value: 'correct horse' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Open dashboard' }))

    await waitFor(() =>
      expect(openShare).toHaveBeenCalledWith('weekly-review', 'correct horse'),
    )
    expect(await screen.findByText('123')).toBeVisible()
  })

  it('gives the traffic chart a legend and tabular text alternative', async () => {
    renderDashboard(
      vi.fn().mockResolvedValue({ ...summary, sections: ['chart'] }),
      undefined,
      vi.fn().mockResolvedValue({
        totals: {},
        columns: ['time', 'visitors', 'pageviews'],
        rows: [{ time: '2026-10-12', visitors: 12, pageviews: 24 }],
      }),
    )

    expect(await screen.findByRole('figure', { name: 'Visitors and pageviews over time' })).toBeVisible()
    expect(screen.getByText('Traffic trend values · Day')).toBeInTheDocument()
    expect(screen.queryByLabelText('Analytics summary')).not.toBeInTheDocument()
  })

  it('writes the days of the traffic chart in the language of the page', async () => {
    const days = vi.fn().mockResolvedValue({ totals: {}, columns: ['time', 'visitors', 'pageviews'], rows: [{ time: '2026-10-12', visitors: 12, pageviews: 24 }] })
    await switchLocale('de')
    try {
      renderDashboard(vi.fn().mockResolvedValue({ ...summary, sections: ['chart'] }), undefined, days)
      expect(await screen.findByRole('row', { name: '12. Okt. 2026 12 24' })).toBeInTheDocument()
      expect(screen.queryByText('2026-10-12')).not.toBeInTheDocument()
    } finally {
      await switchLocale('en')
    }
  })

  const chart = (rows: object[]) => renderDashboard(vi.fn().mockResolvedValue({ ...summary, sections: ['chart'] }), undefined, vi.fn().mockResolvedValue({ totals: {}, columns: ['time', 'visitors', 'pageviews'], rows }))
  it('puts the days in order when the server sorted them by visitors', async () => {
    chart([['2026-10-09', 90], ['2026-10-16', 80], ['2026-10-10', 70], ['2026-10-02', 60]].map(([time, visitors]) => ({ time, visitors, pageviews: visitors })))
    expect(await screen.findByText('Traffic trend values · Day')).toBeInTheDocument()
    expect(screen.getAllByRole('rowheader').map((cell) => cell.textContent)).toEqual(['Oct 2, 2026', 'Oct 9, 2026', 'Oct 10, 2026', 'Oct 16, 2026'])
  })

  const month = (i: number) => new Date(Date.UTC(2025, 9 + i, 1)).toISOString().slice(0, 10)
  const rolling = { mode: 'rolling', days: 7 }
  it.each([
    ['today', rolling, ['2026-10-12', '2026-10-13'], 'Oct 13, 2026 · Today so far'],
    // 20:00 UTC on October 12 is the 13th in Kathmandu.
    ['the hour', rolling, ['2026-10-13T00:00:00', '2026-10-13T01:00:00', '2026-10-13T02:00:00'], 'Oct 13, 2026, 1:00 AM · Today so far'],
    ['the month', rolling, Array.from({ length: 13 }, (_, i) => month(i)), 'Oct 1, 2026 · Period so far'],
    ['the week of a range up to today', { mode: 'fixed', from: '2026-09-28', to: '2026-10-13' }, ['2026-09-28', '2026-10-05', '2026-10-12'], 'Oct 12, 2026 · Period so far'],
    ['no week of a range that is over', { mode: 'fixed', from: '2026-09-28', to: '2026-10-12' }, ['2026-09-28', '2026-10-05', '2026-10-12'], null],
    ['no day of a range that is over', { mode: 'fixed', from: '2026-10-11', to: '2026-10-12' }, ['2026-10-11', '2026-10-12'], null],
    ['nothing when the server does not name the range', undefined, ['2026-10-12', '2026-10-13'], null],
  ])('marks the period that is not over: %s', async (_, date, times, marked) => {
    vi.useFakeTimers({ now: new Date('2026-10-12T20:00:00Z'), toFake: ['Date'] })
    try {
      const rows = times.map((time) => time === '2026-10-13T02:00:00' ? { time, visitors: null, pageviews: null } : { time, visitors: 5, pageviews: 9 })
      renderDashboard(vi.fn().mockResolvedValue({ ...summary, sections: ['chart'], date, timezone: 'Asia/Kathmandu' }), undefined, vi.fn().mockResolvedValue({ totals: {}, columns: ['time', 'visitors', 'pageviews'], rows }))
      await screen.findByRole('figure')
      const headers = screen.getAllByRole('rowheader').map((cell) => cell.textContent)
      expect(headers).toHaveLength(times.length)
      expect(headers.filter((text) => text!.includes('so far'))).toEqual(marked ? [marked] : [])
    } finally {
      vi.useRealTimers()
    }
  })

  it.each([
    ['Hour', 48, (i: number) => new Date(Date.UTC(2026, 9, 11, i)).toISOString().slice(0, 19), 'Oct 12, 2026, 11:00 PM – –'],
    ['Day', 92, (i: number) => new Date(Date.UTC(2026, 6, 1 + i)).toISOString().slice(0, 10), 'Sep 30, 2026 92 184'],
    ['Week', 27, (i: number) => new Date(Date.UTC(2026, 3, 13 + 7 * i)).toISOString().slice(0, 10), 'Oct 12, 2026 27 54'],
    ['Month', 13, (i: number) => new Date(Date.UTC(2025, 9 + i, 1)).toISOString().slice(0, 10), 'Oct 1, 2026 13 26'],
  ])('has every row of the chart in the table: %s', async (interval, count, time, last) => {
    chart(Array.from({ length: count }, (_, i) => ({ time: time(i), visitors: interval === 'Hour' && i > 40 ? null : i + 1, pageviews: interval === 'Hour' && i > 40 ? null : 2 * i + 2 })))
    expect(await screen.findByText(`Traffic trend values · ${interval}`)).toBeInTheDocument()
    const rows = screen.getAllByRole('row')
    expect(rows).toHaveLength(count + 1)
    expect(rows.at(-1)).toHaveAccessibleName(last)
  })

  it('says once from when on activity is kept, when an answer depends on older activity', async () => {
    const meta = { cohort_available_from: '2026-10-03' }
    const section = vi.fn().mockResolvedValue({ totals: {}, columns: ['page', 'visitors'], rows: [], meta })
    renderDashboard(vi.fn().mockResolvedValue({ ...summary, sections: ['pages', 'sources'], data: { ...summary.data, meta } }), undefined, section)
    expect(await screen.findAllByText('No data in this range.')).toHaveLength(2)
    expect(screen.getAllByText(/Oct 3, 2026/)).toHaveLength(1)
    expect(screen.getByText('Some activity from before Oct 3, 2026 is no longer kept. The numbers here depend on it and can be too low or too high.')).toHaveAttribute('role', 'status')
  })

  it('says under a list when names with few visitors are counted under Other', async () => {
    renderDashboard(undefined, undefined, vi.fn().mockResolvedValue({ totals: {}, columns: ['page', 'visitors'], rows: [{ page: '/docs', visitors: 42 }], meta: { names_grouped: true } }))
    expect(await screen.findByText(/^On days without details, names with few visitors/)).toBeVisible()
  })

  it('says why a section has no numbers, and does not call a failure an empty range', async () => {
    const goals = vi.fn().mockResolvedValue({ ...summary, sections: ['goals'] })
    renderDashboard(goals, undefined, vi.fn().mockRejectedValue(new ShareProblem('bad-request', 'A goal was changed.', 400, { availableFrom: '2026-10-03' })))
    expect(await screen.findByText('A goal was changed.')).toBeVisible()
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
    cleanup()
    renderDashboard(goals, undefined, vi.fn().mockRejectedValue(new ShareProblem('query-timeout', 'busy', 503)))
    expect(await screen.findByRole('button', { name: 'Retry' })).toBeVisible()
    expect(screen.queryByText('No data in this range.')).not.toBeInTheDocument()
  })

  it('says that a range without a visit has no data', async () => {
    chart([{ time: '2026-10-12', visitors: 0, pageviews: 0 }])
    expect(await screen.findByText('No data in this range.')).toBeVisible()
  })

  it.each([[8, {}, undefined], [9, {}, 'Top 8 of 9'], [100, { next_cursor: 'MTAw' }, 'Top 8 of more than 100']])('says how many of %i pages it shows', async (count, more, note) => {
    renderDashboard(undefined, undefined, vi.fn().mockResolvedValue({ totals: {}, columns: ['page', 'visitors'], rows: Array.from({ length: count }, (_, i) => ({ page: `/page-${i}`, visitors: count - i })), ...more }))
    expect(await screen.findByText('/page-7')).toBeVisible()
    expect(screen.queryByText('/page-8')).not.toBeInTheDocument()
    if (note) expect(screen.getByText(note)).toBeVisible()
    else expect(screen.queryByText(/^Top/)).not.toBeInTheDocument()
  })

  describe('after too many requests', () => {
    const refused = (seconds?: string) => async () => { throw await refusal(seconds) }
    /** The error that the page gets for the answer of the server. */
    const refusal = (seconds?: string) => createShareApi(vi.fn(async () => Response.json(
      { title: 'Rate limit exceeded', status: 429, detail: 'retry after the indicated delay' },
      { status: 429, headers: { 'Content-Type': 'application/problem+json', ...(seconds ? { 'Retry-After': seconds } : {}) } },
    ))).loadSummary('weekly-review').then(() => null, (error: unknown) => error)
    const wait = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
    beforeEach(() => { vi.useFakeTimers() })
    afterEach(() => { vi.useRealTimers() })

    it.each([['60', 60_000, '1 minute'], ['120', 120_000, '2 minutes'], [undefined, 60_000, '1 minute'], ['0.001', 1_000, '1 minute'], ['2147484', 3_600_000, '60 minutes'], ['1e11', 3_600_000, '60 minutes']])('says so and loads the page again after Retry-After %s', async (header, ms, text) => {
      const { loadSummary } = renderDashboard(vi.fn().mockImplementationOnce(refused(header)).mockImplementationOnce(refused(header)).mockResolvedValue(summary))
      await wait(100)
      expect(screen.getByRole('heading', { name: 'Too many requests' })).toBeVisible()
      expect(screen.getByRole('alert')).toHaveTextContent(`tries again by itself in ${text}.`)
      expect(screen.queryByText('Link unavailable')).not.toBeInTheDocument()
      await wait(ms - 200)
      expect(loadSummary).toHaveBeenCalledTimes(1)
      await wait(150)
      expect(loadSummary).toHaveBeenCalledTimes(2)
      expect(screen.getByRole('heading', { name: 'Too many requests' })).toBeVisible()
      await wait(ms + 100)
      expect(screen.getByText('123')).toBeVisible()
      expect(loadSummary).toHaveBeenCalledTimes(3)
    })

    it('keeps what is there, says it once for all sections and loads only the missing ones', async () => {
      const answers: Record<string, number> = {}
      const loadSection = vi.fn(async (_slug: string, section: string) => {
        answers[section] = (answers[section] ?? 0) + 1
        if (section !== 'pages' && answers[section] === 1) throw await refusal('60')
        return { totals: {}, columns: ['page', 'visitors'], rows: [{ page: `/${section}`, visitors: 42 }] }
      })
      renderDashboard(vi.fn().mockResolvedValue({ ...summary, sections: ['kpis', 'pages', 'sources', 'devices'] }), undefined, loadSection)
      await wait(100)
      expect(screen.getByText('123')).toBeVisible()
      expect(screen.getByText('/pages')).toBeVisible()
      expect(screen.getAllByText(/requested too often/)).toHaveLength(1)
      expect(screen.getByRole('status')).toHaveTextContent('The missing parts load by themselves in 1 minute.')
      expect(screen.queryByText('No data in this range.')).not.toBeInTheDocument()
      await wait(60_100)
      expect(screen.getByText('/sources')).toBeVisible()
      expect(screen.getByText('/devices')).toBeVisible()
      expect(screen.getByRole('status')).toBeEmptyDOMElement()
      expect(answers).toEqual({ pages: 1, sources: 2, devices: 2 })
    })

    const failing = { ...summary, sections: ['pages', 'sources', 'devices'] as ShareSummary['sections'] }
    /** Each section is refused once, and then answers with `status`. */
    const thenFails = (status: number) => {
      const asked = new Set<string>()
      return vi.fn(async (_slug: string, section: string) => {
        if (!asked.has(section)) { asked.add(section); throw await refusal('60') }
        throw new ShareProblem('share-unavailable', 'resource not found', status)
      })
    }

    it('shows that the link has ended when the sections say so after the wait', async () => {
      const { loadSummary } = renderDashboard(vi.fn().mockResolvedValueOnce(failing).mockRejectedValue(new ShareProblem('share-unavailable', 'resource not found', 404)), undefined, thenFails(404))
      await wait(60_200)
      expect(screen.getByRole('heading', { name: 'Link unavailable' })).toBeVisible()
      expect(screen.queryByText('No data in this range.')).not.toBeInTheDocument()
      await wait(200_000)
      expect(loadSummary).toHaveBeenCalledTimes(2)
    })

    it('asks for the password when the sections want it after the wait, and then loads them', async () => {
      const loadSection = thenFails(401)
      const { loadSummary } = renderDashboard(vi.fn().mockResolvedValueOnce(failing).mockRejectedValueOnce(new ShareProblem('share-password-required', '', 401)).mockResolvedValue(failing), undefined, loadSection)
      await wait(60_200)
      expect(loadSummary).toHaveBeenCalledTimes(2)
      fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'x' } })
      loadSection.mockImplementation(async (_slug, section) => ({ totals: {}, columns: ['page', 'visitors'], rows: [{ page: `/${section}`, visitors: 42 }] }) as never)
      fireEvent.click(screen.getByRole('button', { name: 'Open dashboard' }))
      await wait(200)
      for (const section of failing.sections) expect(screen.getByText(`/${section}`)).toBeVisible()
      expect(loadSummary).toHaveBeenCalledTimes(3)
    })

    it.each([[401, 2], [404, 2], [410, 1], [500, 1]])('says that a section could not be loaded after status %i', async (status, summaries) => {
      const loadSection = thenFails(status)
      const { loadSummary } = renderDashboard(vi.fn().mockResolvedValue(failing), undefined, loadSection)
      await wait(60_200)
      expect(screen.getAllByText('This data could not be loaded.')).toHaveLength(3)
      expect(screen.queryByText('No data in this range.')).not.toBeInTheDocument()
      await wait(400_000)
      expect(loadSummary).toHaveBeenCalledTimes(summaries)
      expect(loadSection).toHaveBeenCalledTimes(6)
    })

    it('does not send again what failed for another reason', async () => {
      const { loadSummary } = renderDashboard(vi.fn().mockRejectedValue(new ShareProblem('share-unavailable', 'resource not found', 404)))
      await wait(200_000)
      expect(loadSummary).toHaveBeenCalledTimes(1)
    })

    it('says in words when the password can be tried again', async () => {
      const share = renderDashboard(vi.fn().mockRejectedValue(new ShareProblem('share-password-required', '', 401)), vi.fn(refused('60')))
      await wait(100)
      fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'x' } })
      fireEvent.click(screen.getByRole('button', { name: 'Open dashboard' }))
      await wait(100)
      expect(screen.getByRole('alert')).toHaveTextContent('1 minute')
      expect(screen.queryByText(/indicated delay/)).not.toBeInTheDocument()
      await wait(200_000)
      expect(share.openShare).toHaveBeenCalledTimes(1)
    })
  })

  it('does not call a link unavailable when only the range is too old for its details', async () => {
    renderDashboard(vi.fn().mockRejectedValue(new ShareProblem('bad-request', 'Details for this view are available from Oct 3, 2026.', 400, { availableFrom: '2026-10-03' })))
    expect(await screen.findByText('Details for this view are available from Oct 3, 2026.')).toBeVisible()
    expect(screen.queryByText('Link unavailable')).not.toBeInTheDocument()
  })

  it('shows the same unavailable state for inaccessible links without expiry details', async () => {
    renderDashboard(
      vi.fn().mockRejectedValue(
        new ShareProblem('share-unavailable', 'resource not found'),
      ),
    )

    expect(await screen.findByRole('heading', { name: 'Link unavailable' })).toBeVisible()
    expect(screen.getByRole('alert')).toHaveTextContent(
      'This shared dashboard is unavailable.',
    )
    expect(screen.queryByText(/expired/i)).not.toBeInTheDocument()
  })
})
