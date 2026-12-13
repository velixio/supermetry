import { fmt, registerCatalogue } from '@/lib/i18n'

// Strings of the performance pages of an app: overview, transaction page, regressions and the trace
// waterfall. Percentile names (p50, p95, p99) and Web Vitals metric names (LCP, INP, CLS) are not
// translated. Read them when rendering, never at module scope.
export const appsMorePerformance = {
  common: {
    notAvailable: 'n/a',
    keyFigures: 'Key figures',
    errorRate: 'Error rate',
    appStart: 'App start',
    transactions: 'Transactions',
    transaction: 'Transaction',
    op: 'Op',
    count: 'Count',
    backToPerformance: 'Back to performance',
  },
  overview: {
    title: 'Performance',
    description: 'Transaction latency, errors and network calls.',
    loading: 'Loading performance…',
    empty: 'No transactions in this period.',
    // One sentence with the SDK option tracesSampleRate shown as code between the two parts.
    setup: { beforeOption: 'Set ', afterOption: ' in a Sentry SDK, or send OpenTelemetry traces.' },
    setupLink: 'Setup instructions',
    webVitals: 'Web Vitals',
    aboutWebVitals: 'About web vitals',
    webVitalsTip: '75th percentile on the linked website.',
    openWebVitals: 'Open Web Vitals',
    // Follows the start type (cold, warm), e.g. "Cold start: p50 1.2 s, p95 3 s".
    appStartAfterType: fmt(' start: p50 {p50}, p95 {p95}', (p50: string, p95: string) => ({ p50, p95 })),
    aboutTransactions: 'About transactions',
    transactionsTip: 'Slowest first; click a column to sort.',
    mostFailing: 'Most failing transactions',
    mostFailingDescription: 'By error rate.',
    networkFailures: 'Network failures',
    aboutNetworkFailures: 'About network failures',
    networkFailuresTip: 'Outgoing HTTP calls that failed, by parameterised URL.',
  },
  regressions: {
    title: 'Regressions',
    about: 'About regressions',
    tip: 'Transactions whose p95 grew by at least 20% from one release to another, with at least 30 samples in each.',
    needTwo: 'Two releases with transactions are needed to compare.',
    baseRelease: 'Base release',
    // Between the base release picker and the target release picker.
    to: 'to',
    targetRelease: 'Target release',
    empty: 'No regressions between these releases.',
    baseP95: 'Base p95',
    targetP95: 'Target p95',
    change: 'Change',
  },
  trace: {
    truncated: 'Showing the first 10,000 spans.',
    spans: 'Spans',
    error: 'error',
    bar: fmt('{label}: starts at {start}, lasts {duration}', (label: string, start: string, duration: string) => ({ label, start, duration })),
    errors: 'Errors in this trace',
    title: 'Trace',
    spanCount: fmt('{count} spans', (count: number) => ({ count })),
    loading: 'Loading trace…',
    notFound: fmt('Trace not found. Raw spans are kept for 14 days at most: {message}', (message: string) => ({ message })),
  },
  transaction: {
    description: 'Description',
    totalTime: 'Total time',
    avg: 'Avg',
    pageDescription: 'Latency, time spent in child spans and the slowest samples.',
    loading: 'Loading transaction…',
    latency: 'Latency',
    aboutLatency: 'About latency',
    latencyTip: 'p50 and p95 per day, in milliseconds.',
    noSamples: 'No samples in this period.',
    latencyChart: 'p50 and p95 latency per day',
    // Follows the start type (cold, warm), e.g. "Cold start: p50 1.2 s, p95 3 s (40 starts)".
    appStartAfterType: fmt(' start: p50 {p50}, p95 {p95} ({starts} starts)', (p50: string, p95: string, starts: string) => ({ p50, p95, starts })),
    spanBreakdown: 'Span breakdown',
    aboutSpanBreakdown: 'About span breakdown',
    spanBreakdownTip: 'Where the time goes, grouped by operation and parameterised description. Raw spans are kept for 14 days at most.',
    noChildSpans: 'No child spans in this period.',
    spanGroups: 'Span groups',
    slowest: 'Slowest samples',
    slowestDescription: 'Open one to see its waterfall.',
    noSlowest: 'No samples available.',
    trace: 'Trace',
    started: 'Started',
    release: 'Release',
    duration: 'Duration',
  },
  table: {
    errors: 'Errors',
    perMinute: 'Per minute',
  },
}

registerCatalogue('appsMorePerformance', appsMorePerformance)
