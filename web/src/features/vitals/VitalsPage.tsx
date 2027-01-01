import { DetailsGone, detailsGone } from '@/components/ErrorState'
import { useState, type ReactNode } from 'react'
import { InfoTip } from '@/components/InfoTip'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'
import { GaugeIcon } from 'lucide-react'
import {
  CartesianGrid,
  Line,
  LineChart,
  ReferenceLine,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Flag } from '@/components/Flag'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { BrowserLabel } from '@/components/visitor/BrowserLabel'
import { countryName } from '@/lib/country'
import { cn } from '@/lib/utils'
import type { Filter } from '@/lib/search'

import { useVitals, type VitalMetric, type VitalMetricName, type VitalsDimension, type VitalsResponse } from './api'
import { activeLocale } from '@/lib/i18n/intl'
import { ScreenReaderTable } from '@/components/ScreenReaderTable'
import { pagesReportVitals } from '@/messages/pagesReportVitals'

type VitalsPageProps = {
  siteId: number
  dateRange: { from: string; to: string }
  filters: Filter[]
  /** Filter and date controls, placed in the page header row. */
  toolbar?: ReactNode
}

// Full names live in the catalogue under metrics, looked up by key when rendering.
const metrics: Array<{ key: VitalMetricName; short: string }> = [
  { key: 'lcp', short: 'LCP' },
  { key: 'cls', short: 'CLS' },
  { key: 'inp', short: 'INP' },
  { key: 'fcp', short: 'FCP' },
  { key: 'ttfb', short: 'TTFB' },
]

// Labels live in the catalogue under breakdown.dimensions.
const breakdownDimensions: VitalsDimension[] = ['page', 'device', 'country', 'browser']

type Rating = keyof typeof pagesReportVitals.ratings

function thresholds(metric: VitalMetricName): [number, number] {
  if (metric === 'lcp') return [2500, 4000]
  if (metric === 'cls') return [100, 250]
  if (metric === 'inp') return [200, 500]
  if (metric === 'fcp') return [1800, 3000]
  return [800, 1800]
}

function rating(metric: VitalMetricName, value?: number): Rating {
  if (value === undefined) return 'noData'
  const [good, poor] = thresholds(metric)
  if (value <= good) return 'good'
  return value <= poor ? 'needsImprovement' : 'poor'
}

function formatP75(metric: VitalMetricName, value?: number): string {
  if (value === undefined) return '—'
  if (metric === 'cls') return (value / 1000).toFixed(3)
  if (value >= 1000) return `${(value / 1000).toFixed(1)} s`
  return `${Math.round(value)} ms`
}

function Distribution({ value }: { value: VitalMetric }) {
  const good = Math.round(value.good * 100)
  const needs = Math.round(value.needs_improvement * 100)
  const poor = Math.round(value.poor * 100)
  return (
    <div
      aria-label={pagesReportVitals.distribution(good, needs, poor)}
      className="flex h-2 w-full overflow-hidden rounded-full bg-muted"
      role="img"
    >
      <span className="bg-success" style={{ width: `${good}%` }} />
      <span className="bg-warning" style={{ width: `${needs}%` }} />
      <span className="bg-destructive" style={{ width: `${poor}%` }} />
    </div>
  )
}

function MetricCard({ metric, value, name, short }: { metric: VitalMetricName; value: VitalMetric; name: string; short: string }) {
  const state = rating(metric, value.p75)
  return (
    <Card aria-label={name} role="region" className="row-span-2 grid min-w-0 grid-rows-subgrid [overflow-wrap:anywhere]">
      {/* Shared rows: the values of all cards stay on one line when a longer language needs two lines above or below. */}
      <CardHeader className="content-start">
        <CardTitle>{name}</CardTitle>
        <CardDescription className="text-xs">{pagesReportVitals.p75From(short, value.samples.toLocaleString())}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col justify-between gap-4">
        <div className="flex flex-col gap-1">
          <strong className="text-3xl font-semibold tabular-nums">{formatP75(metric, value.p75)}</strong>
          <span className={cn('text-sm font-medium', state === 'good' && 'text-success', state === 'needsImprovement' && 'text-warning', state === 'poor' && 'text-destructive', state === 'noData' && 'text-muted-foreground')}>{pagesReportVitals.ratings[state]}</span>
        </div>
        <Distribution value={value} />
      </CardContent>
    </Card>
  )
}

function LoadingState() {
  return <div className="flex flex-col gap-4" aria-label={pagesReportVitals.loading}><div className="grid gap-4 md:grid-cols-3">{metrics.map(({ key }) => <Skeleton className="h-40 rounded-lg" key={key} />)}</div><Skeleton className="h-80 rounded-lg" /></div>
}

function BreakdownValue({ dimension, value }: { dimension: VitalsDimension; value: string }) {
  if (dimension === 'country') {
    return <span className="flex items-center gap-2"><Flag code={value} /><span>{countryName(value)}</span></span>
  }
  if (dimension === 'browser') return <BrowserLabel value={value} />
  return value
}

function formatDay(value: string): string {
  return new Intl.DateTimeFormat(activeLocale(), { month: 'short', day: 'numeric', timeZone: 'UTC' }).format(new Date(`${value}T00:00:00Z`))
}

function TrendChart({ timeseries }: { timeseries: VitalsResponse['timeseries'] }) {
  const [metric, setMetric] = useState<VitalMetricName>('lcp')
  const definition = metrics.find((item) => item.key === metric) ?? metrics[0]
  const [good, poor] = thresholds(metric)
  const points = timeseries.map((point) => ({ date: point.date, ...point[metric] }))

  return (
    <Card aria-label={pagesReportVitals.trend.label} role="region">
      <CardHeader className="flex flex-col items-start justify-between gap-3 sm:flex-row sm:items-center">
        <div><CardTitle>{pagesReportVitals.trend.title} <InfoTip label={pagesReportVitals.trend.tipLabel}>{pagesReportVitals.trend.tip}</InfoTip></CardTitle></div>
        <Tabs className="w-full sm:w-auto" value={metric} onValueChange={(value) => setMetric(value as VitalMetricName)}>
          <TabsList aria-label={pagesReportVitals.trend.metricTabs} className="grid group-data-[orientation=horizontal]/tabs:h-auto w-full grid-cols-3 sm:grid-cols-5 sm:w-auto">
            {metrics.map((item) => <TabsTrigger key={item.key} value={item.key}>{item.short}</TabsTrigger>)}
          </TabsList>
        </Tabs>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <div dir="ltr" className="h-64 min-h-64 w-full" aria-label={pagesReportVitals.trend.percentiles(pagesReportVitals.metrics[definition.key])} role="img">
          <ResponsiveContainer width="100%" height="100%" minWidth={0}>
            <LineChart accessibilityLayer data={points} margin={{ left: 4, right: 8 }}>
              <CartesianGrid yAxisId="value" vertical={false} stroke="var(--border)" />
              <XAxis dataKey="date" axisLine={false} tickLine={false} minTickGap={24} fontSize={12} tickFormatter={formatDay} />
              <YAxis yAxisId="value" axisLine={false} tickLine={false} width={56} fontSize={12} tickFormatter={(value: number) => formatP75(metric, value)} />
              {/* On the left it would push the numbers of the visible axis out of the chart, although it is hidden. */}
              <YAxis yAxisId="samples" orientation="right" hide />
              <Tooltip
                labelFormatter={(value) => formatDay(String(value))}
                formatter={(value, name) => name === 'samples'
                  ? [Number(value).toLocaleString(), pagesReportVitals.trend.samplesSeries]
                  : [formatP75(metric, Number(value)), String(name).toUpperCase()]}
              />
              <ReferenceLine yAxisId="value" y={good} stroke="var(--success)" strokeDasharray="4 4" />
              <ReferenceLine yAxisId="value" y={poor} stroke="var(--destructive)" strokeDasharray="4 4" />
              <Line yAxisId="value" dataKey="p50" name="p50" type="monotone" stroke="var(--chart-3)" strokeWidth={1.5} dot={false} connectNulls={false} />
              <Line yAxisId="value" dataKey="p75" name="p75" type="monotone" stroke="var(--chart-1)" strokeWidth={2.5} dot={false} connectNulls={false} />
              <Line yAxisId="value" dataKey="p95" name="p95" type="monotone" stroke="var(--chart-4)" strokeWidth={1.5} dot={false} connectNulls={false} />
              <Line yAxisId="samples" dataKey="samples" name="samples" stroke="transparent" dot={false} activeDot={false} />
            </LineChart>
          </ResponsiveContainer>
        </div>
        <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
          <span className="flex flex-wrap items-center gap-3"><span><i className="me-1 inline-block h-0.5 w-3 bg-chart-3 align-middle" />p50</span><span><i className="me-1 inline-block h-0.5 w-3 bg-chart-1 align-middle" />p75</span><span><i className="me-1 inline-block h-0.5 w-3 bg-chart-4 align-middle" />p95</span><span><span className="font-medium text-success">{pagesReportVitals.trend.good}</span> ≤ {formatP75(metric, good)} · <span className="font-medium text-destructive">{pagesReportVitals.trend.poor}</span> {'>'} {formatP75(metric, poor)}</span></span>
          <span>{pagesReportVitals.trend.samplesShown(points.reduce((sum, point) => sum + point.samples, 0).toLocaleString())}</span>
        </div>
        <ScreenReaderTable aria-label={pagesReportVitals.trend.tableLabel(pagesReportVitals.metrics[definition.key])}>
          <thead><tr><th>{pagesReportVitals.trend.date}</th><th>p50</th><th>p75</th><th>p95</th><th>{pagesReportVitals.trend.samples}</th></tr></thead>
          <tbody>{points.map((point) => <tr key={point.date}><th>{point.date}</th><td>{formatP75(metric, point.p50)}</td><td>{formatP75(metric, point.p75)}</td><td>{formatP75(metric, point.p95)}</td><td>{point.samples}</td></tr>)}</tbody>
        </ScreenReaderTable>
      </CardContent>
    </Card>
  )
}

export function VitalsPage({ siteId, dateRange, filters, toolbar }: VitalsPageProps) {
  const [dimension, setDimension] = useState<VitalsDimension>('page')
  const result = useVitals({ siteId, dateRange, filters, dimension })
  const totalSamples = result.data ? metrics.reduce((sum, metric) => sum + result.data.overall[metric.key].samples, 0) : 0
  const dimensionLabel = pagesReportVitals.breakdown.dimensions[dimension]

  return (
    <PageContainer>
      <PageHeader title={pagesReportVitals.title} description={pagesReportVitals.description} actions={toolbar} />
      {result.isPending ? <LoadingState /> : detailsGone(result.error) ? <DetailsGone detail={result.error?.detail} /> : result.isError ? (
        <Empty role="alert"><EmptyHeader><EmptyTitle>{pagesReportVitals.loadFailed}</EmptyTitle><EmptyDescription>{result.error.detail ?? pagesReportVitals.tryAgain}</EmptyDescription></EmptyHeader></Empty>
      ) : totalSamples === 0 ? (
        <FeatureEmptyState kind="vitals" />
      ) : result.data ? (
        <>
          <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-5">
            {metrics.map((metric) => <MetricCard key={metric.key} metric={metric.key} name={pagesReportVitals.metrics[metric.key]} short={metric.short} value={result.data.overall[metric.key]} />)}
          </div>
          <TrendChart timeseries={result.data.timeseries} />
          <Card aria-label={pagesReportVitals.breakdown.label[dimension]} role="region">
            <CardHeader className="flex flex-col items-start justify-between gap-3 sm:flex-row sm:items-center">
              <div><CardTitle>{pagesReportVitals.breakdown.title}</CardTitle><CardDescription>{pagesReportVitals.breakdown.description[dimension]}</CardDescription></div>
              <Tabs className="w-full sm:w-auto" value={dimension} onValueChange={(value) => setDimension(value as VitalsDimension)}>
                <TabsList aria-label={pagesReportVitals.breakdown.tabs} className="grid group-data-[orientation=horizontal]/tabs:h-auto w-full grid-cols-2 sm:inline-flex sm:w-auto">
                  {breakdownDimensions.map((item) => (
                    <TabsTrigger key={item} value={item}>{pagesReportVitals.breakdown.dimensions[item]}</TabsTrigger>
                  ))}
                </TabsList>
              </Tabs>
            </CardHeader>
            <CardContent>
              <Table aria-label={pagesReportVitals.breakdown.label[dimension]}>
                <TableHeader><TableRow><TableHead>{dimensionLabel}</TableHead>{metrics.map((metric) => <TableHead key={metric.key}>{metric.short} p75 <span className="sr-only">{pagesReportVitals.breakdown.andSamples}</span></TableHead>)}</TableRow></TableHeader>
                <TableBody>{result.data.breakdown.map((row) => <TableRow key={row.value}><TableCell className="max-w-72 truncate font-medium" title={row.value}><BreakdownValue dimension={dimension} value={row.value} /></TableCell>{metrics.map((metric) => <TableCell key={metric.key}><span className="tabular-nums">{formatP75(metric.key, row[metric.key].p75)}</span><span className="ms-2 text-xs text-muted-foreground">{pagesReportVitals.breakdown.samples(row[metric.key].samples)}</span></TableCell>)}</TableRow>)}</TableBody>
              </Table>
            </CardContent>
          </Card>
        </>
      ) : null}
    </PageContainer>
  )
}
