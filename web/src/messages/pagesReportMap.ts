import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the map area (Where card, country table, weekly rhythm) that are not in en.map.
// Read them when rendering, never at module scope.
export const pagesReportMap = {
  // A number with its metric, used as one unit inside the sentences below.
  count: {
    visitors: fmt('{value} visitors', (value: string) => ({ value })),
    pageviews: fmt('{value} pageviews', (value: string) => ({ value })),
  },
  // The metric as a lower-case noun, for the {metric} placeholder of en.map and en.a11y2 messages.
  metricNoun: { visitors: 'visitors', pageviews: 'pageviews' },
  where: {
    title: 'Where',
    loading: 'Loading geography',
  },
  countries: {
    listLabel: 'Countries ranked by traffic',
    row: fmt('{country}, rank {rank}, {count}, {share}', (country: string, rank: number, count: string, share: string) => ({ country, rank, count, share })),
    share: fmt('{country} share', (country: string) => ({ country })),
    showFewer: 'Show fewer countries',
    showAll: 'Show all countries',
  },
  weekly: {
    title: 'Weekly rhythm',
    cell: fmt('{weekday} {hour}: {count}', (weekday: string, hour: string, count: string) => ({ weekday, hour, count })),
    quietest: fmt('Quietest weekday: {weekday}', (weekday: string) => ({ weekday })),
    gridLabel: 'Weekly traffic by weekday and hour',
    weekday: 'Weekday',
    dayTotal: 'Day total',
    total: fmt('{name} total: {count}', (name: string, count: string) => ({ name, count })),
    hourlyTotals: 'Hourly totals',
    allHours: 'All hours',
    legend: 'Traffic intensity legend',
    peakWindows: 'Peak windows',
    peakWindow: fmt('{weekday} {hour}, {count}', (weekday: string, hour: string, count: string) => ({ weekday, hour, count })),
    noBusyWindows: 'No busy windows in this range.',
    weekdaysShare: fmt('Weekdays {percent}%', (percent: number) => ({ percent })),
    weekendsShare: fmt('Weekends {percent}%', (percent: number) => ({ percent })),
    tableLabel: 'Weekly traffic data',
    hour: 'Hour',
  },
}

registerCatalogue('pagesReportMap', pagesReportMap)
