import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the Web Vitals page. Read them when rendering, never at module scope.
export const pagesReportVitals = {
  title: 'Web Vitals',
  description: 'Real-user loading, stability, and responsiveness at the 75th percentile.',
  loading: 'Loading Web Vitals',
  loadFailed: 'Web Vitals could not be loaded',
  tryAgain: 'Try again in a moment.',
  metrics: {
    lcp: 'Largest Contentful Paint',
    cls: 'Cumulative Layout Shift',
    inp: 'Interaction to Next Paint',
    fcp: 'First Contentful Paint',
    ttfb: 'Time to First Byte',
  },
  ratings: {
    good: 'Good',
    needsImprovement: 'Needs improvement',
    poor: 'Poor',
    noData: 'No data',
  },
  distribution: fmt('{good}% good, {needs}% needs improvement, {poor}% poor', (good: number, needs: number, poor: number) => ({ good, needs, poor })),
  p75From: fmt('{short} · p75 from {samples} samples', (short: string, samples: string) => ({ short, samples })),
  trend: {
    label: 'Web Vitals trend',
    title: 'Daily trend',
    tipLabel: 'About daily trend',
    tip: 'p50, p75 and p95 per day in the project time zone, from retained raw samples.',
    metricTabs: 'Vitals trend metric',
    percentiles: fmt('{metric} daily percentiles', (metric: string) => ({ metric })),
    samplesSeries: 'Samples',
    good: 'Good',
    poor: 'Poor',
    samplesShown: fmt('{count} samples shown', (count: string) => ({ count })),
    tableLabel: fmt('{metric} daily trend data', (metric: string) => ({ metric })),
    date: 'Date',
    samples: 'Samples',
  },
  breakdown: {
    title: 'Breakdown',
    tabs: 'Vitals breakdown',
    dimensions: { page: 'Page', device: 'Device', country: 'Country', browser: 'Browser' },
    label: {
      page: 'Web Vitals by page',
      device: 'Web Vitals by device',
      country: 'Web Vitals by country',
      browser: 'Web Vitals by browser',
    },
    description: {
      page: 'p75 and samples by page',
      device: 'p75 and samples by device',
      country: 'p75 and samples by country',
      browser: 'p75 and samples by browser',
    },
    // Read by screen readers after "<metric> p75" in a column header.
    andSamples: 'and samples',
    samples: fmt('{count} samples', (count: number) => ({ count })),
  },
}

registerCatalogue('pagesReportVitals', pagesReportVitals)
