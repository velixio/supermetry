import type { ChartInterval } from './chart'
import { fmt } from './format'
import { activeLocale } from './i18n/intl'

/** The full date of a point of a chart. */
export function timeBucketLabel(value: string, interval: ChartInterval, timezone: string): string {
  if (interval !== 'hour') return fmt.date(value, timezone)
  const isSiteLocalBucket = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}$/.test(value)
  const instant = new Date(isSiteLocalBucket ? `${value}Z` : value)
  try {
    return new Intl.DateTimeFormat(activeLocale(), {
      timeZone: isSiteLocalBucket ? 'UTC' : timezone,
      year: 'numeric',
      month: 'short',
      day: 'numeric',
      hour: 'numeric',
      minute: '2-digit',
    }).format(instant)
  } catch {
    return new Intl.DateTimeFormat(activeLocale(), {
      timeZone: 'UTC',
      year: 'numeric',
      month: 'short',
      day: 'numeric',
      hour: 'numeric',
      minute: '2-digit',
    }).format(instant)
  }
}

/** The short date of a point for the axis of a chart. */
export function axisBucketLabel(value: string, interval: ChartInterval, timezone: string): string {
  if (interval === 'hour') {
    const isSiteLocalBucket = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}$/.test(value)
    const instant = new Date(isSiteLocalBucket ? `${value}Z` : value)
    return new Intl.DateTimeFormat(activeLocale(), {
      timeZone: isSiteLocalBucket ? 'UTC' : timezone,
      hour: 'numeric',
      minute: instant.getUTCMinutes() === 0 ? undefined : '2-digit',
    }).format(instant)
  }
  return new Intl.DateTimeFormat(activeLocale(), {
    timeZone: 'UTC',
    month: 'short',
    day: 'numeric',
  }).format(new Date(`${value.slice(0, 10)}T12:00:00Z`))
}
