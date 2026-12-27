import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'

import type { StatsQuery } from '../lib/stats'

const { useStats, useTimeseries } = vi.hoisted(() => ({ useStats: vi.fn(), useTimeseries: vi.fn() }))

vi.mock('../lib/stats', () => ({ useStats, useTimeseries }))

import { axisBucketLabel } from '@/lib/bucketLabel'
import { xTickGap } from '@/lib/chart'
import { autoInterval, MainChart } from './MainChart'

beforeAll(() => {
  Element.prototype.scrollIntoView = vi.fn()
  vi.stubGlobal('ResizeObserver', class {
    observe() {}
    unobserve() {}
    disconnect() {}
  })
})

const query: StatsQuery = {
  siteId: 7,
  dateRange: { from: '2026-10-01', to: '2026-10-02' },
  metrics: ['visitors'],
  filters: [],
  timezone: 'UTC',
}

function result(rows: Array<Record<string, number | string>>) {
  return {
    data: {
      columns: ['time', 'visitors'],
      rows,
      totals: { visitors: 12 },
      meta: { sources_used: ['daily'], cached: false },
    },
    isLoading: false,
    isError: false,
  }
}

function mockSeries(series: Array<[string, number]>) {
  const rows = series.map(([time, visitors]) => ({ time, visitors }))
  useTimeseries.mockReturnValue(result(rows))
}

describe('MainChart', () => {
  afterEach(cleanup)

  beforeEach(() => {
    vi.clearAllMocks()
    useTimeseries.mockReturnValue(result([]))
  })

  it('shows failed analytics as an error rather than an empty chart', () => {
    useTimeseries.mockReturnValue({ isError: true, isLoading: false, error: { detail: 'Policy denied this chart' }, refetch: vi.fn() })
    render(<MainChart query={query} metric="visitors" compare="off" />)
    expect(screen.getByText('Policy denied this chart')).toBeVisible()
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
  })

  it('renders a table fallback with the same numbers', async () => {
    mockSeries([
      ['2026-10-01', 5],
      ['2026-10-02', 7],
    ])

    render(
      <MainChart
        query={query}
        metric="visitors"
        compare="off"
        interval="hour"
      />,
    )

    expect(
      await screen.findByRole('table', { name: /visitors over time/i }),
    ).toHaveTextContent('7')
  })

  it('describes the chart range, total, peak, and low beside its data table', () => {
    mockSeries([
      ['2026-10-01', 5],
      ['2026-10-02', 7],
    ])

    render(<MainChart query={query} metric="visitors" compare="off" interval="day" />)

    const summary = screen.getByText(
      'Visitors over time from Oct 1, 2026 to Oct 2, 2026. Total 12. Peak 7 on Oct 2, 2026. Low 5 on Oct 1, 2026.',
    )
    expect(summary).toHaveClass('sr-only')
    const chart = screen.getByRole('img', { name: 'visitors over time' })
    expect(chart).toHaveAttribute('aria-describedby', summary.id)
    expect(screen.getByRole('table', { name: 'visitors over time' })).toBeInTheDocument()
  })

  it('draws an old range by day and says from when hours exist', () => {
    useTimeseries.mockImplementation((_query: unknown, interval: string) => interval === 'hour'
      ? { isError: true, error: { detail: 'refused', available_from: '2026-11-01' }, isLoading: false }
      : result([{ time: '2026-10-01', visitors: 5 }, { time: '2026-10-02', visitors: 7 }]))
    render(<MainChart query={query} metric="visitors" compare="off" interval="hour" />)

    expect(screen.getByRole('table')).toHaveTextContent('7')
    expect(screen.getByRole('combobox', { name: 'Chart interval' })).toHaveTextContent('Day')
    expect(screen.getByText('Shown by day: hourly data starts on Nov 1, 2026')).toBeVisible()
  })

  it.each(['previous_period', 'previous_year'] as const)('leaves out a %s comparison older than the hourly data', (compare) => {
    useTimeseries.mockImplementation((asked: StatsQuery) => {
      if (asked.dateRange.from !== '2026-10-01') return { isError: true, error: { detail: 'refused', available_from: '2026-09-30' }, isLoading: false }
      const answer = result([{ time: '2026-10-01T00:00:00', visitors: 5 }])
      return asked.compare === compare ? { ...answer, data: { ...answer.data, meta: { ...answer.data.meta, comparison_available_from: '2026-09-30' } } } : answer
    })
    render(<MainChart query={query} metric="visitors" compare={compare} interval="hour" />)

    expect(screen.getByRole('table')).toHaveTextContent('5')
    expect(screen.getAllByRole('columnheader')).toHaveLength(2)
    expect(screen.getByText('No comparison: hourly data starts on Sep 30, 2026')).toBeVisible()
  })

  it('says from when on the activity of a filtered cohort counts', () => {
    const answer = result([{ time: '2026-10-01', visitors: 5 }])
    useTimeseries.mockReturnValue({ ...answer, data: { ...answer.data, meta: { ...answer.data.meta, cohort_available_from: '2026-09-30' } } })
    render(<MainChart query={query} metric="visitors" compare="off" interval="day" />)

    expect(screen.getByText('Activity is available from Sep 30, 2026. Earlier activity in this window is not counted.')).toBeVisible()
  })

  it('does not let an extra earlier week replace the first comparison', () => {
    const answer = result([{ time: '2026-10-05', visitors: 5 }, { time: '2026-10-12', visitors: 6 }])
    useTimeseries.mockReturnValue({ ...answer, data: { ...answer.data, comparison: { rows: [
      { time: '2026-10-05', visitors: 41 }, { time: '2026-10-12', visitors: 42 }, { time: '2026-10-05', visitors: 43 },
    ] } } })
    render(<MainChart query={{ ...query, dateRange: { from: '2026-10-08', to: '2026-10-18' } }} now={new Date('2026-11-01T12:00:00Z')} metric="visitors" interval="week" compare="previous_period" />)
    const rows = screen.getAllByRole('row')
    expect(rows[1]).toHaveTextContent('41')
    expect(rows[2]).toHaveTextContent('42')
  })

  it('matches previous-year comparisons by bucket label and leaves leap day blank', () => {
    const dates = ['2024-02-28', '2024-02-29', '2024-03-01', '2024-03-02']
    const answer = result(dates.map((time) => ({ time, visitors: 4 })))
    useTimeseries.mockReturnValue({ ...answer, data: { ...answer.data, comparison: { rows: [
      { time: dates[3], visitors: 12 }, { time: dates[1], visitors: null },
      { time: dates[0], visitors: 0 }, { time: dates[2], visitors: 11 },
    ] } } })
    render(<MainChart query={{ ...query, dateRange: { from: dates[0], to: dates[3] } }} metric="visitors" compare="previous_year" interval="day" />)
    expect(useTimeseries).toHaveBeenCalledWith(expect.objectContaining({ compare: 'previous_year' }), 'day', true)
    expect(screen.getAllByRole('row').slice(1).map((row) => row.lastElementChild?.textContent)).toEqual(['0', '–', '11', '12'])
  })

  it('picks hourly interval for today and daily for 30d', () => {
    expect(autoInterval('2026-10-07', '2026-10-07')).toBe('hour')
    expect(autoInterval('2026-09-08', '2026-10-07')).toBe('day')
  })

  it('uses compact date labels on chart axes', () => {
    expect(axisBucketLabel('2026-10-01', 'day', 'UTC')).toBe('Oct 1')
    expect(axisBucketLabel('2026-10-01T13:00:00', 'hour', 'UTC')).toBe('1 PM')
  })

  it('requests every chronological hourly bucket for today', () => {
    useTimeseries.mockReturnValue(result([
      { time: '2026-10-01T01:00:00+00:00', visitors: 2 },
      { time: '2026-10-01T00:00:00+00:00', visitors: 1 },
    ]))
    render(<MainChart query={{ ...query, dateRange: { from: '2026-10-01', to: '2026-10-01' } }} metric="visitors" compare="off" />)

    expect(useTimeseries).toHaveBeenCalledWith(expect.objectContaining({
      metrics: ['visitors'],
      dateRange: { from: '2026-10-01', to: '2026-10-01' },
    }), 'hour', true)
    const rows = screen.getAllByRole('row')
    expect(rows[1]).toHaveTextContent('Oct 1, 2026')
    expect(rows[1]).toHaveTextContent('12:00 AM')
    expect(rows[1]).toHaveTextContent('1')
    expect(rows[2]).toHaveTextContent('1:00 AM')
    expect(rows[2]).toHaveTextContent('2')
  })

  it('renders offset-free hourly buckets as site-local wall-clock times', () => {
    useTimeseries.mockReturnValue(result([
      { time: '2026-10-01T01:00:00', visitors: 2 },
    ]))

    render(<MainChart query={{ ...query, timezone: 'America/Los_Angeles', dateRange: { from: '2026-10-01', to: '2026-10-01' } }} metric="visitors" compare="off" />)

    const row = screen.getAllByRole('row')[1]
    expect(row).toHaveTextContent('Oct 1, 2026')
    expect(row).toHaveTextContent('1:00 AM')
    expect(row).not.toHaveTextContent('Sep 30')
  })

  it('lets the reader switch to weekly buckets', () => {
    useTimeseries.mockReturnValue(result([]))
    render(<MainChart query={query} metric="visitors" compare="off" />)

    fireEvent.click(screen.getByRole('combobox', { name: 'Chart interval' }))
    fireEvent.click(screen.getByRole('option', { name: 'Week' }))

    expect(useTimeseries).toHaveBeenCalledWith(expect.anything(), 'week', true)
  })

  it('lets the reader switch the default 30-day range to hourly buckets', () => {
    const thirtyDays = {
      ...query,
      dateRange: { from: '2026-09-03', to: '2026-10-02' },
    }
    render(<MainChart query={thirtyDays} metric="visitors" compare="off" />)

    fireEvent.click(screen.getByRole('combobox', { name: 'Chart interval' }))
    const hour = screen.getByRole('option', { name: 'Hour' })
    expect(hour).toBeEnabled()
    fireEvent.click(hour)

    expect(useTimeseries).toHaveBeenCalledWith(expect.anything(), 'hour', true)
  })

  it('keeps hourly buckets disabled beyond 30 days', () => {
    render(
      <MainChart
        query={{ ...query, dateRange: { from: '2026-07-04', to: '2026-10-02' } }}
        metric="visitors"
        compare="off"
      />,
    )

    fireEvent.click(screen.getByRole('combobox', { name: 'Chart interval' }))
    expect(screen.getByRole('option', { name: 'Hour' })).toHaveAttribute('data-disabled')
  })

  it('follows interval prop changes after the chart is mounted', () => {
    const { rerender } = render(<MainChart query={query} metric="visitors" compare="off" interval="day" />)
    expect(screen.getByRole('combobox', { name: 'Chart interval' })).toHaveTextContent('Day')

    rerender(<MainChart query={query} metric="visitors" compare="off" interval="week" />)

    expect(screen.getByRole('combobox', { name: 'Chart interval' })).toHaveTextContent('Week')
    expect(useTimeseries).toHaveBeenCalledWith(expect.anything(), 'week', true)
  })

  it('returns to the automatic hourly interval when the date range changes to today', () => {
    const { rerender } = render(<MainChart query={query} metric="visitors" compare="off" />)

    fireEvent.click(screen.getByRole('combobox', { name: 'Chart interval' }))
    fireEvent.click(screen.getByRole('option', { name: 'Day' }))
    expect(screen.getByRole('combobox', { name: 'Chart interval' })).toHaveTextContent('Day')

    rerender(
      <MainChart
        query={{ ...query, dateRange: { from: '2026-10-02', to: '2026-10-02' } }}
        metric="visitors"
        compare="off"
      />,
    )

    expect(screen.getByRole('combobox', { name: 'Chart interval' })).toHaveTextContent('Hour')
    expect(useTimeseries).toHaveBeenCalledWith(expect.anything(), 'hour', true)
  })

  it.each(['exit_rate', 'time_on_page'] as const)(
    'falls back from the page-only %s URL metric to a supported chart metric',
    (metric) => {
      mockSeries([['2026-10-01', 5]])

      render(
        <MainChart
          query={query}
          metric={metric}
          compare="off"
        />,
      )

      expect(useTimeseries).toHaveBeenCalledWith(expect.objectContaining({
        metrics: ['visitors'],
      }), expect.any(String), true)
      expect(screen.getByRole('region', { name: 'visitors over time' })).toBeVisible()
    },
  )

  it('orders API rows chronologically', async () => {
    mockSeries([
      ['2026-10-02', 7],
      ['2026-10-01', 5],
    ])

    render(
      <MainChart
        query={query}
        metric="visitors"
        compare="off"
        interval="hour"
      />,
    )

    const rows = await screen.findAllByRole('row')
    expect(rows[1]).toHaveTextContent('Oct 1, 2026')
    expect(rows[2]).toHaveTextContent('Oct 2, 2026')
  })

  it.each(['week', 'month'] as const)('groups notes in the final %s for pointer and keyboard access', async (interval) => {
    mockSeries(interval === 'week'
      ? [['2026-10-19', 5], ['2026-10-26', 7]]
      : [['2026-09-01', 5], ['2026-10-01', 7]])
    const edit = vi.fn()
    const remove = vi.fn()
    const annotations = ['2026-10-27', '2026-10-30'].map((day, id) => ({
      day, id, site_id: 7, text: 'Note ' + id, created_at: day + 'T12:00:00Z',
    }))
    render(<MainChart
      query={{ ...query, dateRange: { from: '2026-09-01', to: '2026-10-31' } }}
      now={new Date('2026-11-01T12:00:00Z')}
      metric="visitors"
      interval={interval}
      compare="off"
      annotations={annotations}
      canEditAnnotations
      onEditAnnotation={edit}
      onDeleteAnnotation={remove}
    />)
    const marker = screen.getByRole('button', { name: /2 annotations on Oct 27, 2026.*Oct 30, 2026/ })
    expect(marker).toHaveStyle({ left: '100%' })
    fireEvent.click(marker)
    expect(screen.getByText('Note 0')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Edit Note 0' }))
    expect(edit).toHaveBeenCalledWith(annotations[0])
    const action = screen.getByRole('button', { name: 'Delete Note 1' })
    action.focus()
    expect(action).toHaveFocus()
    fireEvent.click(action)
    expect(remove).toHaveBeenCalledWith(annotations[1])
    fireEvent.keyDown(action, { key: 'Escape' })
    expect(marker).toHaveFocus()
    expect(marker).toHaveAttribute('aria-expanded', 'false')
  })

  it('keeps notes of a month that begins before the range, and of days still to come', () => {
    mockSeries([['2026-09-15', 5], ['2026-10-01', 7]])
    render(<MainChart
      query={{ ...query, dateRange: { from: '2026-09-15', to: '2026-10-31' } }}
      now={new Date('2026-10-10T12:00:00Z')}
      metric="visitors"
      interval="month"
      compare="off"
      annotations={['2026-09-20', '2026-10-25'].map((day, id) => ({ day, id, site_id: 7, text: 'Note ' + id, created_at: day + 'T12:00:00Z' }))}
    />)
    expect(screen.getByRole('button', { name: /Sep 20, 2026/ })).toHaveStyle({ left: '0%' })
    expect(screen.getByRole('button', { name: /Oct 25, 2026/ })).toHaveStyle({ left: '100%' })
  })

  it('shows annotated days as flags with their texts and editor actions', async () => {
    mockSeries([
      ['2026-10-01', 5],
      ['2026-10-02', 7],
    ])
    const onEditAnnotation = vi.fn()
    const onDeleteAnnotation = vi.fn()

    render(
      <MainChart
        query={query}
        metric="visitors"
        compare="off"
        annotations={[
          { id: 3, site_id: 7, day: '2026-10-02', text: 'Campaign launched', created_at: '2026-10-02T12:00:00Z' },
          { id: 4, site_id: 7, day: '2026-10-02', text: 'Pricing changed', created_at: '2026-10-02T13:00:00Z' },
        ]}
        canEditAnnotations
        onEditAnnotation={onEditAnnotation}
        onDeleteAnnotation={onDeleteAnnotation}
      />,
    )

    const marker = screen.getByRole('button', { name: '2 annotations on Oct 2, 2026' })
    fireEvent.focus(marker)

    expect(await screen.findByText('Campaign launched')).toBeVisible()
    expect(screen.getByText('Pricing changed')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Edit Campaign launched' }))
    fireEvent.click(screen.getByRole('button', { name: 'Delete Pricing changed' }))
    expect(onEditAnnotation).toHaveBeenCalledWith(expect.objectContaining({ id: 3 }))
    expect(onDeleteAnnotation).toHaveBeenCalledWith(expect.objectContaining({ id: 4 }))
  })
})

describe('xTickGap', () => {
  it('widens the minimum label gap as the chart narrows', () => {
    expect(xTickGap(0)).toBe(32)
    expect(xTickGap(350)).toBe(72)
    expect(xTickGap(600)).toBe(48)
    expect(xTickGap(1000)).toBe(32)
  })
})

describe('MainChart future buckets and controlled granularity', () => {
  afterEach(cleanup)

  it('leaves buckets after now empty instead of plotting 0', () => {
    useTimeseries.mockReturnValue({
      isError: false, isLoading: false,
      data: { rows: [{ time: '2026-10-01T10:00:00', visitors: 4 }, { time: '2026-10-01T11:00:00', visitors: 0 }, { time: '2026-10-01T12:00:00', visitors: null }], totals: { visitors: 4 } },
    })
    render(<MainChart query={query} metric="visitors" compare="off" />)
    const cells = screen.getAllByRole('cell')
    expect(cells.map((cell) => cell.textContent)).toEqual(['4', '0', '–'])
  })

  it('reports a picked granularity to the page and draws the requested one', () => {
    const onIntervalChange = vi.fn()
    render(<MainChart query={{ ...query, dateRange: { from: '2026-10-01', to: '2026-10-20' } }} metric="visitors" compare="off" interval="week" onIntervalChange={onIntervalChange} />)
    expect(screen.getByRole('combobox', { name: 'Chart interval' })).toHaveTextContent('Week')
    fireEvent.click(screen.getByRole('combobox', { name: 'Chart interval' }))
    fireEvent.click(screen.getByRole('option', { name: 'Hour' }))
    expect(onIntervalChange).toHaveBeenCalledWith('hour')
  })

  it('shows header actions next to the granularity select', () => {
    mockSeries([['2026-10-01', 5]])
    render(<MainChart query={query} metric="visitors" compare="off" headerActions={<button type="button">Add annotation</button>} />)
    expect(screen.getByRole('button', { name: 'Add annotation' })).toBeVisible()
  })
})

describe('MainChart ends at the current bucket', () => {
  afterEach(cleanup)

  it('drops buckets after now, keeps past zero hours and trims the comparison to match', () => {
    useTimeseries.mockReturnValue({
      isError: false, isLoading: false,
      data: {
        rows: [
          { time: '2026-10-26T12:00:00', visitors: 0 },
          { time: '2026-10-26T13:00:00', visitors: 5 },
          { time: '2026-10-26T14:00:00', visitors: null },
          { time: '2026-10-26T15:00:00', visitors: null },
        ],
        comparison: { rows: [
          { time: '2026-10-26T12:00:00', visitors: 1 },
          { time: '2026-10-26T13:00:00', visitors: 2 },
          { time: '2026-10-26T14:00:00', visitors: 3 },
          { time: '2026-10-26T15:00:00', visitors: 4 },
        ] },
        totals: { visitors: 5 },
      },
    })
    render(
      <MainChart
        query={{ ...query, timezone: 'Asia/Kolkata', dateRange: { from: '2026-10-26', to: '2026-10-26' } }}
        metric="visitors"
        compare="previous_period"
        now={new Date('2026-10-26T08:10:00Z')}
      />,
    )
    const rows = screen.getAllByRole('row').slice(1)
    expect(rows).toHaveLength(2)
    expect(rows.map((row) => [...row.querySelectorAll('td')].map((cell) => cell.textContent))).toEqual([['0', '1'], ['5', '2']])
    expect(screen.getByRole('region', { name: 'visitors over time' })).toHaveAttribute('data-last-bucket', '2026-10-26T13:00:00')
  })

  describe('no-data range and partial period', () => {
    const wide: StatsQuery = { ...query, dateRange: { from: '2026-11-01', to: '2026-11-08' } }
    const days = [0, 0, 0, 0, 4, 6, 5, 2].map((visitors, index) => ({ time: `2026-11-0${index + 1}`, visitors }))

    it('labels the range before the first event and the unfinished current day', () => {
      useTimeseries.mockReturnValue(result(days))
      render(<MainChart query={wide} metric="visitors" compare="off" interval="day" now={new Date('2026-11-08T10:00:00Z')} />)
      expect(screen.getByTestId('tracking-started')).toHaveTextContent('Tracking started Nov 5, 2026')
      expect(screen.getByTestId('partial-note')).toHaveTextContent('Today so far')
    })

    it('shows no notes for a finished range with data from the start', () => {
      useTimeseries.mockReturnValue(result([3, 4, 5, 6].map((visitors, index) => ({ time: `2026-11-0${index + 1}`, visitors }))))
      render(<MainChart query={{ ...wide, dateRange: { from: '2026-11-01', to: '2026-11-04' } }} metric="visitors" compare="off" interval="day" now={new Date('2026-11-20T10:00:00Z')} />)
      expect(screen.queryByTestId('tracking-started')).not.toBeInTheDocument()
      expect(screen.queryByTestId('partial-note')).not.toBeInTheDocument()
    })

    it('names the plotted metric', () => {
      useTimeseries.mockReturnValue(result(days))
      render(<MainChart query={wide} metric="visitors" compare="off" interval="day" now={new Date('2026-11-08T10:00:00Z')} />)
      expect(screen.getByRole('list', { name: 'Chart notes' })).toHaveTextContent('Visitors')
    })
  })
})
