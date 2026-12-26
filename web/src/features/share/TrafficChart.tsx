import { useState } from 'react'
import { Area, CartesianGrid, ComposedChart, Line, ResponsiveContainer, Tooltip, XAxis, YAxis, type TooltipContentProps } from 'recharts'

import { ScreenReaderTable } from '@/components/ScreenReaderTable'
import { axisBucketLabel, timeBucketLabel } from '@/lib/bucketLabel'
import { xTickGap, type ChartInterval } from '@/lib/chart'
import { fmt } from '@/lib/format'
import { usePrefersReducedMotion } from '@/lib/usePrefersReducedMotion'
import { pagesSitePixels } from '@/messages/pagesSitePixels'
import { shellDashboard } from '@/messages/shellDashboard'

type Row = Record<string, unknown>
/** `null` for an hour that has not begun. */
type Point = { time: string; visitors: number | null; pageviews: number | null }

const metric = (value: unknown) => typeof value === 'number' && Number.isFinite(value) ? value : null
const shown = (value: number | null) => value === null ? '–' : fmt.number(value)

export const hasTraffic = (rows: Row[]) => rows.some((row) => metric(row.visitors) || metric(row.pageviews))

/** What a row stands for. The server chooses it by the length of the range. */
export function rowInterval(rows: Row[]): ChartInterval {
  const [first, second] = rows.map((row) => String(row.time))
  if (first?.includes('T')) return 'hour'
  const days = first && second ? (Date.parse(second) - Date.parse(first)) / 86_400_000 : 1
  return days >= 28 ? 'month' : days >= 7 ? 'week' : 'day'
}

function HoverCard({ active, payload, interval }: Partial<TooltipContentProps<number, string>> & { interval: ChartInterval }) {
  const point = payload?.[0]?.payload as Point | undefined
  if (!active || !point) return null
  const t = pagesSitePixels.share
  return (
    <div className="rounded-lg border bg-popover px-3 py-2 text-xs text-popover-foreground shadow-md">
      <p className="mb-1 text-muted-foreground">{timeBucketLabel(point.time, interval, 'UTC')}</p>
      <p className="tabular-nums">{t.visitors}: {shown(point.visitors)}</p>
      <p className="tabular-nums">{t.pageviews}: {shown(point.pageviews)}</p>
    </div>
  )
}

/** The whole range of the shared dashboard. The table below is the accessible form of the chart. */
export function TrafficChart({ rows }: { rows: Row[] }) {
  const t = pagesSitePixels.share
  const [width, setWidth] = useState(0)
  const reducedMotion = usePrefersReducedMotion()
  const interval = rowInterval(rows)
  const points: Point[] = rows.map((row) => ({ time: String(row.time), visitors: metric(row.visitors), pageviews: metric(row.pageviews) }))
  const tick = { fontSize: 12, fill: 'var(--muted-foreground)' }
  // One point makes no line.
  const dot = points.length === 1
  return (
    <figure className="mt-3" aria-label={t.chartLabel}>
      <div className="mb-3 flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground" aria-hidden="true">
        <span className="flex items-center gap-1.5"><span className="size-2 rounded-full bg-chart-1" />{t.visitors}</span>
        <span className="flex items-center gap-1.5"><span className="size-2 rounded-full bg-chart-2" />{t.pageviews}</span>
        <span className="ms-auto">{shellDashboard.chart.intervals[interval]}</span>
      </div>
      <div className="h-56 w-full min-w-0" aria-hidden="true">
        <ResponsiveContainer width="100%" height="100%" minWidth={0} onResize={setWidth}>
          <ComposedChart accessibilityLayer={false} data={points}>
            <CartesianGrid vertical={false} stroke="var(--border)" strokeDasharray="3 4" />
            <XAxis dataKey="time" axisLine={false} tick={tick} tickLine={false} tickMargin={8} interval="preserveStartEnd" minTickGap={xTickGap(width)} tickFormatter={(value) => axisBucketLabel(String(value), interval, 'UTC')} />
            <YAxis allowDecimals={false} axisLine={false} tick={tick} tickFormatter={(value) => fmt.number(Number(value))} tickLine={false} tickMargin={8} width={44} />
            <Tooltip cursor={{ stroke: 'var(--muted-foreground)', strokeWidth: 1, strokeDasharray: '3 3' }} content={<HoverCard interval={interval} />} />
            <Area type="linear" dataKey="visitors" dot={dot} fill="var(--chart-1)" fillOpacity={0.15} isAnimationActive={!reducedMotion} stroke="var(--chart-1)" strokeWidth={2} />
            <Line type="linear" dataKey="pageviews" dot={dot} isAnimationActive={!reducedMotion} stroke="var(--chart-2)" strokeWidth={2} />
          </ComposedChart>
        </ResponsiveContainer>
      </div>
      <ScreenReaderTable>
        <caption>{t.chartCaption} · {shellDashboard.chart.intervals[interval]}</caption>
        <thead><tr><th scope="col">{t.time}</th><th scope="col">{t.visitors}</th><th scope="col">{t.pageviews}</th></tr></thead>
        <tbody>{points.map((point) => <tr key={point.time}><th scope="row">{timeBucketLabel(point.time, interval, 'UTC')}</th><td>{shown(point.visitors)}</td><td>{shown(point.pageviews)}</td></tr>)}</tbody>
      </ScreenReaderTable>
    </figure>
  )
}
