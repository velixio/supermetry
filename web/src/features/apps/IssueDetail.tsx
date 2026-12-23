import { useState } from 'react'

import { Link } from '@tanstack/react-router'
import { Area, AreaChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'

import { ErrorState } from '@/components/ErrorState'
import { InfoTip } from '@/components/InfoTip'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { fmt } from '@/lib/format'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'

import { AppFilters } from './AppFilters'
import { useAppIssue, useSetIssueStatus, useUpdateIssue, type AppIssueDetailData } from './api'
import { IssueActivity } from './IssueActivity'
import { IssueComments } from './IssueComments'
import { IssueEvents } from './IssueEvents'
import { IssueFeedback } from './IssueFeedback'
import { IssueMerge } from './IssueMerge'
import { IssueWorkflow } from './IssueWorkflow'
import { formatDay } from './format'
import type { AppSearch } from './search'
import { StatusBadge } from './IssuesTable'

// Breakdown keys in display order; their titles are in the catalogue under the same keys.
const DIMENSIONS = ['release', 'platform', 'os_version', 'arch', 'device_class', 'environment'] as const
// The Electron process (main, renderer, ...) is an event tag; it gets its own card instead of a generic tag card.
const PROCESS_KEY = 'tag:process'

function BarList({ title, rows }: { title: string; rows: AppIssueDetailData['breakdowns'][string] }) {
  const max = Math.max(...rows.map((row) => row.events), 1)
  return (
    <Card>
      <CardHeader><CardTitle className="text-base">{title}</CardTitle></CardHeader>
      <CardContent>
        <ol className="flex flex-col gap-2">
          {rows.map((row) => (
            <li key={row.value} className="relative flex justify-between gap-3 overflow-hidden rounded px-2 py-1 text-sm">
              <span aria-hidden className="absolute inset-y-0 inset-s-0 bg-chart-2/20" style={{ width: `${(row.events / max) * 100}%` }} />
              <span className="relative truncate">{row.value}</span>
              <span className="relative tabular-nums text-muted-foreground">{fmt.number(row.events)}</span>
            </li>
          ))}
        </ol>
      </CardContent>
    </Card>
  )
}

export function IssueDetail({ org, site, siteId, issueId, timezone, search, onSearch, canEdit }: {
  org: string; site: string; siteId: number; issueId: number; timezone: string; search: AppSearch; onSearch: (next: AppSearch) => void; canEdit: boolean
}) {
  const issue = useAppIssue(siteId, issueId, search, timezone)
  // While other filters load, or when the server refuses them, the issue stays on the page as it was last loaded:
  // taking it away would also throw away a comment that is being written.
  const [loadedSearch, setLoadedSearch] = useState(search)
  if (issue.data && loadedSearch !== search) setLoadedSearch(search)
  const lastLoaded = useAppIssue(siteId, issueId, loadedSearch, timezone, { enabled: false })
  const setStatus = useSetIssueStatus(siteId, issueId)
  const archive = useUpdateIssue(siteId, issueId)
  // At the same place in every state, so that the filters keep the focus while the page loads.
  const nav = (
    <div className="flex flex-wrap items-center justify-between gap-3">
      <Link className="text-sm font-medium underline" to="/app/$org/$site/issues" params={{ org, site }}>{t.detail.allIssues}</Link>
      <AppFilters siteId={siteId} timezone={timezone} search={search} onSearch={onSearch} />
    </div>
  )
  const data = issue.data ?? lastLoaded.data
  if (!data) {
    return (
      <PageContainer>
        <PageHeader title={t.detail.title} />
        {nav}
        {issue.isError
          ? <ErrorState level="page" detail={issue.error.message} onRetry={() => void issue.refetch()} />
          : <p role="status" className="text-sm text-muted-foreground">{t.detail.loading}</p>}
      </PageContainer>
    )
  }
  const closed = data.status === 'resolved' || data.status === 'ignored'
  const archived = data.status === 'archived'
  const act = (status: 'open' | 'resolved' | 'ignored', resolved_in_release?: string) => setStatus.mutate(resolved_in_release ? { status, resolved_in_release } : { status })
  const breakdowns = [
    ...DIMENSIONS.map((key) => [t.detail.dimensions[key], data.breakdowns[key]] as const),
    [t.detail.process, data.breakdowns[PROCESS_KEY]] as const,
    ...Object.keys(data.breakdowns).filter((key) => key.startsWith('tag:') && key !== PROCESS_KEY).sort().map((key) => [key.slice(4), data.breakdowns[key]] as const),
  ].filter(([, rows]) => rows && rows.length > 0)
  return (
    <PageContainer>
      <PageHeader
        title={data.title}
        description={
          <span className="flex flex-wrap items-center gap-2">
            <Badge variant="outline">{data.kind}</Badge>
            <StatusBadge status={data.status} />
            <span>{data.error_type}</span>
            <span>{t.detail.summary(fmt.number(data.event_count), formatDay(data.first_seen), formatDay(data.last_seen))}</span>
            {data.resolved_next ? <span>{t.detail.resolvedNext}</span> : null}
            {data.resolved_in_release ? <span>{t.detail.resolvedIn(data.resolved_in_release)}</span> : null}
          </span>
        }
        actions={canEdit ? (
          <div className="flex flex-wrap gap-2">
            {archived
              ? <Button variant="outline" onClick={() => archive.mutate({ archive: false })}>{t.detail.unarchive}</Button>
              : closed
                ? <Button variant="outline" onClick={() => act('open')}>{t.detail.reopen}</Button>
                : (
                  <>
                    <Button onClick={() => act('resolved')}>{t.detail.resolve}</Button>
                    <Button variant="outline" onClick={() => act('resolved', 'next')}>{t.detail.resolveNext}</Button>
                    <Button variant="outline" onClick={() => act('ignored')}>{t.detail.ignore}</Button>
                    <Button variant="outline" onClick={() => archive.mutate({ archive: true })}>{t.detail.archive}</Button>
                  </>
                )}
          </div>
        ) : undefined}
      />
      {nav}
      {setStatus.isError ? <p role="alert" className="text-sm text-destructive">{setStatus.error.message}</p> : null}
      {archive.isError ? <p role="alert" className="text-sm text-destructive">{archive.error.message}</p> : null}
      <IssueWorkflow siteId={siteId} issue={data} canEdit={canEdit} />
      {issue.isError
        ? <ErrorState level="page" detail={issue.error.message} onRetry={() => void issue.refetch()} />
        : !issue.data ? <p role="status" className="text-sm text-muted-foreground">{t.detail.loading}</p> : (
          <>
          <Card>
            <CardHeader><CardTitle>{t.detail.eventsPerDay} <InfoTip label={t.detail.aboutEventsPerDay}>{t.detail.eventsPerDayTip}</InfoTip></CardTitle></CardHeader>
            <CardContent>
              {data.series.length === 0 ? <p className="rounded-lg bg-muted/30 p-8 text-center text-sm text-muted-foreground">{t.detail.noEvents}</p> : (
                <div className="h-56" role="img" aria-label={t.detail.chartLabel}>
                  <ResponsiveContainer width="100%" height="100%">
                    <AreaChart accessibilityLayer data={data.series}>
                      <CartesianGrid vertical={false} strokeDasharray="3 3" />
                      <XAxis dataKey="day" tickLine={false} axisLine={false} minTickGap={24} />
                      <YAxis allowDecimals={false} tickLine={false} axisLine={false} width={36} />
                      <Tooltip />
                      <Area dataKey="events" name={t.detail.eventsSeries} fill="var(--chart-1)" stroke="var(--chart-1)" />
                    </AreaChart>
                  </ResponsiveContainer>
                </div>
              )}
            </CardContent>
          </Card>
          <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
            {breakdowns.map(([title, rows]) => <BarList key={title} title={title} rows={rows} />)}
          </div>
          </>
        )}
      {data.introduced_in ? (
        <p className="text-sm" data-testid="introduced-in">
          {t.detail.introduced.beforeRelease}<span className="font-medium">{data.introduced_in.release}</span>{t.detail.introduced.afterRelease}
          {data.introduced_in.deploy_at ? t.detail.deployed(formatDay(data.introduced_in.deploy_at)) : null}
        </p>
      ) : null}
      {(data.suspect_commits ?? []).length > 0 ? (
        <Card>
          <CardHeader><CardTitle>{t.detail.suspectCommits} <InfoTip label={t.detail.aboutSuspectCommits}>{t.detail.suspectCommitsTip}</InfoTip></CardTitle></CardHeader>
          <CardContent>
            <ul aria-label={t.detail.suspectCommits} className="space-y-2 text-sm">
              {(data.suspect_commits ?? []).map((c) => (
                <li key={c.repository + c.sha}>
                  <code>{c.sha.slice(0, 7)}</code> {c.message.split('\n')[0]}
                  <span className="text-muted-foreground"> · {c.author_name || t.detail.unknownAuthor} · {c.path}</span>
                </li>
              ))}
            </ul>
          </CardContent>
        </Card>
      ) : null}
      <IssueEvents key={JSON.stringify(search)} org={org} site={site} siteId={siteId} issueId={issueId} timezone={timezone} search={search} />
      <IssueFeedback siteId={siteId} issueId={issueId} />
      <IssueMerge siteId={siteId} issueId={issueId} canEdit={canEdit} />
      <IssueComments siteId={siteId} issueId={issueId} canEdit={canEdit} />
      <IssueActivity siteId={siteId} issueId={issueId} />
    </PageContainer>
  )
}
