import { Link } from '@tanstack/react-router'
import { CartesianGrid, Line, LineChart, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'

import { ErrorState } from '@/components/ErrorState'
import { InfoTip } from '@/components/InfoTip'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { OtherZone } from '@/components/TimesIn'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { fmt } from '@/lib/format'
import { appsMorePerformance as t } from '@/messages/appsMorePerformance'

import { AppFilters } from '../AppFilters'
import { AvailableFrom } from '../AvailableFrom'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '../CardTable'
import { CutText } from '../CutText'
import { chartTick, dayAxis, formatDay, formatMs, formatRate, tooltipStyles, timeInZone } from '../format'
import { ReleaseName } from '../ReleaseName'
import type { AppSearch } from '../search'
import { useTransaction, type SpanGroupData } from './api'

export function SpanGroupsTable({ groups, label }: { groups: SpanGroupData[]; label: string }) {
  return (
    <Table aria-label={label}>
      <TableHeader>
        <TableRow>
          <TableHead>{t.common.op}</TableHead><TableHead>{t.transaction.description}</TableHead>
          <TableHead className="text-end">{t.transaction.totalTime}</TableHead><TableHead className="text-end">{t.transaction.avg}</TableHead><TableHead className="text-end">p95</TableHead>
          <TableHead className="text-end">{t.common.count}</TableHead><TableHead className="text-end">{t.common.errorRate}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {groups.map((group) => (
          <TableRow key={`${group.op}|${group.description}`}>
            <TableCell label={t.common.op} className="text-muted-foreground">{group.op || t.common.notAvailable}</TableCell>
            <TableCell label={t.transaction.description} className="max-w-64 min-w-40 font-mono text-xs sm:max-w-96"><CutText text={group.description || t.common.notAvailable} /></TableCell>
            <TableCell label={t.transaction.totalTime} className="text-end tabular-nums">{formatMs(group.total_ms)}</TableCell>
            <TableCell label={t.transaction.avg} className="text-end tabular-nums">{formatMs(group.avg_ms)}</TableCell>
            <TableCell label="p95" className="text-end tabular-nums">{formatMs(group.p95_ms)}</TableCell>
            <TableCell label={t.common.count} className="text-end tabular-nums">{fmt.number(group.count)}</TableCell>
            <TableCell label={t.common.errorRate} className="text-end tabular-nums">{formatRate(group.error_rate)}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

/** One transaction: p50 and p95 per day, where its time goes (span groups) and the slowest traces. */
export function TransactionDetail({ org, site, siteId, name, timezone, search, onSearch }: {
  org: string; site: string; siteId: number; name: string; timezone: string; search: AppSearch; onSearch: (next: AppSearch) => void
}) {
  const detail = useTransaction(siteId, name, search, timezone)
  const header = <><PageHeader titleIsData title={name} description={t.transaction.pageDescription} actions={<AppFilters siteId={siteId} timezone={timezone} search={search} onSearch={onSearch} hidePlatform />} /><AvailableFrom day={detail.data?.data_available_from} /></>
  const back = <Link className="text-sm font-medium underline" to="/app/$org/$site/performance" params={{ org, site }} search={{ period: search.period }}>{t.common.backToPerformance}</Link>
  if (detail.isPending) return <PageContainer>{header}{back}<p role="status" className="text-sm text-muted-foreground">{t.transaction.loading}</p></PageContainer>
  if (detail.isError) return <PageContainer>{header}{back}<ErrorState level="page" detail={detail.error.message} error={detail.error} onRetry={() => void detail.refetch()} /></PageContainer>
  const data = detail.data
  return (
    <PageContainer>
      {header}
      {back}
      <OtherZone timeZone={timezone} />
      <div className="grid grid-cols-2 gap-4 md:grid-cols-4" aria-label={t.common.keyFigures}>
        <Figure label="p50">{formatMs(data.summary.p50_ms)}</Figure>
        <Figure label="p95">{formatMs(data.summary.p95_ms)}</Figure>
        <Figure label={t.common.count}>{fmt.number(data.summary.count)}</Figure>
        <Figure label={t.common.errorRate}>{formatRate(data.summary.error_rate)}</Figure>
      </div>
      <Card>
        <CardHeader><CardTitle>{t.transaction.latency} <InfoTip label={t.transaction.aboutLatency}>{t.transaction.latencyTip}</InfoTip></CardTitle></CardHeader>
        <CardContent>
          {data.series.length === 0 ? <p className="rounded-lg bg-muted/30 p-8 text-center text-sm text-muted-foreground">{t.transaction.noSamples}</p> : (
            <div dir="ltr" className="h-64" role="img" aria-label={t.transaction.latencyChart}>
              <ResponsiveContainer width="100%" height="100%">
                <LineChart accessibilityLayer data={data.series}>
                  <CartesianGrid vertical={false} stroke="var(--border)" strokeDasharray="3 3" />
                  <XAxis dataKey="date" {...dayAxis} />
                  <YAxis tick={chartTick} tickLine={false} axisLine={false} width={48} unit=" ms" />
                  <Tooltip labelFormatter={formatDay} {...tooltipStyles} />
                  <Line dataKey="p50_ms" name="p50" stroke="var(--chart-2)" dot={false} connectNulls />
                  <Line dataKey="p95_ms" name="p95" stroke="var(--chart-1)" dot={false} connectNulls />
                </LineChart>
              </ResponsiveContainer>
            </div>
          )}
        </CardContent>
      </Card>
      {data.app_start.length > 0 ? (
        <Card>
          <CardHeader><CardTitle>{t.common.appStart}</CardTitle></CardHeader>
          <CardContent>
            <ul className="flex flex-wrap gap-6 text-sm" aria-label={t.common.appStart}>
              {data.app_start.map((start) => <li key={start.type}><span className="capitalize">{start.type}</span>{t.transaction.appStartAfterType(formatMs(start.p50_ms), formatMs(start.p95_ms), fmt.number(start.count))}</li>)}
            </ul>
          </CardContent>
        </Card>
      ) : null}
      <Card>
        <CardHeader><CardTitle>{t.transaction.spanBreakdown} <InfoTip label={t.transaction.aboutSpanBreakdown}>{t.transaction.spanBreakdownTip}</InfoTip></CardTitle></CardHeader>
        <CardContent>
          {data.span_groups.length === 0 ? <p className="text-sm text-muted-foreground">{t.transaction.noChildSpans}</p> : <SpanGroupsTable groups={data.span_groups} label={t.transaction.spanGroups} />}
        </CardContent>
      </Card>
      <Card>
        <CardHeader><CardTitle>{t.transaction.slowest}</CardTitle><CardDescription>{t.transaction.slowestDescription}</CardDescription></CardHeader>
        <CardContent>
          {data.slowest.length === 0 ? <p className="text-sm text-muted-foreground">{t.transaction.noSlowest}</p> : (
            <Table aria-label={t.transaction.slowest}>
              <TableHeader><TableRow><TableHead>{t.transaction.trace}</TableHead><TableHead>{t.transaction.started}</TableHead><TableHead>{t.transaction.release}</TableHead><TableHead className="text-end">{t.transaction.duration}</TableHead></TableRow></TableHeader>
              <TableBody>
                {data.slowest.map((sample) => (
                  <TableRow key={`${sample.trace_id}|${sample.start}`}>
                    <TableCell className="font-mono text-xs"><Link className="underline" to="/app/$org/$site/traces/$trace" params={{ org, site, trace: sample.trace_id }}>{sample.trace_id.slice(0, 12)}…</Link></TableCell>
                    <TableCell label={t.transaction.started}>{timeInZone(sample.start, timezone)}</TableCell>
                    <TableCell label={t.transaction.release}>{sample.release ? <ReleaseName name={sample.release} /> : t.common.notAvailable}</TableCell>
                    <TableCell label={t.transaction.duration} className="text-end tabular-nums">{formatMs(sample.duration_ms)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>
    </PageContainer>
  )
}

function Figure({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <Card>
      <CardHeader>
        <CardDescription>{label}</CardDescription>
        <CardTitle className="text-2xl tabular-nums">{children}</CardTitle>
      </CardHeader>
    </Card>
  )
}
