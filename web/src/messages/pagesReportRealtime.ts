import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the Realtime page. Read them when rendering, never at module scope.
export const pagesReportRealtime = {
  title: 'Realtime',
  description: 'A live view of the last 30 minutes.',
  loading: 'Loading realtime analytics',
  ranked: {
    empty: 'No activity yet.',
    emptyEvents: 'No events or goals yet.',
  },
  ago: {
    seconds: fmt('{count}s ago', (count: number) => ({ count })),
    minutes: fmt('{count}m ago', (count: number) => ({ count })),
    hours: fmt('{count}h ago', (count: number) => ({ count })),
  },
  activity: {
    title: 'Recent activity',
    description: 'Newest pageviews and events from active visitors.',
    waiting: 'Waiting for the next pageview or event.',
    item: 'Recent activity item',
    unknownCity: 'Unknown',
    browserOnDevice: fmt('{browser} on {device}', (browser: string, device: string) => ({ browser, device })),
    directSource: 'Direct',
  },
  live: {
    title: 'Live visitors',
    tipLabel: 'About live visitors',
    tip: 'Visitor counts from the last 5 and 30 minutes.',
    now: 'Live now',
    lastThirty: 'Last 30 minutes',
    visitors: 'Visitors',
    pageviews: fmt('{count} pageviews', (count: string) => ({ count })),
  },
  connection: {
    connecting: 'Connecting to live updates',
    live: 'Live: updates as visitors arrive',
    reconnecting: 'Connection lost. Reconnecting…',
    polling: 'Live updates unavailable. Refreshing every 5 seconds.',
  },
  chart: {
    intervalLabel: 'Visitor chart interval',
    intervals: { minute: 'Minute', hour: 'Hour', day: 'Day' },
    minute: {
      title: 'Visitors per minute',
      description: 'The last 30 minutes, newest minute on the right.',
      label: 'Visitors per minute during the last 30 minutes',
      loading: 'Loading visitors per minute',
    },
    hour: {
      title: 'Visitors per hour',
      description: 'Today in the project’s timezone.',
      label: 'Visitors per hour today',
      loading: 'Loading visitors per hour',
    },
    day: {
      title: 'Visitors per day',
      description: 'The last 30 days in the project’s timezone.',
      label: 'Visitors per day during the last 30 days',
      loading: 'Loading visitors per day',
    },
  },
  cards: {
    topPages: 'Top pages',
    entryPages: 'Entry pages',
    sources: 'Sources',
    countries: 'Countries',
    locations: 'Locations',
    regions: 'Regions',
    cities: 'Cities',
    technology: 'Technology',
    devices: 'Devices',
    browsers: 'Browsers',
    operatingSystems: 'Operating systems',
    eventsAndGoals: 'Events & goals',
  },
}

registerCatalogue('pagesReportRealtime', pagesReportRealtime)
