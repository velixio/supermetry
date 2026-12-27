import type { ReactNode } from 'react'
import { Bar, BarChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'
import { PageContainer } from '@/components/PageContainer'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'
import { PageHeader } from '@/components/PageHeader'
import { ErrorState } from '@/components/ErrorState'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { breakdownLabel } from '@/lib/breakdown-labels'
import { currentBucketKey } from '@/lib/chart'
import { currencyFormatter, fmt } from '@/lib/format'
import { useSourcesKept } from '@/lib/sources-kept'
import type { Compare, Filter } from '@/lib/search'
import { useStats, type StatsQuery } from '@/lib/stats'

import { revenueDays } from './days'
import { RevenueBreakdown } from './RevenueBreakdown'
import { activeLocale } from '@/lib/i18n/intl'
import { NamesGrouped } from '@/components/NamesGrouped'
import { ScreenReaderTable } from '@/components/ScreenReaderTable'
import { dashboardView } from '@/messages/dashboardView'
import { pagesReportRevenue } from '@/messages/pagesReportRevenue'

type RevenueReportProps = {
  siteId: number
  orgId?: number
  currency: string
  timezone: string
  dateRange: StatsQuery['dateRange']
  filters: Filter[]
  compare: Compare
  includeImported: boolean
  /** Filter and date controls, placed in the page header row. */
  toolbar?: ReactNode
}

type BreakdownDimension = 'source' | 'channel' | 'utm_campaign'

function numeric(value: unknown): number {
  return typeof value === 'number' && Number.isFinite(value) ? value : 0
}

function comparisonText(current: number, previous: number, compare: Compare): string | undefined {
  if (compare === 'off') return undefined
  if (previous === 0) return current === 0 ? pagesReportRevenue.comparison.noChange : pagesReportRevenue.comparison.isNew
  const change = ((current - previous) / Math.abs(previous)) * 100
  const sign = change > 0 ? '+' : ''
  const signed = `${sign}${fmt.number(change)}`
  return compare === 'previous_year' ? pagesReportRevenue.comparison.vsPreviousYear(signed) : pagesReportRevenue.comparison.vsPreviousPeriod(signed)
}

function MetricCard({
  label, value, previous, formatter, compare, note,
}: {
  label: string
  value: number
  previous: number
  formatter: Intl.NumberFormat
  compare: Compare
  /** Shown in place of the change. */
  note?: string
}) {
  const change = note ?? comparisonText(value, previous, compare)
  return <Card>
    <CardHeader>
      <CardDescription>{label}</CardDescription>
      <p className="text-2xl font-semibold tabular-nums">{formatter.format(value)}</p>
    </CardHeader>
    {change ? <CardContent className="text-xs text-muted-foreground">{change}</CardContent> : null}
  </Card>
}

const TREND_LIMIT = 400

function Trend({ query, currency, dateRange, timezone, compare }: { compare: Compare; query: ReturnType<typeof useStats>; currency: string; dateRange: StatsQuery['dateRange']; timezone: string }) {
  const t = pagesReportRevenue.trend
  const formatter = currencyFormatter(currency)
  const axis = new Intl.NumberFormat(activeLocale(), { style: 'currency', currency, notation: 'compact', maximumFractionDigits: 1 })
  if (query.isError) return <Card aria-label={t.title}><ErrorState detail={query.error?.detail} error={query.error} onRetry={() => void query.refetch()} /></Card>
  const rows = query.data?.rows ?? []
  const previous = query.data?.comparison
  const comparing = (previous?.rows.length ?? 0) > 0
  const days = revenueDays({
    rows, range: dateRange, limit: TREND_LIMIT, timezone, now: new Date(),
    comparison: previous && comparing ? { rows: previous.rows, range: previous.date_range, mode: compare } : undefined,
  })
  const tick = { fontSize: 12, fill: 'var(--muted-foreground)' }
  return <Card aria-busy={query.isPending} aria-label={t.title}>
    <CardHeader>
      <CardTitle>{t.title}</CardTitle>
      <CardDescription>{t.dailyBuckets}</CardDescription>
    </CardHeader>
    <CardContent>
      {/* Hidden from screen readers, which get the table below; so nothing in it may take the focus.
          Cut at its edge, because the chart keeps its old width for a moment when the window gets narrower. */}
      <div className="h-56 overflow-hidden" aria-hidden="true" dir="ltr">
        <ResponsiveContainer width="100%" height="100%" minWidth={0}>
          <BarChart accessibilityLayer={false} data={days} barCategoryGap="10%" barGap={1} margin={{ top: 8, right: 8, bottom: 0, left: 0 }}>
            <CartesianGrid vertical={false} stroke="var(--border)" strokeDasharray="3 4" />
            <XAxis dataKey="day" axisLine={false} tick={tick} tickLine={false} tickMargin={8} interval="preserveStartEnd" minTickGap={32} tickFormatter={(day) => axisDay(String(day))} />
            <YAxis axisLine={false} tick={tick} tickLine={false} width="auto" tickFormatter={(value) => axis.format(Number(value))} />
            <Tooltip cursor={{ fill: 'var(--muted)' }} contentStyle={{ background: 'var(--popover)', borderColor: 'var(--border)', color: 'var(--popover-foreground)' }} itemStyle={{ color: 'inherit' }} labelFormatter={(day) => fmt.date(String(day), 'UTC')} formatter={(value) => formatter.format(numeric(value))} />
            <Bar dataKey="revenue" name={t.revenue} fill="var(--chart-1)" isAnimationActive={false} radius={[3, 3, 0, 0]} />
            {comparing ? <Bar dataKey="comparison" name={t.comparisonRevenue} fill="var(--muted-foreground)" fillOpacity={0.3} isAnimationActive={false} radius={[3, 3, 0, 0]} /> : null}
          </BarChart>
        </ResponsiveContainer>
      </div>
      {comparing ? <p className="mt-2 text-xs text-muted-foreground">{t.mutedBars}</p> : null}
      <ScreenReaderTable aria-label={t.title}>
        <thead><tr><th scope="col">{t.date}</th><th scope="col">{t.revenue}</th>{comparing ? <th scope="col">{t.comparisonRevenue}</th> : null}</tr></thead>
        <tbody>{days.map((item) => <tr key={item.day}><th scope="row">{fmt.date(item.day, 'UTC')}</th><td>{formatter.format(item.revenue)}</td>{comparing ? <td>{item.comparison === undefined ? '—' : formatter.format(item.comparison)}</td> : null}</tr>)}</tbody>
      </ScreenReaderTable>
    </CardContent>
  </Card>
}

function axisDay(day: string): string {
  return new Intl.DateTimeFormat(activeLocale(), { timeZone: 'UTC', month: 'short', day: 'numeric' }).format(new Date(`${day}T12:00:00Z`))
}

function Breakdown({
  title, dimension, query, currency,
}: {
  title: string
  dimension: BreakdownDimension
  query: ReturnType<typeof useStats>
  currency: string
}) {
  const formatter = currencyFormatter(currency)
  const sourcesAreKept = useSourcesKept()
  const attribution = query.data?.meta.event_attribution
  const comparisonAttribution = query.data?.comparison?.event_attribution
  const limited = attribution?.coverage === 'available_only' || comparisonAttribution?.coverage === 'available_only'
  return <Card aria-busy={query.isPending}>
    <CardHeader>
      <CardTitle>{title}</CardTitle>
      <CardDescription>{pagesReportRevenue.breakdown.description}</CardDescription>
    </CardHeader>
    {query.isError ? <ErrorState detail={query.error?.detail} error={query.error} onRetry={() => void query.refetch()} /> : <CardContent className="space-y-3">
      {limited ? <p className="rounded-md bg-muted px-3 py-2 text-xs text-muted-foreground" role="status">{pagesReportRevenue.partial}</p> : null}
      <div className="overflow-x-auto" tabIndex={0}>
        <table className="w-full min-w-72 text-sm">
          <thead><tr className="text-start text-muted-foreground"><th className="pb-2 font-medium" scope="col">{title}</th><th className="pb-2 ps-3 text-end font-medium" scope="col">{pagesReportRevenue.breakdown.revenue}</th><th className="pb-2 ps-3 text-end font-medium" scope="col">{pagesReportRevenue.breakdown.average}</th></tr></thead>
          <tbody>{(query.data?.rows ?? []).map((row, index) => {
            const value = row[dimension]
            const label = typeof value === 'string' && (value || dimension === 'source')
              ? breakdownLabel(dimension, value, sourcesAreKept)
              : pagesReportRevenue.breakdown.unknown
            return <tr key={`${label}-${index}`}><th className="py-2 text-start font-normal" scope="row">{label}</th><td className="py-2 ps-3 text-end tabular-nums">{formatter.format(numeric(row.total_revenue))}</td><td className="py-2 ps-3 text-end tabular-nums">{formatter.format(numeric(row.average_revenue))}</td></tr>
          })}</tbody>
        </table>
      </div>
      <NamesGrouped report={query.data} />
    </CardContent>}
  </Card>
}

export function RevenueReport(props: RevenueReportProps) {
  // A part of a day says nothing next to a whole one, as on the dashboard.
  const today = currentBucketKey('day', new Date(), props.timezone)
  const dayOpen = props.compare !== 'off' && props.dateRange.from === today && props.dateRange.to === today
  const compare = dayOpen ? 'off' : props.compare
  const note = dayOpen ? dashboardView.kpi.dayOpen : undefined
  const base: StatsQuery = {
    siteId: props.siteId,
    trackingMode: 'identified',
    dateRange: props.dateRange,
    metrics: ['total_revenue', 'average_revenue'],
    filters: props.filters,
    compare,
    timezone: props.timezone,
    includeImported: props.includeImported,
  }
  const trend = useStats({ ...base, dimensions: ['time'], orderBy: [{ column: 'time', direction: 'asc' }], limit: TREND_LIMIT })
  // The lists show no comparison, and what an answer says about names must be about its own days.
  const list: StatsQuery = { ...base, compare: undefined }
  const source = useStats({ ...list, dimensions: ['source'], orderBy: [{ column: 'total_revenue', direction: 'desc' }], limit: 10 })
  const channel = useStats({ ...list, dimensions: ['channel'], orderBy: [{ column: 'total_revenue', direction: 'desc' }], limit: 10 })
  const campaign = useStats({ ...list, dimensions: ['utm_campaign'], orderBy: [{ column: 'total_revenue', direction: 'desc' }], limit: 10 })
  const formatter = currencyFormatter(props.currency)
  const totals = trend.data?.totals
  const comparison = trend.data?.comparison?.totals
  const trendLimited = trend.data?.meta.event_attribution?.coverage === 'available_only' || trend.data?.comparison?.event_attribution?.coverage === 'available_only'

  if (trend.isPending && !trend.data) {
    return <PageContainer>
      <PageHeader title={pagesReportRevenue.title} description={<>{pagesReportRevenue.description(props.currency)}</>} actions={props.toolbar} />
      <section className="rounded-lg bg-card p-5" role="status">{pagesReportRevenue.loading}</section>
    </PageContainer>
  }

  if (trend.isError) {
    return <PageContainer>
      <PageHeader title={pagesReportRevenue.title} description={<>{pagesReportRevenue.description(props.currency)}</>} actions={props.toolbar} />
      <Card><ErrorState detail={trend.error?.detail} error={trend.error} onRetry={() => void trend.refetch()} /></Card>
    </PageContainer>
  }

  return <PageContainer>
    <PageHeader title={pagesReportRevenue.title} description={<>{pagesReportRevenue.description(props.currency)}</>} actions={props.toolbar} />
    {trendLimited ? <p className="rounded-md bg-muted px-3 py-2 text-sm text-muted-foreground" role="status">{pagesReportRevenue.partial}</p> : null}
    {trend.data && trend.data.rows.length === 0 && props.filters.length === 0 ? <FeatureEmptyState kind="revenue" /> : <>
    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
      <MetricCard label={pagesReportRevenue.metrics.total} value={numeric(totals?.total_revenue)} previous={numeric(comparison?.total_revenue)} formatter={formatter} compare={compare} note={note} />
      <MetricCard label={pagesReportRevenue.metrics.average} value={numeric(totals?.average_revenue)} previous={numeric(comparison?.average_revenue)} formatter={formatter} compare={compare} note={note} />
    </div>
    <Trend query={trend} compare={compare} currency={props.currency} dateRange={props.dateRange} timezone={props.timezone} />
    <div className="grid grid-cols-1 gap-4 xl:grid-cols-3">
      <Breakdown title={pagesReportRevenue.breakdown.source} dimension="source" query={source} currency={props.currency} />
      <Breakdown title={pagesReportRevenue.breakdown.channel} dimension="channel" query={channel} currency={props.currency} />
      <Breakdown title={pagesReportRevenue.breakdown.campaign} dimension="utm_campaign" query={campaign} currency={props.currency} />
    </div>
    {props.orgId ? <RevenueBreakdown filters={props.filters} siteId={props.siteId} orgId={props.orgId} currency={props.currency} timezone={props.timezone} from={props.dateRange.from} to={props.dateRange.to} /> : null}
    </>}
  </PageContainer>
}
