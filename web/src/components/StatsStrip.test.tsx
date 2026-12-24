import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { StatsQuery } from '../lib/stats'

const { useStats } = vi.hoisted(() => ({ useStats: vi.fn() }))

vi.mock('../lib/stats', () => ({ useStats }))

import { StatsStrip } from './StatsStrip'

const query: StatsQuery = {
  siteId: 7,
  dateRange: { from: '2026-10-01', to: '2026-10-07' },
  metrics: ['visitors'],
  filters: [],
  timezone: 'UTC',
}

function result(totals: Record<string, number>, importedIncluded = false) {
  return {
    data: {
      columns: Object.keys(totals),
      rows: [],
      totals,
      meta: { sources_used: ['daily'], cached: false, imported_included: importedIncluded },
    },
    isLoading: false,
    isError: false,
  }
}

function mockQuery(
  current: Record<string, number>,
  comparison: Record<string, number>,
) {
  let range: string | undefined
  // The first request is for the figures themselves; the comparison has other dates.
  useStats.mockImplementation((request: StatsQuery) => {
    range ??= JSON.stringify(request.dateRange)
    return result(JSON.stringify(request.dateRange) === range ? current : comparison)
  })
}

describe('StatsStrip', () => {
  afterEach(cleanup)

  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('shows a query error instead of zero totals', () => {
    useStats.mockReturnValue({ isError: true, isLoading: false, error: { detail: 'Policy denied this query' }, refetch: vi.fn() })
    render(<StatsStrip query={query} compare="off" onSelectMetric={vi.fn()} />)
    expect(screen.getByText('Policy denied this query')).toBeVisible()
    expect(screen.queryByRole('button', { name: /^Visitors/ })).not.toBeInTheDocument()
  })

  describe('a range that ends today', () => {
    // Still December 23 in New York, 22:00.
    beforeEach(() => void vi.useFakeTimers({ now: new Date('2026-12-24T03:00:00Z'), toFake: ['Date'] }))
    afterEach(() => void vi.useRealTimers())

    const newYork = { ...query, timezone: 'America/New_York' }
    const today = { ...newYork, dateRange: { from: '2026-12-23', to: '2026-12-23' } }
    const week = { ...newYork, dateRange: { from: '2026-12-17', to: '2026-12-23' } }
    const withComparison = (totals: Record<string, number>, previous: Record<string, number>) => {
      const answer = result(totals)
      return { ...answer, data: { ...answer.data, comparison: { date_range: today.dateRange, rows: [], totals: previous, until: '2026-12-22T22:00:00-05:00' } } }
    }
    /** The figures at once, and what the request with the comparison has so far. */
    const serve = (figures: object, comparison: object) => useStats.mockImplementation((request: StatsQuery) => request.compareUntilNow ? comparison : figures)
    const loading = { data: undefined, isLoading: true, isError: false }
    const reference = () => screen.getByTestId('kpi-reference').textContent?.replace(/\s/g, ' ')

    it('compares today with yesterday until the same hour, and asks for the figures by themselves', () => {
      serve(result({ visitors: 65 }), withComparison({ visitors: 66 }, { visitors: 50 }))
      render(<StatsStrip query={today} compare="off" variant="tabs" onSelectMetric={vi.fn()} />)
      expect(screen.getByRole('button', { name: /^Visitors 65 \+30%, up 30% vs yesterday until 10:00.PM$/ })).toBeVisible()
      expect(reference()).toBe('Changes vs yesterday until 10:00 PM')
      expect(new Set(useStats.mock.calls.map(([request]) => JSON.stringify(request))).size).toBe(2)
      expect((useStats.mock.calls[0]![0] as StatsQuery).compare).toBeUndefined()
      expect(useStats).toHaveBeenCalledWith(expect.objectContaining({ dateRange: today.dateRange, compare: 'previous_period', compareUntilNow: true }))
    })

    it('names the hour for longer ranges and for the previous year', () => {
      useStats.mockReturnValue(withComparison({ visitors: 65 }, { visitors: 50 }))
      const view = render(<StatsStrip query={week} compare="previous_period" variant="tabs" onSelectMetric={vi.fn()} />)
      expect(reference()).toBe('Changes vs previous 7 days until 10:00 PM')
      view.rerender(<StatsStrip query={week} compare="previous_year" variant="tabs" onSelectMetric={vi.fn()} />)
      expect(reference()).toBe('Changes vs same dates last year until 10:00 PM')
      expect(useStats).toHaveBeenCalledWith(expect.objectContaining({ compare: 'previous_year', compareUntilNow: true }))
    })

    it.each([['today', today], ['the last 7 days', week]])('shows the figures of %s while the comparison loads, and claims nothing about it', (_, range) => {
      serve(result({ visitors: 65 }), loading)
      render(<StatsStrip query={range} compare="off" variant="tabs" onSelectMetric={vi.fn()} />)
      expect(screen.getByRole('button', { name: 'Visitors 65' })).toBeVisible()
      expect(reference()).toBe('')
      expect(screen.queryByText('Compared when the day is over')).toBeNull()
    })

    it.each([['today', today], ['the last 7 days', week]])('keeps the figures of %s when the comparison fails, and says so', (_, range) => {
      serve(result({ visitors: 65 }), { data: undefined, isLoading: false, isError: true, error: { detail: 'query timed out' }, refetch: vi.fn() })
      render(<StatsStrip query={range} compare="off" variant="tabs" onSelectMetric={vi.fn()} />)
      expect(screen.getByRole('button', { name: 'Visitors 65 \u2014, The comparison could not be loaded' })).toBeVisible()
      expect(reference()).toBe('The comparison could not be loaded')
      expect(screen.queryByRole('alert')).toBeNull()
      expect(screen.queryByText('query timed out')).toBeNull()
    })

    it('says nothing about the comparison while everything loads', () => {
      useStats.mockReturnValue(loading)
      render(<StatsStrip query={today} compare="off" variant="tabs" onSelectMetric={vi.fn()} />)
      expect(reference()).toBe('')
    })

    it('does not compare today with a whole day when the hours are gone, and says why', () => {
      useStats.mockReturnValue(result({ visitors: 65 }))
      render(<StatsStrip query={today} compare="previous_year" variant="tabs" onSelectMetric={vi.fn()} />)
      expect(screen.getByRole('button', { name: /^Visitors/ })).toHaveAccessibleName('Visitors 65 \u2014, Compared when the day is over')
      expect(reference()).toBe('Compared when the day is over')
      expect(useStats.mock.calls.every(([request]) => request.dateRange.from === '2026-12-23')).toBe(true)
    })

    it('compares a longer range with whole days when the hours are gone', () => {
      mockQuery({ visitors: 65 }, { visitors: 130 })
      render(<StatsStrip query={week} compare="previous_year" variant="tabs" onSelectMetric={vi.fn()} />)
      expect(screen.getByText('\u221250%')).toBeVisible()
      expect(reference()).toBe('Changes vs same dates last year')
      const request = (useStats.mock.calls as Array<[StatsQuery]>).map(([asked]) => asked).find((asked) => asked.dateRange.from === '2025-12-17')!
      expect(request.dateRange).toEqual({ from: '2025-12-17', to: '2025-12-23' })
      expect(request.compare).toBeUndefined()
    })

    it('leaves a day that is over as it was', () => {
      mockQuery({ visitors: 65 }, { visitors: 130 })
      render(<StatsStrip query={{ ...today, dateRange: { from: '2026-12-22', to: '2026-12-22' } }} compare="off" variant="tabs" onSelectMetric={vi.fn()} />)
      expect(screen.getByText('\u221250%')).toBeVisible()
      expect(reference()).toBe('Changes vs previous 1 day')
      expect(useStats.mock.calls.every(([request]) => !request.compareUntilNow)).toBe(true)
    })
  })

  it('shows signed deltas with arrows and good/bad color', async () => {
    mockQuery(
      { visitors: 110, bounce_rate: 40 },
      { visitors: 100, bounce_rate: 50 },
    )

    render(<StatsStrip query={query} compare="previous_period" onSelectMetric={vi.fn()} />)

    const up = await screen.findByText('+10%')
    expect(up).toHaveAttribute('data-trend', 'good')
    expect(up.querySelector('svg')).not.toBeNull()
    // A falling bounce rate is good news.
    const down = screen.getByText('\u221220%')
    expect(down).toHaveAttribute('data-trend', 'good')
    expect(useStats).toHaveBeenCalledWith(expect.objectContaining({
        dateRange: { from: '2026-09-24', to: '2026-09-30' },
      }),
    )
  })

  it('computes the delta against the previous period even with comparison off', () => {
    mockQuery({ visitors: 90 }, { visitors: 100 })
    render(<StatsStrip query={query} compare="off" selected="visitors" onSelectMetric={vi.fn()} />)

    expect(screen.getByText('\u221210%')).toHaveAttribute('data-trend', 'bad')
    expect(useStats).toHaveBeenCalledWith(expect.objectContaining({ dateRange: { from: '2026-09-24', to: '2026-09-30' } }))
    expect(screen.getByText('\u221210%')).toHaveAttribute('title', 'vs previous 7 days')
  })

  it('compares with the same dates last year when that comparison is chosen', () => {
    mockQuery({ visitors: 120 }, { visitors: 100 })
    render(<StatsStrip query={query} compare="previous_year" onSelectMetric={vi.fn()} />)

    expect(useStats).toHaveBeenCalledWith(expect.objectContaining({ dateRange: { from: '2025-10-01', to: '2025-10-07' } }))
    expect(screen.getByRole('button', { name: /visitors/i })).toHaveAccessibleName('Visitors 120 +20%, up 20% vs same dates last year')
  })

  it('says the direction and size of the change in the card name', () => {
    mockQuery({ visitors: 110, bounce_rate: 60, visits: 5 }, { visitors: 100, bounce_rate: 50, visits: 5 })
    render(<StatsStrip query={query} compare="off" onSelectMetric={vi.fn()} />)

    expect(screen.getByRole('button', { name: /^Visitors/ })).toHaveAccessibleName('Visitors 110 +10%, up 10% vs previous 7 days')
    expect(screen.getByRole('button', { name: /^Bounce rate/ })).toHaveAccessibleName('Bounce rate 60% +20%, up 20% vs previous 7 days')
    expect(screen.getByRole('button', { name: /^Visits/ })).toHaveAccessibleName('Visits 5 0%, unchanged vs previous 7 days')
  })

  it('shows no change when the previous period had no data', () => {
    mockQuery({ visitors: 10 }, { visitors: 0 })
    render(<StatsStrip query={query} compare="off" onSelectMetric={vi.fn()} />)
    expect(screen.getByRole('button', { name: /^Visitors/ })).toHaveAccessibleName('Visitors 10 —, no previous data to compare')
  })

  it('marks the card the chart shows as pressed', () => {
    mockQuery({ visitors: 110, pageviews: 240 }, {})
    render(<StatsStrip query={query} compare="off" selected="pageviews" onSelectMetric={vi.fn()} />)

    expect(screen.getByRole('button', { name: /^Pageviews/ })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: /^Visitors/ })).toHaveAttribute('aria-pressed', 'false')
  })

  it('selects the clicked metric', () => {
    const onSelectMetric = vi.fn()
    mockQuery({ visitors: 110 }, { visitors: 100 })

    render(
      <StatsStrip
        query={query}
        compare="previous_period"
        onSelectMetric={onSelectMetric}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: /visitors/i }))
    expect(onSelectMetric).toHaveBeenCalledWith('visitors')
  })

  it('keeps views per visit and engagement time behind More metrics', () => {
    useStats.mockReturnValue(result({ views_per_visit: 2, engagement_time: 0 }))
    render(<StatsStrip query={query} compare="off" selected="visitors" onSelectMetric={vi.fn()} />)

    expect(screen.getAllByRole('button', { name: /^(Visitors|Visits|Pageviews|Bounce rate|Visit duration)/ })).toHaveLength(5)
    expect(screen.queryByRole('button', { name: /engagement time/i })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /views per visit/i })).not.toBeInTheDocument()

    const more = screen.getByRole('button', { name: 'More metrics' })
    expect(more).toHaveAttribute('aria-expanded', 'false')
    fireEvent.click(more)
    expect(screen.getByRole('button', { name: 'Fewer metrics' })).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByRole('button', { name: /views per visit/i })).toBeVisible()
  })

  it('shows an em dash for empty or zero engagement time', () => {
    mockQuery({ engagement_time: 0 }, {})
    render(<StatsStrip query={query} compare="off" selected="engagement_time" onSelectMetric={vi.fn()} />)

    const engagement = screen.getByRole('button', { name: /engagement time/i })
    expect(engagement).toHaveTextContent('\u2014')
    expect(engagement).not.toHaveTextContent('0s')
  })

  it('opens More metrics when a hidden metric is the selected one', () => {
    mockQuery({ engagement_time: 12 }, {})
    render(<StatsStrip query={query} compare="off" selected="engagement_time" onSelectMetric={vi.fn()} />)
    expect(screen.getByRole('button', { name: /^Engagement time/ })).toHaveAttribute('aria-pressed', 'true')
  })

  it('marks summaries that include imported data', () => {
    useStats
      .mockReturnValueOnce(result({ visitors: 110 }, true))
      .mockReturnValueOnce(result({ visitors: 100 }))

    render(<StatsStrip query={query} compare="off" onSelectMetric={vi.fn()} />)

    expect(screen.getByText('Includes imported data')).toBeVisible()
  })

  it('shows no imported-data chip when no imported data overlaps the range', () => {
    mockQuery({ visitors: 110 }, { visitors: 100 })
    render(<StatsStrip query={query} compare="off" onSelectMetric={vi.fn()} />)
    expect(screen.queryByText('Includes imported data')).not.toBeInTheDocument()
  })

  it('lists only the requested tiles for a widget, all visible', () => {
    mockQuery({ visitors: 1, views_per_visit: 3 }, {})
    render(<StatsStrip query={query} compare="off" metrics={['visitors', 'views_per_visit']} />)
    expect(screen.getByText('Views per visit')).toBeVisible()
    expect(screen.queryByRole('button', { name: 'More metrics' })).not.toBeInTheDocument()
  })
})
