import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the redesigned dashboard (D1 to D13). They live apart from en.ts; every locale ships a matching
// locales/<code>.dashboardView.ts (see locales.test.ts).
export const dashboardView = {
  trackingStarted: fmt('Tracking started {date}', (date: string) => ({ date })),
  hoursFrom: fmt('Shown by day: hourly data starts on {date}', (date: string) => ({ date })),
  comparisonFrom: fmt('No comparison: hourly data starts on {date}', (date: string) => ({ date })),
  todaySoFar: 'Today so far',
  partialPeriod: 'Period so far',
  noDataYet: 'No data yet',
  chartSeries: { solid: 'Complete periods', dashed: 'Still in progress' },
  kpi: {
    groupLabel: 'Key metrics',
    moreMetrics: 'More metrics',
    fewerMetrics: 'Fewer metrics',
    labels: {
      visitors: 'Visitors',
      visits: 'Visits',
      pageviews: 'Pageviews',
      views_per_visit: 'Views per visit',
      bounce_rate: 'Bounce rate',
      visit_duration: 'Visit duration',
      engagement_time: 'Engagement time',
      exit_rate: 'Exit rate',
      time_on_page: 'Time on page',
      scroll_depth: 'Scroll depth',
      events: 'Events',
      conversions: 'Conversions',
      conversion_rate: 'Conversion rate',
      total_revenue: 'Total revenue',
      average_revenue: 'Average revenue',
    } as Record<string, string>,
    deltaNone: 'no previous data to compare',
    /** Today alone, when there is nothing to compare a part of a day with. */
    dayOpen: 'Compared when the day is over',
    /** The figures are there, the ones to compare them with are not. */
    comparisonFailed: 'The comparison could not be loaded',
    deltaUnchanged: 'unchanged',
    up: 'up',
    down: 'down',
    vsPrevious: fmt('vs previous {days, plural, one {# day} other {# days}}', (days: number) => ({ days })),
    vsPreviousYear: 'vs same dates last year',
    /** The day is still running, so the last day compared with counts only until the same time. */
    vsYesterdayUntil: fmt('vs yesterday until {time}', (time: string) => ({ time })),
    vsPreviousUntil: fmt('vs previous {days, plural, one {# day} other {# days}} until {time}', (days: number, time: string) => ({ days, time })),
    vsPreviousYearUntil: fmt('vs same dates last year until {time}', (time: string) => ({ time })),
    /** Footnote under the dashboard figures: what every change is measured against. */
    changesVs: fmt('Changes {reference}', (reference: string) => ({ reference })),
    ariaDelta: fmt('{label} {value}, {direction} {percent} {reference}', (label: string, value: string, direction: string, percent: string, reference: string) => ({ label, value, direction, percent, reference })),
    ariaFlat: fmt('{label} {value}, {note}', (label: string, value: string, note: string) => ({ label, value, note })),
    showOnChart: 'Show on chart',
  },
  dateButton: fmt('{preset} · {range}', (preset: string, range: string) => ({ preset, range })),
  compareOn: fmt('Compare: {value}', (value: string) => ({ value })),
  viewOptions: 'View options',
  viewOptionsMenu: 'Dashboard view options',
  includeImported: 'Include imported data',
  importedChip: 'Includes imported data',
  switcher: {
    trigger: 'Switch dashboard',
    label: 'Dashboards',
    newDashboard: 'New dashboard',
    edit: 'Edit dashboard',
  },
  viewAll: 'View all',
  viewAllLabel: fmt('View all {title}', (title: string) => ({ title })),
  openInNewTab: fmt('Open {target} in new tab', (target: string) => ({ target })),
  directNone: 'Direct / none',
  directNoneNote: 'No referrer: typed URL, bookmark, app, or stripped by privacy settings',
}

registerCatalogue('dashboardView', dashboardView)
