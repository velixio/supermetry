import { Link } from '@tanstack/react-router'
import { Bar, CartesianGrid, ComposedChart, Line, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'

import { ErrorState } from '@/components/ErrorState'
import { InfoTip } from '@/components/InfoTip'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { OtherZone } from '@/components/TimesIn'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { fmt } from '@/lib/format'
import { appsCore } from '@/messages/appsCore'

import { AppEmptyState } from './AppEmptyState'
import { AppFilters } from './AppFilters'
import { AvailableFrom } from './AvailableFrom'
import { useAppDeploys, useAppIssues, useAppOverview, useAppPlatforms } from './api'
import { DeployList, deployMarkers, deployReferenceLines } from './DeployMarkers'
import { chartTick, dayAxis, formatDay, formatRate, tooltipStyles } from './format'
import { IssueRowsTable } from './IssuesTable'
import { dailyDot, ReleaseHealth } from './ReleaseHealth'
import { useActiveUsers } from './product/api'
import { hasAppFilters, type AppSearch } from './search'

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

export function AppOverview({ org, site, siteId, timezone, search, onSearch }: {
  org: string; site: string; siteId: number; timezone: string; search: AppSearch; onSearch: (next: AppSearch) => void
}) {
  const t = appsCore.overview
  const overview = useAppOverview(siteId, search, timezone)
  const platforms = useAppPlatforms(siteId, search, timezone)
  const active = useActiveUsers(siteId, search, timezone)
  const deploys = useAppDeploys(siteId, search, timezone)
  const top = useAppIssues(siteId, search, timezone, { status: 'open', limit: 10 })
  const header = <><PageHeader title={t.title} description={t.description} actions={<AppFilters siteId={siteId} timezone={timezone} search={search} onSearch={onSearch} />} /><OtherZone timeZone={timezone} /><AvailableFrom day={overview.data?.data_available_from} /></>
  if (overview.isPending) return <PageContainer>{header}<p role="status" className="text-sm text-muted-foreground">{t.loading}</p></PageContainer>
  if (overview.isError) return <PageContainer>{header}<ErrorState level="page" detail={overview.error.message} error={overview.error} onRetry={() => void overview.refetch()} /></PageContainer>
  const data = overview.data
  // A healthy app can send sessions (release health) and no error events at all: that is
  // a 100% crash-free app, not an app that was never set up.
  if (data.events === 0 && !(data.sessions > 0) && !hasAppFilters(search)) return <AppEmptyState org={org} site={site} />
  const sessions = data.crash_free_sessions
  const deployRows = deploys.data?.deploys ?? []
  // These reads only add tiles, markers and a card; without this line a failed one would look like missing data.
  const partError = (active.error ?? deploys.error ?? platforms.error)?.message
  const markers = deployMarkers(deployRows, timezone, data.series.map((point) => point.day))
  return (
    <PageContainer>
      {header}
      {partError ? <p role="alert" className="text-sm text-destructive">{partError}</p> : null}
      <div className="grid grid-cols-2 gap-4 md:grid-cols-3 xl:grid-cols-4 2xl:grid-cols-8" aria-label={t.keyFigures}>
        <Tile label={t.crashFreeUsers}>{formatRate(data.crash_free_users)}</Tile>
        <Tile label={t.crashFreeSessions}>
          {sessions === null ? <span title={t.sessionsHint}>{t.notAvailable}</span> : formatRate(sessions)}
        </Tile>
        {active.data?.series ? <Tile label={t.dauLatestDay}>{fmt.number(active.data.series.at(-1)?.dau ?? 0)}</Tile> : null}
        {active.data?.series ? <Tile label={t.mau}>{fmt.number(active.data.series.at(-1)?.mau ?? 0)}</Tile> : null}
        <Tile label={t.events}>{fmt.number(data.events)}</Tile>
        <Tile label={t.crashes}>{fmt.number(data.crashes)}</Tile>
        <Tile label={t.newIssues}>{fmt.number(data.new_issues)}</Tile>
        <Tile label={t.regressedIssues}>{fmt.number(data.regressed_issues)}</Tile>
      </div>
      {data.sessions > 0 || search.release ? <ReleaseHealth data={data} /> : null}
      <Card>
        <CardHeader><CardTitle>{t.eventsAndCrashes} <InfoTip label={t.aboutEventsAndCrashes}>{t.eventsAndCrashesTip}</InfoTip></CardTitle></CardHeader>
        <CardContent>
          {data.series.length === 0 ? <p className="rounded-lg bg-muted/30 p-8 text-center text-sm text-muted-foreground">{t.noEvents}</p> : (
            <div dir="ltr" className="h-64" role="img" aria-label={t.chartLabel}>
              <ResponsiveContainer width="100%" height="100%">
                <ComposedChart accessibilityLayer data={data.series}>
                  <CartesianGrid yAxisId="count" vertical={false} stroke="var(--border)" strokeDasharray="3 3" />
                  <XAxis dataKey="day" {...dayAxis} />
                  <YAxis tick={chartTick} yAxisId="count" allowDecimals={false} tickLine={false} axisLine={false} width={40} />
                  <YAxis tick={chartTick} yAxisId="rate" orientation="right" domain={[0, 1]} tickFormatter={(value: number) => `${Math.round(value * 100)}%`} tickLine={false} axisLine={false} width={44} />
                  <Tooltip labelFormatter={formatDay} {...tooltipStyles} formatter={(value, _name, item) => item.dataKey === 'crash_free_users' ? formatRate(typeof value === 'number' ? value : null) : value} />
                  <Bar yAxisId="count" dataKey="events" name={t.events} fill="var(--chart-2)" />
                  <Bar yAxisId="count" dataKey="crashes" name={t.crashes} fill="var(--chart-1)" />
                  <Line yAxisId="rate" dataKey="crash_free_users" name={t.crashFreeUsers} stroke="var(--chart-3)" dot={dailyDot} isAnimationActive={false} />
                  {deployReferenceLines(markers, 'count')}
                </ComposedChart>
              </ResponsiveContainer>
            </div>
          )}
          <DeployList deploys={deployRows} timezone={timezone} />
        </CardContent>
      </Card>
      {platforms.data && platforms.data.platforms.length > 0 ? (
        <Card>
          <CardHeader><CardTitle>{t.platforms} <InfoTip label={t.aboutPlatforms}>{t.platformsTip}</InfoTip></CardTitle></CardHeader>
          <CardContent>
            <Table aria-label={t.platforms}>
              <TableHeader><TableRow><TableHead>{t.platform}</TableHead><TableHead className="text-end">{t.events}</TableHead><TableHead className="text-end">{t.crashes}</TableHead><TableHead className="text-end">{t.crashFreeUsers}</TableHead><TableHead className="text-end">{t.crashFreeSessions}</TableHead><TableHead className="text-end">{t.symbolicated}</TableHead><TableHead className="text-end">{t.unsymbolicated}</TableHead></TableRow></TableHeader>
              <TableBody>
                {platforms.data.platforms.map((p) => (
                  <TableRow key={p.platform}>
                    <TableCell className="font-medium">{p.platform || t.unknownPlatform}</TableCell>
                    <TableCell className="text-end tabular-nums">{fmt.number(p.events)}</TableCell>
                    <TableCell className="text-end tabular-nums">{fmt.number(p.crashes)}</TableCell>
                    <TableCell className="text-end tabular-nums">{formatRate(p.crash_free_users)}</TableCell>
                    <TableCell className="text-end tabular-nums">{formatRate(p.crash_free_sessions)}</TableCell>
                    <TableCell className="text-end tabular-nums">{fmt.number(p.symbolicated)}</TableCell>
                    <TableCell className="text-end tabular-nums">{fmt.number(p.missing)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      ) : null}
      <Card>
        <CardHeader className="flex-row items-start justify-between gap-4">
          <div><CardTitle>{t.topIssues} <InfoTip label={t.aboutTopIssues}>{t.topIssuesTip}</InfoTip></CardTitle></div>
          <Link className="text-sm font-medium underline" to="/app/$org/$site/issues" params={{ org, site }} search={{ ...search }}>{t.allIssues}</Link>
        </CardHeader>
        <CardContent>
          {top.isPending ? <p role="status" className="text-sm text-muted-foreground">{t.loadingIssues}</p> : null}
          {top.isError ? <p role="alert" className="text-sm text-destructive">{top.error.message}</p> : null}
          {top.data ? <IssueRowsTable timezone={timezone} org={org} site={site} issues={top.data.issues} search={search} /> : null}
        </CardContent>
      </Card>
    </PageContainer>
  )
}
