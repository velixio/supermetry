import { currentBucketKey } from '@/lib/chart'

type Range = { from: string; to: string }
type Row = Record<string, unknown>
export type RevenueDay = { day: string; revenue: number; comparison?: number }

const DAY = 86_400_000
const at = (day: string) => Date.parse(`${day}T00:00:00Z`)
const shift = (day: string, days: number) => new Date(at(day) + days * DAY).toISOString().slice(0, 10)
const amount = (value: unknown) => typeof value === 'number' && Number.isFinite(value) ? value : 0

function byDay(rows: Row[]): Map<string, number> {
  return new Map(rows.map((row) => [String(row.time).slice(0, 10), amount(row.total_revenue)]))
}

/**
 * One entry per day of the range, because the server leaves out days without revenue. Ends today in the project's
 * time zone, and at the last row when the answer reached `limit`: later days are unknown then, not empty.
 * The comparison is matched by the day's place in its own range.
 */
export function revenueDays({ rows, range, comparison, limit, timezone, now }: {
  rows: Row[]
  range: Range
  comparison?: { rows: Row[]; range: Range }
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
    days.push({
      day,
      revenue: revenue.get(day) ?? 0,
      ...(comparison && before ? { comparison: before.get(shift(comparison.range.from, index)) ?? 0 } : {}),
    })
  }
  return days
}
