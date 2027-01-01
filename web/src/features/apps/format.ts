import { axisBucketLabel } from '@/lib/bucketLabel'
import { fmt } from '@/lib/format'
import { dataApps } from '@/messages/dataApps'

export function formatRate(rate: number | null | undefined): string {
  return rate === null || rate === undefined ? dataApps.notAvailable : `${(rate * 100).toFixed(1)}%`
}

export const chartTick = { fontSize: 12, fill: 'var(--muted-foreground)' }

export const dayAxis = {
  tick: chartTick,
  tickFormatter: (day: string) => axisBucketLabel(day, 'day', 'UTC'),
  tickLine: false,
  axisLine: false,
  minTickGap: 24,
  interval: 'preserveStartEnd',
} as const

/** For the tooltip of a chart: long names wrap instead of making the page wider, and a percent sign stays at its number in right-to-left languages. */
export const tooltipStyles = {
  contentStyle: { maxWidth: 224, whiteSpace: 'normal' },
  itemStyle: { unicodeBidi: 'plaintext' },
} as const

/** Milliseconds with one decimal, e.g. `97.2 ms`. */
export function formatMs(ms: number | null | undefined): string {
  return ms === null || ms === undefined || !Number.isFinite(ms) ? dataApps.notAvailable : `${ms.toFixed(1)} ms`
}

/** The day of a calendar date the server sends for a whole day; for a moment in time use `fmt.date`. */
export function formatDay(iso: unknown): string {
  return typeof iso === 'string' && /^\d{4}-\d{2}-\d{2}/.test(iso) ? fmt.date(iso.slice(0, 10), 'UTC') : ''
}

/** A signed percentage-point change, e.g. -0.03 -> "−3.0 pp"; "n/a" when either side has no rate. */
export function formatDeltaPp(delta: number | null | undefined): string {
  if (delta === null || delta === undefined) return dataApps.notAvailable
  const pp = Math.round(delta * 1000) / 10
  if (pp === 0) return '0.0 pp'
  return `${pp < 0 ? '−' : '+'}${Math.abs(pp).toFixed(1)} pp`
}

/** The calendar day (YYYY-MM-DD) of an instant in the site's time zone, matching the chart's day buckets. */
export function dayInZone(iso: string, timezone: string): string {
  try {
    return new Intl.DateTimeFormat('en-CA', { timeZone: timezone || 'UTC', year: 'numeric', month: '2-digit', day: '2-digit' }).format(new Date(iso))
  } catch {
    return iso.slice(0, 10)
  }
}

export function timeInZone(iso: string, timezone: string): string {
  return fmt.dateTime(iso, timezone, 'medium')
}

export function minuteInZone(iso: string, timezone: string): string {
  return fmt.dateTime(iso, timezone)
}

/** The link as a safe href, or null: only https URLs on exactly github.com are ever rendered as links. */
export function safeGitHubUrl(value: string | null | undefined): string | null {
  if (!value) return null
  try {
    const url = new URL(value)
    return url.protocol === 'https:' && url.hostname === 'github.com' && !url.username && !url.password ? url.href : null
  } catch {
    return null
  }
}
