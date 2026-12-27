import { currentBucketKey } from '@/lib/chart'
import type { Compare } from '@/lib/search'

type Range = { from: string; to: string }
type Row = Record<string, unknown>
export type RevenueDay = { day: string; revenue: number; comparison?: number }

const DAY = 86_400_000
const at = (day: string) => Date.parse(`${day}T00:00:00Z`)
const shift = (day: string, days: number) => new Date(at(day) + days * DAY).toISOString().slice(0, 10)
const amount = (value: unknown) => typeof value === 'number' && Number.isFinite(value) ? value : 0

function previousYearDay(day: string): string | undefined {
  if (day.endsWith('-02-29')) return undefined
  const date = new Date(at(day))
  date.setUTCFullYear(date.getUTCFullYear() - 1)
  return date.toISOString().slice(0, 10)
}

function byDay(rows: Row[]): Map<string, number> {
  return new Map(rows.map((row) => [String(row.time).slice(0, 10), amount(row.total_revenue)]))
}

/**
 * One entry per day of the range, because the server leaves out days without revenue. Ends today in the project's
 * time zone, and at the last row when the answer reached `limit`: later days are unknown then, not empty.
 */
export function revenueDays({ rows, range, comparison, limit, timezone, now }: {
  rows: Row[]
  range: Range
  comparison?: { rows: Row[]; range: Range; mode?: Compare }
  limit: number
  timezone: string
  now: Date
}): RevenueDay[] {
  const revenue = byDay(rows)
  const before = comparison ? byDay(comparison.rows) : undefined
  const last = rows.length >= limit ? [...revenue.keys()].sort().at(-1)! : range.to
  const today = currentBucketKey('day', now, timezone)
  const end = [range.to, last, today].sort()[0]!
  const days: RevenueDay[] = []
  for (let index = 0, day = range.from; day <= end; index++, day = shift(range.from, index)) {
    const previous = comparison?.mode === 'previous_year'
      ? previousYearDay(day)
      : comparison && shift(comparison.range.from, index)
    days.push({
      day,
      revenue: revenue.get(day) ?? 0,
      ...(previous && before ? { comparison: before.get(previous) ?? 0 } : {}),
    })
  }
  return days
}
