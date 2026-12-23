import { fmt, registerCatalogue } from '@/lib/i18n'

export const obsLogs = {
  title: 'Logs',
  description: 'Search the logs your app sends over OpenTelemetry or Sentry.',
  search: 'Search logs',
  searchPlaceholder: 'severity:>=error service:api "timeout"',
  searchHelp: 'Words match the log text. Filters: severity:, service:, env:, release:, trace:, span:, attr.key:value. Prefix a term with ! to exclude it.',
  range: 'Range',
  ranges: { '1h': 'Last hour', '24h': 'Last 24 hours', '7d': 'Last 7 days' },
  emptyNone: 'No logs yet. Point your OpenTelemetry exporter at the OTLP URL above, or call the logger of your Sentry SDK, for example `Sentry.logger.info()`. Older versions also need an option: `enableLogs: true` in JavaScript before 10.71.0, `enable_logs=True` in Python before 2.68.0.',
  emptyFiltered: 'No logs match this search in the chosen range.',
  loading: 'Loading logs…',
  loadMore: 'Load more',
  loadingMore: 'Loading…',
  syntaxError: fmt('Search problem at character {position}: {message}', (position: number, message: string) => ({ position: position + 1, message })),
  time: 'Time',
  severity: 'Severity',
  service: 'Service',
  message: 'Message',
  truncated: 'The message was cut at 8 KiB.',
  attributes: 'Attributes',
  noAttributes: 'No attributes.',
  viewTrace: 'View trace',
  traceLogs: 'Logs',
  traceSpans: 'Spans',
  traceLogsEmpty: 'No logs were recorded for this trace.',
  viewLogs: 'View logs',
  expand: 'Show details',
  collapse: 'Hide details',
}

registerCatalogue('obsLogs', obsLogs)
