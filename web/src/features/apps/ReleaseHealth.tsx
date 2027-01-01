import { CartesianGrid, Dot, type DotItemDotProps, Line, LineChart, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'

import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { fmt } from '@/lib/format'
import { appsMoreReleases as t } from '@/messages/appsMoreReleases'
import { en } from '@/messages/en'

import type { AppOverviewData } from './api'
import { chartTick, dayAxis, formatDay, formatRate, tooltipStyles } from './format'

/** Session status counts: healthy is what is left after errored, abnormal and crashed. Abnormal (ANR, hang) is not a crash. */
export function statusBreakdown(data: Pick<AppOverviewData, 'sessions' | 'crash_free_sessions' | 'abnormal_sessions' | 'errored_sessions'>) {
  const crashed = data.crash_free_sessions === null ? 0 : Math.round((1 - data.crash_free_sessions) * data.sessions)
  const healthy = Math.max(0, data.sessions - data.errored_sessions - data.abnormal_sessions - crashed)
  return [
    { status: t.health.status.healthy, count: healthy, fill: 'var(--success)' },
    { status: t.health.status.errored, count: data.errored_sessions, fill: 'var(--warning)' },
    { status: t.health.status.abnormal, count: data.abnormal_sessions, fill: 'var(--muted-foreground)' },
    { status: t.health.status.crashed, count: crashed, fill: 'var(--destructive)' },
  ]
}

function Breakdown({ items, total, label, chartLabel }: {
  items: ReturnType<typeof statusBreakdown>; total: number; label: string; chartLabel?: string
}) {
  return (
    <CardContent>
      <div className="mb-3 flex h-2 overflow-hidden rounded-full bg-muted" role={chartLabel ? 'img' : undefined} aria-label={chartLabel} aria-hidden={!chartLabel}>
        {items.map((item) => <span key={item.status} style={{ flex: item.count, background: item.fill }} />)}
      </div>
      <ul className="flex flex-col gap-1 text-sm" aria-label={label}>
        {items.map((item) => (
          <li key={item.status} className="flex flex-wrap items-center justify-between gap-x-2">
            <span className="flex min-w-0 items-center gap-2 [overflow-wrap:anywhere]"><span aria-hidden className="size-2 shrink-0 rounded-full" style={{ background: item.fill }} />{item.status}</span>
            <span className="ms-auto flex gap-2 tabular-nums"><span title={fmt.full(item.count)}>{fmt.number(item.count)}</span>{total > 0 ? <bdi dir="ltr" className="min-w-14 text-end text-muted-foreground">{formatRate(item.count / total)}</bdi> : null}</span>
          </li>
        ))}
      </ul>
    </CardContent>
  )
}

export function dailyDot({ cx, cy, points, index }: DotItemDotProps) {
  if (cx == null || cy == null || points[index - 1]?.y != null || points[index + 1]?.y != null) return null
  const adjacentX = points[index + 1]?.x ?? points[index - 1]?.x
  const radius = adjacentX == null ? 3 : Math.min(3, Math.abs(adjacentX - cx) / 2)
  // Keep isolated readings tall enough to see even when a day is less than a pixel wide.
  const transform = radius > 0 && radius < 3 ? `translate(0 ${cy}) scale(1 ${3 / radius}) translate(0 ${-cy})` : undefined
  return <Dot cx={cx} cy={cy} r={radius} transform={transform} fill="var(--chart-3)" />
}

export function ReleaseHealth({ data }: { data: AppOverviewData }) {
  const fromEvents = data.health_source === 'events'
  const statuses = statusBreakdown(data)
  const errors = [
    { status: t.health.handled, count: data.handled_errors, fill: 'var(--muted-foreground)' },
    { status: t.health.unhandled, count: data.unhandled_errors, fill: 'var(--destructive)' },
  ]
  const errorTotal = data.handled_errors + data.unhandled_errors
  return (
    <div className="grid gap-4 lg:grid-cols-3" aria-label={t.health.label}>
      <Card className="lg:col-span-2">
        <CardHeader>
          <CardTitle>{t.common.crashFreeSessions}</CardTitle>
          <CardDescription>{fromEvents ? t.health.dailyRateFromEvents : t.health.dailyRate}</CardDescription>
        </CardHeader>
        <CardContent>
          {!data.series.some((point) => point.crash_free_sessions != null) ? <p className="rounded-lg bg-muted/30 p-8 text-center text-sm text-muted-foreground">{en.polish.emptyRange}</p> : (
            <div dir="ltr" className="h-56" role="img" aria-label={t.health.chart}>
              <ResponsiveContainer width="100%" height="100%">
                <LineChart accessibilityLayer data={data.series}>
                  <CartesianGrid vertical={false} stroke="var(--border)" strokeDasharray="3 3" />
                  <XAxis dataKey="day" {...dayAxis} />
                  <YAxis tick={chartTick} domain={[0, 1]} ticks={[0, 0.25, 0.5, 0.75, 1]} tickFormatter={(value: number) => `${Math.round(value * 100)}%`} tickLine={false} axisLine={false} width={44} />
                  <Tooltip labelFormatter={formatDay} {...tooltipStyles} formatter={(value) => formatRate(typeof value === 'number' ? value : null)} />
                  <Line dataKey="crash_free_sessions" name={t.common.crashFreeSessions} stroke="var(--chart-3)" strokeWidth={2} dot={dailyDot} isAnimationActive={false} />
                </LineChart>
              </ResponsiveContainer>
            </div>
          )}
        </CardContent>
      </Card>
      <div className="flex flex-col gap-4">
        <Card>
          <CardHeader><CardTitle>{t.health.sessionStatus}</CardTitle><CardDescription>{t.health.sessionCount(fmt.number(data.sessions))}</CardDescription></CardHeader>
          <Breakdown items={statuses} total={data.sessions} label={t.health.statusBreakdown} />
        </Card>
        <Card>
          <CardHeader><CardTitle>{t.health.handledVsUnhandled}</CardTitle><CardDescription>{t.health.errorCount(fmt.number(errorTotal))}</CardDescription></CardHeader>
          <Breakdown items={errors} total={errorTotal} label={t.health.handledVsUnhandled} chartLabel={t.health.errorsChart(data.handled_errors, data.unhandled_errors)} />
        </Card>
      </div>
    </div>
  )
}
