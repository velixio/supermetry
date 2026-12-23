import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the Revenue report. Read them when rendering, never at module scope.
export const pagesReportRevenue = {
  title: 'Revenue',
  description: fmt('All amounts use the project’s permanent {currency} currency.', (currency: string) => ({ currency })),
  loading: 'Loading revenue report…',
  partial: 'Partial: legacy events are excluded.',
  visitsFrom: fmt('Visits are available from {date}. Orders that came from an earlier visit may be credited to a later visit or to direct.', (date: string) => ({ date })),
  comparison: {
    noChange: 'No change vs previous period',
    isNew: 'New vs previous period',
    vsPreviousYear: fmt('{change}% vs previous year', (change: string) => ({ change })),
    vsPreviousPeriod: fmt('{change}% vs previous period', (change: string) => ({ change })),
  },
  metrics: {
    total: 'Total revenue',
    average: 'Average revenue',
  },
  trend: {
    title: 'Revenue over time',
    hourlyBuckets: 'Revenue is grouped in hourly buckets using the project timezone.',
    dailyBuckets: 'Revenue is grouped in daily buckets using the project timezone.',
    mutedBars: 'Muted bars: comparison range.',
    date: 'Date',
    revenue: 'Revenue',
    comparisonRevenue: 'Comparison revenue',
  },
  breakdown: {
    description: 'Top 10 by event-time revenue',
    revenue: 'Revenue',
    average: 'Average',
    unknown: 'Unknown',
    source: 'Source',
    channel: 'Channel',
    campaign: 'Campaign',
  },
  hints: {
    visitors: fmt('{count} daily visitors in the period', (count: string) => ({ count })),
    repeatCustomers: fmt('{count} repeat customers', (count: string) => ({ count })),
  },
}

registerCatalogue('pagesReportRevenue', pagesReportRevenue)
