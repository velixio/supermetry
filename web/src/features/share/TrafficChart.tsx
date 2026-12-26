import { useState } from 'react'
import { Area, CartesianGrid, ComposedChart, Line, ResponsiveContainer, Tooltip, XAxis, YAxis, type TooltipContentProps } from 'recharts'

import { ScreenReaderTable } from '@/components/ScreenReaderTable'
import { axisBucketLabel, timeBucketLabel } from '@/lib/bucketLabel'
import { currentBucketKey, xTickGap, type ChartInterval } from '@/lib/chart'
import { lastBucketIsPartial } from '@/lib/chart-ranges'
import { fmt } from '@/lib/format'
import { usePrefersReducedMotion } from '@/lib/usePrefersReducedMotion'
import { dashboardView } from '@/messages/dashboardView'
import { pagesSitePixels } from '@/messages/pagesSitePixels'
import { shellDashboard } from '@/messages/shellDashboard'

type Row = Record<string, unknown>
/** `null` for an hour that has not begun. */
type Point = { time: string; visitors: number | null; pageviews: number | null; running: boolean }

const metric = (value: unknown) => typeof value === 'number' && Number.isFinite(value) ? value : null
const shown = (value: number | null) => value === null ? '–' : fmt.number(value)

export const hasTraffic = (rows: Row[]) => rows.some((row) => metric(row.visitors) || metric(row.pageviews))

/** What a row stands for. The server chooses it by the length of the range. The rows are in order. */
export function rowInterval(rows: Row[]): ChartInterval {
  const times = rows.map((row) => String(row.time))
  if (times[0]?.includes('T')) return 'hour'
  // The shortest step: a server of an earlier version leaves days out.
  const days = Math.min(...times.slice(1).map((time, index) => (Date.parse(time) - Date.parse(times[index]!)) / 86_400_000))
  return !Number.isFinite(days) ? 'day' : days >= 28 ? 'month' : days >= 7 ? 'week' : 'day'
}

/** `date` and `timezone` of the summary. Without them (a server of an earlier version) no period counts as unfinished. */
export type SharedRange = { date?: { mode: 'rolling' | 'fixed'; to?: string }; timezone?: string }

function chartPoints(rows: Row[], interval: ChartInterval, { date, timezone }: SharedRange): Point[] {
  const points = rows.map((row) => ({ time: String(row.time), visitors: metric(row.visitors), pageviews: metric(row.pageviews), running: false }))
  const last = points.filter((point) => point.visitors !== null || point.pageviews !== null).at(-1)
  if (!last || !date || !timezone) return points
  const now = new Date()
  const to = date.mode === 'rolling' ? currentBucketKey('day', now, timezone) : date.to ?? ''
  last.running = lastBucketIsPartial(last.time, to, interval, now, timezone)
  return points
}

const soFar = (interval: ChartInterval) => interval === 'hour' || interval === 'day' ? dashboardView.todaySoFar : dashboardView.partialPeriod

function HoverCard({ active, payload, interval }: Partial<TooltipContentProps<number, string>> & { interval: ChartInterval }) {
  const point = payload?.[0]?.payload as Point | undefined
  if (!active || !point) return null
  const t = pagesSitePixels.share
  return (
    <div className="rounded-lg border bg-popover px-3 py-2 text-xs text-popover-foreground shadow-md">
      <p className="mb-1 text-muted-foreground">{timeBucketLabel(point.time, interval, 'UTC')}</p>
      <p className="tabular-nums">{t.visitors}: {shown(point.visitors)}</p>
      <p className="tabular-nums">{t.pageviews}: {shown(point.pageviews)}</p>
      {point.running ? <p className="mt-1 text-muted-foreground">{soFar(interval)}</p> : null}
    </div>
  )
}

/** The whole range of the shared dashboard. The table below is the accessible form of the chart. */
export function TrafficChart({ rows: received, range = {} }: { rows: Row[]; range?: SharedRange }) {
  const t = pagesSitePixels.share
  const [width, setWidth] = useState(0)
  const reducedMotion = usePrefersReducedMotion()
  // A server of an earlier version sorts the days by visitors. ISO times sort as text.
  const rows = [...received].sort((a, b) => String(a.time) < String(b.time) ? -1 : 1)
  const interval = rowInterval(rows)
  const points = chartPoints(rows, interval, range)
  // The unfinished period is dashed, from the last finished one on, as in the chart of the dashboard.
  const running = points.findIndex((point) => point.running)
  const drawn = points.map((point, index) => {
    const closed = index !== running, dashed = running >= 0 && (index === running || index === running - 1)
    return {
      ...point,
      visitorsClosed: closed ? point.visitors : null, visitorsRunning: dashed ? point.visitors : null,
      pageviewsClosed: closed ? point.pageviews : null, pageviewsRunning: dashed ? point.pageviews : null,
    }
  })
  const tick = { fontSize: 12, fill: 'var(--muted-foreground)' }
  // One point makes no line.
  const dot = points.filter((point) => point.visitors !== null || point.pageviews !== null).length === 1
  // Without its own value the dot takes the dashes of the line.
  const runningDot = dot && { strokeDasharray: 'none' }
  return (
    <figure className="mt-3" aria-label={t.chartLabel}>
      <div className="mb-3 flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground" aria-hidden="true">
        <span className="flex items-center gap-1.5"><span className="size-2 rounded-full bg-chart-1" />{t.visitors}</span>
        <span className="flex items-center gap-1.5"><span className="size-2 rounded-full bg-chart-2" />{t.pageviews}</span>
        {running >= 0 ? <span className="flex items-center gap-1.5"><span className="w-4 border-t-2 border-dashed border-chart-1" />{soFar(interval)}</span> : null}
        <span className="ms-auto">{shellDashboard.chart.intervals[interval]}</span>
      </div>
      <div className="h-56 w-full min-w-0" aria-hidden="true">
        <ResponsiveContainer width="100%" height="100%" minWidth={0} onResize={setWidth}>
          <ComposedChart accessibilityLayer={false} data={drawn}>
            <CartesianGrid vertical={false} stroke="var(--border)" strokeDasharray="3 4" />
            <XAxis dataKey="time" axisLine={false} tick={tick} tickLine={false} tickMargin={8} interval="preserveStartEnd" minTickGap={xTickGap(width)} tickFormatter={(value) => axisBucketLabel(String(value), interval, 'UTC')} />
            <YAxis allowDecimals={false} axisLine={false} tick={tick} tickFormatter={(value) => fmt.number(Number(value))} tickLine={false} tickMargin={8} width={44} />
            <Tooltip cursor={{ stroke: 'var(--muted-foreground)', strokeWidth: 1, strokeDasharray: '3 3' }} content={<HoverCard interval={interval} />} />
            <Area type="linear" dataKey="visitorsClosed" dot={dot} fill="var(--chart-1)" fillOpacity={0.15} isAnimationActive={!reducedMotion} stroke="var(--chart-1)" strokeWidth={2} />
            <Line type="linear" dataKey="pageviewsClosed" dot={dot} isAnimationActive={!reducedMotion} stroke="var(--chart-2)" strokeWidth={2} />
            {running >= 0 ? <Line type="linear" dataKey="visitorsRunning" dot={runningDot} isAnimationActive={!reducedMotion} stroke="var(--chart-1)" strokeDasharray="5 4" strokeWidth={2} /> : null}
            {running >= 0 ? <Line type="linear" dataKey="pageviewsRunning" dot={runningDot} isAnimationActive={!reducedMotion} stroke="var(--chart-2)" strokeDasharray="5 4" strokeWidth={2} /> : null}
          </ComposedChart>
        </ResponsiveContainer>
      </div>
      <ScreenReaderTable>
        <caption>{t.chartCaption} · {shellDashboard.chart.intervals[interval]}</caption>
        <thead><tr><th scope="col">{t.time}</th><th scope="col">{t.visitors}</th><th scope="col">{t.pageviews}</th></tr></thead>
        <tbody>{points.map((point) => <tr key={point.time}><th scope="row">{timeBucketLabel(point.time, interval, 'UTC')}{point.running ? ` · ${soFar(interval)}` : ''}</th><td>{shown(point.visitors)}</td><td>{shown(point.pageviews)}</td></tr>)}</tbody>
      </ScreenReaderTable>
    </figure>
  )
}
