import { Link } from '@tanstack/react-router'
import { CartesianGrid, Line, LineChart, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'

import { ErrorState } from '@/components/ErrorState'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { OtherZone } from '@/components/TimesIn'
import { Badge } from '@/components/ui/badge'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { fmt } from '@/lib/format'
import { appsMoreReleases as t } from '@/messages/appsMoreReleases'

import { AppFilters } from './AppFilters'
import { AvailableFrom } from './AvailableFrom'
import { useAppRelease, type AppReleaseDetailData } from './api'
import { DeployList, deployMarkers, deployReferenceLines } from './DeployMarkers'
import { formatDay, formatRate, tooltipStyles } from './format'
import { appSearchInput, type AppSearch } from './search'

export function ReleaseIssueList({ org, site, title, description, issues, empty }: {
  org: string; site: string; title: string; description: string; issues: AppReleaseDetailData['new_issues']; empty: string
}) {
  return (
    <Card>
      <CardHeader><CardTitle className="leading-snug wrap-anywhere">{title}</CardTitle><CardDescription className="wrap-anywhere">{description}</CardDescription></CardHeader>
      <CardContent>
        {issues.length === 0 ? <p className="text-sm text-muted-foreground">{empty}</p> : (
          <ul className="flex flex-col gap-1 text-sm" aria-label={title}>
            {issues.map((issue) => (
              <li key={issue.id} className="flex items-baseline justify-between gap-3">
                <Link className="min-w-0 wrap-anywhere underline" to="/app/$org/$site/issues/$issue" params={{ org, site, issue: String(issue.id) }}>{issue.title}</Link>
                <span className="tabular-nums text-muted-foreground">{fmt.number(issue.events)}</span>
              </li>
            ))}
          </ul>
        )}
      </CardContent>
    </Card>
  )
}

export function RolloutChart({ data, timezone }: { data: AppReleaseDetailData; timezone: string }) {
  const markers = deployMarkers(data.deploys, timezone, data.rollout.map((point) => point.day))
  if (data.rollout.length === 0) return <p className="rounded-lg bg-muted/30 p-8 text-center text-sm text-muted-foreground">{t.detail.noSessions}</p>
  return (
    <>
      <div dir="ltr" className="h-64" role="img" aria-label={t.detail.rolloutChart}>
        <ResponsiveContainer width="100%" height="100%">
          <LineChart accessibilityLayer data={data.rollout}>
            <CartesianGrid vertical={false} stroke="var(--border)" strokeDasharray="3 3" />
            <XAxis tickFormatter={formatDay} dataKey="day" tickLine={false} axisLine={false} minTickGap={24} />
            <YAxis domain={[0, 1]} tickFormatter={(value: number) => `${Math.round(value * 100)}%`} tickLine={false} axisLine={false} width={44} />
            <Tooltip labelFormatter={formatDay} {...tooltipStyles} formatter={(value) => formatRate(typeof value === 'number' ? value : null)} />
            <Line dataKey="adoption" name={t.common.adoption} stroke="var(--chart-2)" dot={false} connectNulls />
            <Line dataKey="crash_free_sessions" name={t.common.crashFreeSessions} stroke="var(--chart-3)" dot={false} connectNulls />
            {deployReferenceLines(markers)}
          </LineChart>
        </ResponsiveContainer>
      </div>
      <DeployList deploys={data.deploys} timezone={timezone} />
    </>
  )
}

function Stat({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <Card>
      <CardHeader><CardDescription>{label}</CardDescription><CardTitle className="text-2xl tabular-nums">{children}</CardTitle></CardHeader>
    </Card>
  )
}

export function ReleaseDetail({ org, site, siteId, timezone, search, release, onSearch }: {
  org: string; site: string; siteId: number; timezone: string; search: AppSearch; release: string; onSearch: (next: AppSearch) => void
}) {
  const detail = useAppRelease(siteId, release, search, timezone)
  const back = <Link className="text-sm underline" to="/app/$org/$site/releases" params={{ org, site }} search={appSearchInput({ ...search, release: undefined })}>{t.common.allReleases}</Link>
  // At the same place in every state: after a filter that fails, the filters are the way out.
  const actions = <>{back}<AppFilters siteId={siteId} timezone={timezone} search={search} onSearch={onSearch} /></>
  if (detail.isPending) return <PageContainer><PageHeader titleIsData title={release} actions={actions} /><AvailableFrom /><p role="status" className="text-sm text-muted-foreground">{t.detail.loading}</p></PageContainer>
  if (detail.isError) return <PageContainer><PageHeader titleIsData title={release} actions={actions} /><ErrorState level="page" detail={detail.error.message} error={detail.error} onRetry={() => void detail.refetch()} /></PageContainer>
  const data = detail.data
  const fromEvents = data.health_source === 'events'
  const note = fromEvents ? <span className="block text-xs font-normal text-muted-foreground">{t.common.eventsNote}</span> : null
  const health = data.health
  return (
    <PageContainer>
      <PageHeader titleIsData title={release} description={<span>{data.created ? t.detail.created(fmt.date(data.created, timezone)) : t.detail.eventsOnly}</span>} actions={actions} />
      <OtherZone timeZone={timezone} />
      <AvailableFrom day={data.data_available_from} />
      <div className="flex flex-wrap items-center gap-2 text-sm">
        <Badge variant={data.status === 'archived' ? 'secondary' : 'outline'}>{t.detail.status[data.status]}</Badge>
        {data.ref ? <span className="wrap-anywhere text-muted-foreground">{t.detail.ref} <span className="font-mono">{data.ref}</span></span> : null}
        <span className="text-muted-foreground">{data.commit_count === 0 ? t.detail.noCommits : t.detail.commits(data.commit_count, fmt.number(data.commit_count))}</span>
      </div>
      <div className="grid grid-cols-2 gap-4 md:grid-cols-4" aria-label={t.detail.figures}>
        <Stat label={t.common.adoption}>{formatRate(health.adoption)}</Stat>
        <Stat label={t.common.crashFreeSessions}>{formatRate(health.crash_free_sessions)}{note}</Stat>
        <Stat label={t.common.crashFreeUsers}>{formatRate(health.crash_free_users)}{note}</Stat>
        <Stat label={t.common.sessions}>{fmt.number(health.sessions)}</Stat>
      </div>
      <Card>
        <CardHeader><CardTitle>{t.detail.rollout}</CardTitle><CardDescription>{fromEvents ? t.detail.rolloutDescriptionFromEvents : t.detail.rolloutDescription}</CardDescription></CardHeader>
        <CardContent><RolloutChart data={data} timezone={timezone} /></CardContent>
      </Card>
      <div className="grid gap-4 lg:grid-cols-2">
        <ReleaseIssueList org={org} site={site} title={t.common.newIssues} description={t.detail.newIssuesDescription} issues={data.new_issues} empty={t.detail.newIssuesEmpty} />
        <ReleaseIssueList org={org} site={site} title={t.detail.regressedIssues} description={t.detail.regressedDescription} issues={data.regressed_issues} empty={t.detail.regressedEmpty} />
      </div>
    </PageContainer>
  )
}
