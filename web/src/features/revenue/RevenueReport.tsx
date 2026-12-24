import type { ReactNode } from 'react'
import { PageContainer } from '@/components/PageContainer'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'
import { PageHeader } from '@/components/PageHeader'
import { ErrorState } from '@/components/ErrorState'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { fmt } from '@/lib/format'
import type { Compare, Filter } from '@/lib/search'
import { useStats, type StatsQuery } from '@/lib/stats'

import { RevenueBreakdown } from './RevenueBreakdown'
import { activeLocale } from '@/lib/i18n/intl'
import { ScreenReaderTable } from '@/components/ScreenReaderTable'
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

function currencyFormatter(currency: string): Intl.NumberFormat {
  return new Intl.NumberFormat(activeLocale(), {
    style: 'currency',
    currency,
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  })
}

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
  label, value, previous, formatter, compare,
}: {
  label: string
  value: number
  previous: number
  formatter: Intl.NumberFormat
  compare: Compare
}) {
  return <Card>
    <CardHeader>
      <CardDescription>{label}</CardDescription>
      <p className="text-2xl font-semibold tabular-nums">{formatter.format(value)}</p>
    </CardHeader>
    {comparisonText(value, previous, compare) ? <CardContent className="text-xs text-muted-foreground">{comparisonText(value, previous, compare)}</CardContent> : null}
  </Card>
}

function Trend({ query, currency }: { query: ReturnType<typeof useStats>; currency: string }) {
  const formatter = currencyFormatter(currency)
  if (query.isError) return <Card aria-label={pagesReportRevenue.trend.title}><ErrorState detail={query.error?.detail} onRetry={() => void query.refetch()} /></Card>
  const rows = query.data?.rows ?? []
  const comparisonRows = query.data?.comparison?.rows ?? []
  const maximum = Math.max(1, ...rows.map((row) => numeric(row.total_revenue)), ...comparisonRows.map((row) => numeric(row.total_revenue)))
  return <Card aria-busy={query.isPending} aria-label={pagesReportRevenue.trend.title}>
    <CardHeader>
      <CardTitle>{pagesReportRevenue.trend.title}</CardTitle>
      <CardDescription>{query.data?.rows.some((row) => String(row.time).includes('T')) ? pagesReportRevenue.trend.hourlyBuckets : pagesReportRevenue.trend.dailyBuckets}</CardDescription>
    </CardHeader>
    <CardContent>
      <div className="flex h-48 items-end gap-1 overflow-hidden" aria-hidden="true">
        {rows.map((row, index) => <div className="flex h-full min-w-1 flex-1 items-end gap-px" key={String(row.time)}>
          <div className="min-w-0 flex-1 rounded-t bg-chart-1" style={{ height: `${Math.max(2, numeric(row.total_revenue) / maximum * 100)}%` }} />
          {comparisonRows[index] ? <div className="min-w-0 flex-1 rounded-t bg-muted-foreground/30" style={{ height: `${Math.max(2, numeric(comparisonRows[index].total_revenue) / maximum * 100)}%` }} /> : null}
        </div>)}
      </div>
      {comparisonRows.length > 0 ? <p className="mt-2 text-xs text-muted-foreground">{pagesReportRevenue.trend.mutedBars}</p> : null}
      <div className="overflow-x-auto" tabIndex={0}>
        <ScreenReaderTable aria-label={pagesReportRevenue.trend.title}>
          <thead><tr><th scope="col">{pagesReportRevenue.trend.date}</th><th scope="col">{pagesReportRevenue.trend.revenue}</th>{comparisonRows.length > 0 ? <th scope="col">{pagesReportRevenue.trend.comparisonRevenue}</th> : null}</tr></thead>
          <tbody>{rows.map((row, index) => <tr key={String(row.time)}><th scope="row">{fmt.date(String(row.time), 'UTC')}</th><td>{formatter.format(numeric(row.total_revenue))}</td>{comparisonRows.length > 0 ? <td>{formatter.format(numeric(comparisonRows[index]?.total_revenue))}</td> : null}</tr>)}</tbody>
        </ScreenReaderTable>
      </div>
    </CardContent>
  </Card>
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
  const attribution = query.data?.meta.event_attribution
  const comparisonAttribution = query.data?.comparison?.event_attribution
  const limited = attribution?.coverage === 'available_only' || comparisonAttribution?.coverage === 'available_only'
  return <Card aria-busy={query.isPending}>
    <CardHeader>
      <CardTitle>{title}</CardTitle>
      <CardDescription>{pagesReportRevenue.breakdown.description}</CardDescription>
    </CardHeader>
    {query.isError ? <ErrorState detail={query.error?.detail} onRetry={() => void query.refetch()} /> : <CardContent className="space-y-3">
      {limited ? <p className="rounded-md bg-muted px-3 py-2 text-xs text-muted-foreground" role="status">{pagesReportRevenue.partial}</p> : null}
      <div className="overflow-x-auto" tabIndex={0}>
        <table className="w-full min-w-72 text-sm">
          <thead><tr className="text-start text-muted-foreground"><th className="pb-2 font-medium" scope="col">{title}</th><th className="pb-2 ps-3 text-end font-medium" scope="col">{pagesReportRevenue.breakdown.revenue}</th><th className="pb-2 ps-3 text-end font-medium" scope="col">{pagesReportRevenue.breakdown.average}</th></tr></thead>
          <tbody>{(query.data?.rows ?? []).map((row, index) => {
            const label = typeof row[dimension] === 'string' && row[dimension] ? String(row[dimension]) : pagesReportRevenue.breakdown.unknown
            return <tr key={`${label}-${index}`}><th className="py-2 text-start font-normal" scope="row">{label}</th><td className="py-2 ps-3 text-end tabular-nums">{formatter.format(numeric(row.total_revenue))}</td><td className="py-2 ps-3 text-end tabular-nums">{formatter.format(numeric(row.average_revenue))}</td></tr>
          })}</tbody>
        </table>
      </div>
    </CardContent>}
  </Card>
}

export function RevenueReport(props: RevenueReportProps) {
  const base: StatsQuery = {
    siteId: props.siteId,
    trackingMode: 'identified',
    dateRange: props.dateRange,
    metrics: ['total_revenue', 'average_revenue'],
    filters: props.filters,
    compare: props.compare,
    timezone: props.timezone,
    includeImported: props.includeImported,
  }
  const trend = useStats({ ...base, dimensions: ['time'], orderBy: [{ column: 'time', direction: 'asc' }], limit: 400 })
  const source = useStats({ ...base, dimensions: ['source'], orderBy: [{ column: 'total_revenue', direction: 'desc' }], limit: 10 })
  const channel = useStats({ ...base, dimensions: ['channel'], orderBy: [{ column: 'total_revenue', direction: 'desc' }], limit: 10 })
  const campaign = useStats({ ...base, dimensions: ['utm_campaign'], orderBy: [{ column: 'total_revenue', direction: 'desc' }], limit: 10 })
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
      <Card><ErrorState detail={trend.error?.detail} onRetry={() => void trend.refetch()} /></Card>
    </PageContainer>
  }

  return <PageContainer>
    <PageHeader title={pagesReportRevenue.title} description={<>{pagesReportRevenue.description(props.currency)}</>} actions={props.toolbar} />
    {trendLimited ? <p className="rounded-md bg-muted px-3 py-2 text-sm text-muted-foreground" role="status">{pagesReportRevenue.partial}</p> : null}
    {trend.data && trend.data.rows.length === 0 && props.filters.length === 0 ? <FeatureEmptyState kind="revenue" /> : <>
    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
      <MetricCard label={pagesReportRevenue.metrics.total} value={numeric(totals?.total_revenue)} previous={numeric(comparison?.total_revenue)} formatter={formatter} compare={props.compare} />
      <MetricCard label={pagesReportRevenue.metrics.average} value={numeric(totals?.average_revenue)} previous={numeric(comparison?.average_revenue)} formatter={formatter} compare={props.compare} />
    </div>
    <Trend query={trend} currency={props.currency} />
    <div className="grid grid-cols-1 gap-4 xl:grid-cols-3">
      <Breakdown title={pagesReportRevenue.breakdown.source} dimension="source" query={source} currency={props.currency} />
      <Breakdown title={pagesReportRevenue.breakdown.channel} dimension="channel" query={channel} currency={props.currency} />
      <Breakdown title={pagesReportRevenue.breakdown.campaign} dimension="utm_campaign" query={campaign} currency={props.currency} />
    </div>
    {props.orgId ? <RevenueBreakdown siteId={props.siteId} orgId={props.orgId} currency={props.currency} timezone={props.timezone} from={props.dateRange.from} to={props.dateRange.to} /> : null}
    </>}
  </PageContainer>
}
