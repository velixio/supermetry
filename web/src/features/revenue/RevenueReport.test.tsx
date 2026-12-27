import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { useStats } = vi.hoisted(() => ({ useStats: vi.fn() }))
vi.mock('@/lib/stats', () => ({ useStats }))

import { RevenueReport } from './RevenueReport'

const base = {
  siteId: 7,
  currency: 'USD',
  timezone: 'America/New_York',
  dateRange: { from: '2026-03-07', to: '2026-03-09' },
  filters: [],
  compare: 'previous_period' as const,
  includeImported: true,
}

function response(dimension?: string) {
  const rows = dimension === 'time'
    ? [{ time: '2026-03-07', total_revenue: 40 }, { time: '2026-03-08', total_revenue: 60 }]
    : [{ [dimension ?? 'source']: 'Newsletter', total_revenue: 100, average_revenue: 25 }]
  return {
    rows,
    totals: { total_revenue: 100, average_revenue: 25 },
    meta: { sources_used: ['hot'], cached: false, imported_included: true, ...(dimension === 'time' ? {} : { event_attribution: { basis: 'event', coverage: 'exact', legacy_excluded: false } }) },
    comparison: { date_range: { from: '2026-03-04', to: '2026-03-06' }, rows: [], totals: { total_revenue: 80, average_revenue: 20 }, ...(dimension === 'time' ? {} : { event_attribution: { basis: 'event', coverage: 'exact', legacy_excluded: false } }) },
  }
}

describe('RevenueReport', () => {
  beforeEach(() => {
    useStats.mockImplementation((query: { dimensions?: string[] }) => ({
      data: response(query.dimensions?.[0]), isPending: false, isError: false, refetch: vi.fn(),
    }))
  })
  afterEach(() => { cleanup(); vi.unstubAllGlobals() })

  it('shows direct revenue under the dashboard source and channel labels', () => {
    useStats.mockImplementation(({ dimensions }) => {
      const dimension = dimensions[0]
      const data = response(dimension)
      if (dimension !== 'source' && dimension !== 'channel') return { data }
      return { data: { ...data, rows: [{ [dimension]: dimension === 'source' ? '' : 'Direct', total_revenue: 749, average_revenue: 749 }] } }
    })
    render(<RevenueReport {...base} />)
    for (const label of ['Direct / none', 'Direct']) {
      expect(screen.getByRole('rowheader', { name: label }).closest('tr')).toHaveTextContent('$749.00')
    }
  })

  it('leaves leap day unmatched and keeps March revenue on March 1', () => {
    useStats.mockImplementation(({ dimensions }) => {
      const data = response(dimensions?.[0])
      if (dimensions?.[0] !== 'time') return { data }
      return { data: { ...data, rows: [{ time: '2024-03-01', total_revenue: 3 }], comparison: {
        date_range: { from: '2023-02-28', to: '2023-03-01' },
        rows: [{ time: '2023-03-01', total_revenue: 17 }],
        totals: { total_revenue: 17 },
      } } }
    })
    render(<RevenueReport {...base} compare="previous_year" dateRange={{ from: '2024-02-28', to: '2024-03-01' }} />)
    const table = screen.getByRole('table', { name: 'Revenue over time' })
    expect(table).toHaveTextContent('Feb 28, 2024$0.00$0.00')
    expect(table).toHaveTextContent('Feb 29, 2024$0.00—')
    expect(table).toHaveTextContent('Mar 1, 2024$3.00$17.00')
  })

  it('sends the active filters to the breakdown, customers and CSV', async () => {
    const requests: URL[] = []
    vi.stubGlobal('fetch', async (path: string, init: RequestInit) => {
      const url = new URL(path, 'http://localhost')
      requests.push(url)
      if (new Headers(init.headers).get('Accept') === 'text/csv') return new Response(null, { status: 403 })
      return Response.json(url.pathname.endsWith('/customers') ? { data: [] } : {
        rows: [], orders: 1, visitors: 2, revenue_per_visitor: 5, average_order_value: 10, unique_customers: 1,
      })
    })
    const client = new QueryClient()
    const view = (source: string) => <QueryClientProvider client={client}>
      <RevenueReport {...base} orgId={3} filters={[
        { dimension: 'source', operator: 'is', values: [source] },
        { dimension: 'prop:product', operator: 'contains', values: ['a,b'] },
      ]} />
    </QueryClientProvider>
    const { rerender } = render(view('Newsletter'))
    await screen.findByLabelText('Search customers')
    fireEvent.click(screen.getByRole('button', { name: 'Export CSV' }))
    await waitFor(() => expect(requests).toHaveLength(3))
    expect(requests.map((url) => url.pathname.split('/').pop())).toEqual(['report', 'customers', 'report'])
    for (const url of requests) {
      expect(url.searchParams.getAll('filter')).toEqual(['source:is:Newsletter', 'prop:product:contains:a%2Cb'])
    }
    expect(screen.getByText(/visitor count includes all daily visitors/i)).toBeVisible()
    rerender(view('Search'))
    await waitFor(() => expect(requests).toHaveLength(5))
    for (const url of requests.slice(3)) expect(url.searchParams.get('filter')).toBe('source:is:Search')
  })

  it('runs one bounded trend and three event-attribution breakdown queries', () => {
    render(<RevenueReport {...base} />)
    expect(useStats).toHaveBeenCalledTimes(4)
    expect(useStats).toHaveBeenCalledWith(expect.objectContaining({
      dimensions: ['time'], metrics: ['total_revenue', 'average_revenue'], timezone: 'America/New_York', compare: 'previous_period', limit: 400,
    }))
    for (const dimension of ['source', 'channel', 'utm_campaign']) {
      expect(useStats).toHaveBeenCalledWith(expect.objectContaining({
        dimensions: [dimension], orderBy: [{ column: 'total_revenue', direction: 'desc' }], limit: 10,
      }))
    }
  })

  it('says it under a list whose names are partly counted under Other', () => {
    useStats.mockImplementation((query: { dimensions?: string[] }) => {
      const data = response(query.dimensions?.[0])
      return { data: { ...data, meta: { ...data.meta, names_grouped: query.dimensions?.[0] === 'utm_campaign' } }, isPending: false, isError: false, refetch: vi.fn() }
    })
    render(<RevenueReport {...base} />)
    expect(screen.getAllByText(/counted under “Other”/)).toHaveLength(1)
  })

  it.each([['KWD', 'KWD 1.234'], ['JPY', '¥1']])('uses %s precision for totals', (currency, expected) => {
    const data = response()
    data.totals.total_revenue = 1.234
    useStats.mockReturnValue({ data })
    render(<RevenueReport {...base} currency={currency} />)
    expect(screen.getByText(expected)).toBeVisible()
  })

  it('formats currency, comparisons, trend, and breakdown values', () => {
    render(<RevenueReport {...base} />)
    expect(screen.getByRole('heading', { name: 'Revenue' })).toBeVisible()
    expect(screen.getAllByText('$100.00')).toHaveLength(4)
    expect(screen.getAllByText('+25% vs previous period')).toHaveLength(2)
    expect(screen.getByRole('table', { name: 'Revenue over time' })).toHaveTextContent('Mar 8, 2026$60.00')
    expect(screen.getAllByText('Newsletter')).toHaveLength(3)
    expect(screen.queryByText(/partial: legacy events are excluded/i)).not.toBeInTheDocument()
  })

  it('does not compare today with a whole day, and says when it will', () => {
    vi.useFakeTimers({ now: new Date('2026-03-09T02:00:00Z'), toFake: ['Date'] })
    try {
      render(<RevenueReport {...base} dateRange={{ from: '2026-03-08', to: '2026-03-08' }} />)
      expect(screen.queryByText(/vs previous period/)).not.toBeInTheDocument()
      expect(screen.getAllByText('Compared when the day is over')).toHaveLength(2)
      expect(useStats.mock.calls.every(([query]) => (query.compare ?? 'off') === 'off')).toBe(true)
    } finally {
      vi.useRealTimers()
    }
  })

  it('labels incomplete legacy attribution without reducing the full trend total', () => {
    useStats.mockImplementation((query: { dimensions?: string[] }) => {
      const data = response(query.dimensions?.[0])
      if (query.dimensions?.[0] !== 'time') {
        data.totals.total_revenue = 70
        data.meta.event_attribution = { basis: 'event', coverage: 'available_only', legacy_excluded: true }
      }
      return { data, isPending: false, isError: false, refetch: vi.fn() }
    })
    render(<RevenueReport {...base} />)
    expect(screen.getAllByText('$100.00')).not.toHaveLength(0)
    expect(screen.getAllByText(/partial: legacy events are excluded/i)).toHaveLength(3)
  })

  it('labels headline totals when selected attribution filters make the trend available-only', () => {
    useStats.mockImplementation((query: { dimensions?: string[] }) => {
      const data = response(query.dimensions?.[0])
      if (query.dimensions?.[0] === 'time') data.meta.event_attribution = { basis: 'event', coverage: 'available_only', legacy_excluded: true }
      return { data, isPending: false, isError: false, refetch: vi.fn() }
    })
    render(<RevenueReport {...base} filters={[{ dimension: 'source', operator: 'is', values: ['Newsletter'] }]} />)
    expect(screen.getByText(/partial: legacy events are excluded/i)).toBeVisible()
  })

  it('compares the trend only, not the lists', () => {
    render(<RevenueReport {...base} />)
    const lists = useStats.mock.calls.filter(([query]) => query.dimensions?.[0] !== 'time')
    expect(lists.length).toBeGreaterThan(0)
    expect(lists.every(([query]) => query.compare === undefined)).toBe(true)
  })

  it('renders genuine zero and a retryable error', () => {
    useStats.mockImplementation((query: { dimensions?: string[] }) => query.dimensions?.[0] === 'time'
      ? { data: { ...response('time'), totals: { total_revenue: 0, average_revenue: 0 } }, isPending: false, isError: false, refetch: vi.fn() }
      : { isPending: false, isError: true, error: { detail: 'query failed' }, refetch: vi.fn() })
    render(<RevenueReport {...base} currency="EUR" compare="off" />)
    // The two totals, and the last day, which has no revenue.
    expect(screen.getAllByText('€0.00')).toHaveLength(3)
    expect(screen.getByRole('table', { name: 'Revenue over time' })).toHaveTextContent('Mar 9, 2026€0.00')
    expect(screen.getAllByText('query failed')).toHaveLength(3)
  })
})
