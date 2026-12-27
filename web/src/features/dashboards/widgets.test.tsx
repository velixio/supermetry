import '@testing-library/jest-dom/vitest'

import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import type { StatsQuery } from '@/lib/stats'
import { WidgetBody, type WidgetContext } from './widgets'

const { useStats, useTimeseries, useRetentionReport } = vi.hoisted(() => ({
  useStats: vi.fn(), useTimeseries: vi.fn(), useRetentionReport: vi.fn(),
}))
vi.mock('@/features/retention/api', () => ({ useRetentionReport }))
vi.mock('@/lib/stats', () => ({ useStats, useTimeseries }))
vi.mock('@/features/goals/api', () => ({ useGoals: () => ({}) }))
vi.mock('@/features/funnels/api', () => ({
  useFunnels: () => ({ data: [{ id: 1, steps: [{ value: '/' }, { value: '/buy' }] }] }),
  useFunnelResult: () => ({ data: { count_by: 'sessions', steps: [{ step: 1, count: 12 }, { step: 2, count: 6 }] } }),
}))

afterEach(cleanup)

const props: WidgetContext = {
  widget: { id: 'a', kind: 'funnel', x: 0, y: 0, w: 12, h: 3, config: { funnel_id: 1 } },
  query: { siteId: 3, dateRange: { from: '2026-01-01', to: '2026-01-02' }, metrics: ['visitors'], filters: [] },
  compare: 'off', anonymous: false, onFilter: vi.fn(), onShorten: vi.fn(),
}

it('warns about unfiltered funnel results only when filters are active', () => {
  const notice = 'Filters do not apply to this funnel.'
  const view = render(<WidgetBody {...props} />)
  expect(screen.queryByText(notice)).toBeNull()
  view.rerender(<WidgetBody {...props} query={{ ...props.query, filters: [{ dimension: 'country', operator: 'is', values: ['DE'] }] }} />)
  expect(screen.getByText(notice)).toBeVisible()
  expect(screen.getAllByText('/buy').length).toBeGreaterThan(0)
})

it.each([
  { metrics: ['events'], values: ['Events', '42'] },
  { metrics: ['total_revenue'], values: ['Total revenue', '$12.34'] },
  { metrics: ['pageviews', 'events', 'conversion_rate', 'scroll_depth'], values: ['Pageviews', 'Events', 'Conversion rate', '25%', 'Scroll depth'] },
] satisfies { metrics: StatsQuery['metrics']; values: string[] }[])('shows the saved KPI selection $metrics', ({ metrics, values }) => {
  useStats.mockClear().mockReturnValue({ data: { meta: {}, totals: { events: 42, total_revenue: 12.34, conversion_rate: 25 } } })
  render(<WidgetBody {...props} revenueCurrency="USD" widget={{ ...props.widget, kind: 'kpi_strip', config: { metrics } }} />)
  expect(useStats).toHaveBeenCalled()
  for (const [request] of useStats.mock.calls) expect(request.metrics).toEqual(metrics)
  for (const text of values) expect(screen.getByText(text)).toBeVisible()
  expect(screen.queryByText('Visitors')).toBeNull()
})

it('explains page-only metrics in saved strips without querying them or substituting defaults', () => {
  useStats.mockClear().mockReturnValue({ data: { meta: {}, totals: { events: 42 } } })
  const strip = (metrics: StatsQuery['metrics']) => <WidgetBody {...props} widget={{ ...props.widget, kind: 'kpi_strip', config: { metrics } }} />
  const view = render(strip(['exit_rate']))
  expect(screen.getByText('KPI strips cannot show exit rate or time on page.')).toBeVisible()
  expect(useStats).not.toHaveBeenCalled()
  view.rerender(strip(['events', 'time_on_page']))
  expect(screen.getByText('KPI strips cannot show exit rate or time on page.')).toBeVisible()
  expect(screen.getByText('42')).toBeVisible()
  expect(useStats).toHaveBeenCalledWith(expect.objectContaining({ metrics: ['events'] }))
})

it('keeps traffic figures when revenue cannot be shown', () => {
  useStats.mockClear().mockReturnValue({ data: { meta: {}, totals: { visitors: 42, total_revenue: 12.34 } } })
  const strip = (currency?: string) => <WidgetBody {...props} revenueCurrency={currency} widget={{ ...props.widget, kind: 'kpi_strip', config: { metrics: ['visitors', 'total_revenue'] } }} />
  const view = render(strip())
  expect(screen.getByText('42')).toBeVisible()
  expect(screen.getByText(/Set a revenue currency in project settings first/)).toBeVisible()
  for (const [request] of useStats.mock.calls) expect(request.metrics).toEqual(['visitors'])
  view.rerender(strip('USD'))
  expect(screen.getByText('$12.34')).toBeVisible()
  const today = new Date().toISOString().slice(0, 10)
  useStats.mockClear()
  view.rerender(<WidgetBody {...props} revenueCurrency="USD" query={{ ...props.query, dateRange: { from: '2026-01-01', to: today } }} widget={{ ...props.widget, kind: 'kpi_strip', config: { metrics: ['visitors', 'total_revenue'] } }} />)
  for (const [request] of useStats.mock.calls) if (request.compareUntilNow) expect(request.metrics).toEqual(['visitors'])
})

it.each(['exit_rate', 'time_on_page'] as const)('explains a saved %s instead of showing visitors', (metric) => {
  render(<WidgetBody {...props} widget={{ ...props.widget, kind: 'time_series', config: { metric } }} />)
  expect(screen.getByText(/Time series cannot show exit rate or time on page/)).toBeVisible()
  expect(screen.queryByRole('img')).toBeNull()
})

it('uses the saved limit and shows both metrics in a country breakdown', () => {
  useStats.mockReturnValue({ data: { rows: [{ country: 'DE', visitors: 7, pageviews: 19 }] } })
  render(<WidgetBody {...props} widget={{ ...props.widget, kind: 'breakdown', config: { dimension: 'country', metrics: ['visitors', 'pageviews'], limit: 3 } }} />)
  expect(useStats).toHaveBeenCalledWith(expect.objectContaining({ limit: 3, metrics: ['visitors', 'pageviews'] }))
  expect(screen.getByRole('columnheader', { name: 'Pageviews' })).toBeVisible()
  expect(screen.getByRole('cell', { name: '7' })).toBeVisible()
  expect(screen.getByRole('cell', { name: '19' })).toBeVisible()
})

it('requests pageviews for exit rates without showing an extra column', () => {
  useStats.mockReturnValue({ data: { rows: [{ page: '/', visitors: 1, pageviews: 2, exit_rate: 50 }] } })
  render(<WidgetBody {...props} widget={{ ...props.widget, kind: 'breakdown', config: { dimension: 'page', metrics: ['visitors', 'exit_rate'] } }} />)
  expect(useStats).toHaveBeenCalledWith(expect.objectContaining({ metrics: ['visitors', 'exit_rate', 'pageviews'] }))
  expect(screen.getByRole('cell', { name: '50%' })).toBeVisible()
  expect(screen.queryByRole('columnheader', { name: 'Pageviews' })).toBeNull()
})

it('formats exit rate when it is the only selected metric', () => {
  useStats.mockReturnValue({ data: { rows: [{ page: '/', pageviews: 2, exit_rate: 50 }] } })
  render(<WidgetBody {...props} widget={{ ...props.widget, kind: 'breakdown', config: { dimension: 'page', metrics: ['exit_rate'] } }} />)
  expect(screen.getByText('50%')).toBeVisible()
})

it('blocks retention queries until the cohort filter is removed', () => {
  useRetentionReport.mockReturnValue({ isPending: true })
  const widget = { ...props.widget, kind: 'retention' as const }
  const view = render(<WidgetBody {...props} widget={widget} query={{ ...props.query, filters: [{ dimension: 'cohort', operator: 'is', values: ['2'] }] }} />)
  expect(useRetentionReport).not.toHaveBeenCalled()
  expect(screen.getByRole('status')).toHaveTextContent('This report cannot filter by cohort.')
  view.rerender(<WidgetBody {...props} widget={widget} />)
  expect(useRetentionReport).toHaveBeenCalled()
})

it('keeps currency precision in the chart table and both breakdown layouts', () => {
  const row = { time: '2026-01-01', country: 'DE', total_revenue: 1.234, average_revenue: 1.234 }
  useTimeseries.mockReturnValue({ data: { rows: [row], totals: row, meta: {} } })
  useStats.mockReturnValue({ data: { rows: [row] } })
  const view = render(<WidgetBody {...props} revenueCurrency="KWD" widget={{ ...props.widget, kind: 'time_series', config: { metric: 'total_revenue' } }} />)
  expect(screen.getByRole('cell', { name: 'KWD\u00a01.234' })).toBeInTheDocument()
  const breakdown = (metrics: StatsQuery['metrics']) => <WidgetBody {...props} revenueCurrency="KWD" widget={{ ...props.widget, kind: 'breakdown', config: { dimension: 'country', metrics } }} />
  view.rerender(breakdown(['visitors', 'average_revenue']))
  expect(screen.getByRole('cell', { name: 'KWD\u00a01.234' })).toBeVisible()
  view.rerender(breakdown(['total_revenue']))
  expect(screen.getByText('KWD 1.234')).toBeVisible()
})
