import { Link } from '@tanstack/react-router'

import { ErrorState } from '@/components/ErrorState'
import { InfoTip } from '@/components/InfoTip'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { fmt } from '@/lib/format'
import { appsMorePerformance as t } from '@/messages/appsMorePerformance'
import { dataErrors } from '@/messages/dataErrors'

import { AppFilters } from '../AppFilters'
import { AvailableFrom } from '../AvailableFrom'
import { formatMs, formatRate } from '../format'
import type { AppSearch } from '../search'
import { useNetworkFailures, usePerformanceOverview, useTransactions } from './api'
import { RegressionsCard } from './RegressionsCard'
import { SpanGroupsTable } from './TransactionDetail'
import { TransactionsTable } from './TransactionsTable'

function Tile({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <Card>
      <CardHeader>
        <CardDescription>{label}</CardDescription>
        <CardTitle className="text-2xl tabular-nums">{children}</CardTitle>
      </CardHeader>
    </Card>
  )
}

const vital = (value: number | undefined, unit = 'ms') => (value === undefined ? t.common.notAvailable : unit === '' ? value.toFixed(3) : `${Math.round(value)} ${unit}`)

/** Performance landing page: totals, slowest and failing transactions, app start, network failures and regressions. */
export function PerformanceOverview({ org, site, siteId, timezone, search, onSearch }: {
  org: string; site: string; siteId: number; timezone: string; search: AppSearch; onSearch: (next: AppSearch) => void
}) {
  const overview = usePerformanceOverview(siteId, search, timezone)
  const network = useNetworkFailures(siteId, search, timezone)
  const transactions = useTransactions(siteId, search, timezone)
  const header = <><PageHeader title={t.overview.title} description={t.overview.description} actions={<AppFilters siteId={siteId} timezone={timezone} search={search} onSearch={onSearch} />} /><AvailableFrom day={overview.data?.data_available_from} /></>
  if (overview.isPending) return <PageContainer>{header}<p role="status" className="text-sm text-muted-foreground">{t.overview.loading}</p></PageContainer>
  if (overview.isError) return <PageContainer>{header}<ErrorState level="page" detail={overview.error.message} error={overview.error} onRetry={() => void overview.refetch()} /></PageContainer>
  const data = overview.data
  if (data.transactions === 0) {
    return (
      <PageContainer>
        {header}
        <div className="rounded-lg bg-muted/30 p-8 text-center text-sm text-muted-foreground">
          <p>{t.overview.empty}</p>
          <p className="mt-1">{t.overview.setup.beforeOption}<code>tracesSampleRate</code>{t.overview.setup.afterOption} <Link className="font-medium text-foreground underline" to="/app/$org/$site/settings/installation" params={{ org, site }}>{t.overview.setupLink}</Link></p>
        </div>
      </PageContainer>
    )
  }
  const link = data.vitals_link
  return (
    <PageContainer>
      {header}
      <div className="grid grid-cols-2 gap-4 md:grid-cols-4" aria-label={t.common.keyFigures}>
        <Tile label={t.common.transactions}>{fmt.number(data.transactions)}</Tile>
        <Tile label="p50">{formatMs(data.p50_ms)}</Tile>
        <Tile label="p95">{formatMs(data.p95_ms)}</Tile>
        <Tile label={t.common.errorRate}>{formatRate(data.error_rate)}</Tile>
      </div>
      {link ? (
        <Card>
          <CardHeader><CardTitle>{t.overview.webVitals} <InfoTip label={t.overview.aboutWebVitals}>{t.overview.webVitalsTip}</InfoTip></CardTitle></CardHeader>
          <CardContent className="flex flex-wrap items-center gap-6 text-sm">
            {link.data_available_from ? <p className="text-muted-foreground">{dataErrors.common.rawRange(fmt.date(link.data_available_from, 'UTC'))}</p> : <>
              <span>LCP {vital(link.lcp_p75)}</span>
              <span>INP {vital(link.inp_p75)}</span>
              <span>CLS {vital(link.cls_p75, '')}</span>
            </>}
            <Link className="font-medium underline" to="/app/$org/$site/vitals" params={{ org, site: String(link.site_id) }} search={{ period: search.period } as never}>{t.overview.openWebVitals}</Link>
          </CardContent>
        </Card>
      ) : null}
      {data.app_start.length > 0 ? (
        <Card>
          <CardHeader><CardTitle>{t.common.appStart}</CardTitle></CardHeader>
          <CardContent>
            <ul className="flex flex-wrap gap-6 text-sm" aria-label={t.common.appStart}>
              {data.app_start.map((start) => <li key={start.type}><span className="capitalize">{start.type}</span>{t.overview.appStartAfterType(formatMs(start.p50_ms), formatMs(start.p95_ms))}</li>)}
            </ul>
          </CardContent>
        </Card>
      ) : null}
      <Card>
        <CardHeader><CardTitle>{t.common.transactions} <InfoTip label={t.overview.aboutTransactions}>{t.overview.transactionsTip}</InfoTip></CardTitle></CardHeader>
        <CardContent>
          {transactions.isError ? <ErrorState level="page" detail={transactions.error.message} error={transactions.error} onRetry={() => void transactions.refetch()} /> : null}
          <TransactionsTable org={org} site={site} rows={transactions.data?.transactions ?? data.slowest} search={search} />
        </CardContent>
      </Card>
      {data.most_failing.length > 0 ? (
        <Card>
          <CardHeader><CardTitle>{t.overview.mostFailing}</CardTitle><CardDescription>{t.overview.mostFailingDescription}</CardDescription></CardHeader>
          <CardContent><TransactionsTable org={org} site={site} rows={data.most_failing} search={search} label={t.overview.mostFailing} /></CardContent>
        </Card>
      ) : null}
      {network.isError ? <ErrorState level="page" detail={network.error.message} error={network.error} onRetry={() => void network.refetch()} /> : null}
      {network.data && network.data.failures.length > 0 ? (
        <Card>
          <CardHeader><CardTitle>{t.overview.networkFailures} <InfoTip label={t.overview.aboutNetworkFailures}>{t.overview.networkFailuresTip}</InfoTip></CardTitle></CardHeader>
          <CardContent><SpanGroupsTable groups={network.data.failures} label={t.overview.networkFailures} /></CardContent>
        </Card>
      ) : null}
      <RegressionsCard org={org} site={site} siteId={siteId} timezone={timezone} search={search} />
    </PageContainer>
  )
}
