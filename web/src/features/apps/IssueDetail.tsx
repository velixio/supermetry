import { useState } from 'react'

import { Link } from '@tanstack/react-router'
import { Area, AreaChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'

import { ErrorState } from '@/components/ErrorState'
import { InfoTip } from '@/components/InfoTip'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { OtherZone } from '@/components/TimesIn'
import { Badge } from '@/components/ui/badge'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { fmt } from '@/lib/format'
import { appsCore } from '@/messages/appsCore'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'
import { ui } from '@/messages/ui'

import { AppFilters } from './AppFilters'
import { AvailableFrom } from './AvailableFrom'
import { useAppIssue, useIssueBreakdowns, useSetIssueStatus, useUpdateIssue, type AppIssueBreakdowns } from './api'
import { IssueActions } from './IssueActions'
import { IssueActivity } from './IssueActivity'
import { IssueComments } from './IssueComments'
import type { EventOrder } from './api'
import { IssueEvents } from './IssueEvents'
import { IssueFeedback } from './IssueFeedback'
import { IssueMerge } from './IssueMerge'
import { IssueWorkflow } from './IssueWorkflow'
import { formatDay, tooltipStyles } from './format'
import type { AppSearch } from './search'
import { issueKindLabel } from './labels'
import { StatusBadge } from './IssuesTable'

// Breakdown keys in display order; their titles are in the catalogue under the same keys.
const DIMENSIONS = ['release', 'platform', 'os_version', 'arch', 'device_class', 'environment'] as const
// The Electron process (main, renderer, ...) is an event tag; it gets its own card instead of a generic tag card.
const PROCESS_KEY = 'tag:process'

function BarList({ title, rows }: { title: string; rows: AppIssueBreakdowns['breakdowns'][string] }) {
  const max = Math.max(...rows.map((row) => row.events), 1)
  return (
    <Card>
      <CardHeader><CardTitle className="text-base">{title}</CardTitle></CardHeader>
      <CardContent>
        <ol className="flex flex-col gap-2">
          {rows.map((row) => (
            <li key={row.value} className="relative flex justify-between gap-3 overflow-hidden rounded px-2 py-1 text-sm">
              <span aria-hidden className="absolute inset-y-0 inset-s-0 bg-chart-2/20" style={{ width: `${(row.events / max) * 100}%` }} />
              <span className="relative min-w-0 wrap-anywhere">{row.value}</span>
              <span className="relative tabular-nums text-muted-foreground">{fmt.number(row.events)}</span>
            </li>
          ))}
        </ol>
      </CardContent>
    </Card>
  )
}

function BreakdownCards({ breakdowns: rows }: AppIssueBreakdowns) {
  const tags = Object.keys(rows).filter((key) => key.startsWith('tag:') && key !== PROCESS_KEY).sort()
  const dimensions = [
    ...DIMENSIONS.map((key) => [key, t.detail.dimensions[key]] as const),
    [PROCESS_KEY, t.detail.process] as const,
    ...tags.map((key) => [key, key.slice(4)] as const),
  ]
  return dimensions.map(([key, title]) => rows[key]?.length ? <BarList key={key} title={title} rows={rows[key]} /> : null)
}

function Breakdowns({ rows, loading, error, onRetry }: { rows?: AppIssueBreakdowns['breakdowns']; loading: boolean; error: Error | null; onRetry: () => void }) {
  const shown = error ? undefined : rows
  if (shown && !Object.values(shown).some((list) => list.length > 0)) return null
  return (
    // One heading in every state: after a retry the focus is there.
    <section aria-labelledby="issue-tags" aria-busy={loading} className="space-y-3">
      <h2 id="issue-tags" className="text-sm font-medium">{appsCore.event.tags}</h2>
      {shown ? <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3"><BreakdownCards breakdowns={shown} /></div>
        : error && !loading ? <ErrorState detail={error.message} onRetry={onRetry} />
          : <><p role="status" className="sr-only">{ui.segments.loading}</p><Skeleton className="h-36 motion-reduce:animate-none" /></>}
    </section>
  )
}

export function IssueDetail({ org, site, siteId, issueId, timezone, search, onSearch, canEdit, eventOrder, onEventOrder }: {
  eventOrder?: EventOrder; onEventOrder?: (order: EventOrder) => void
  org: string; site: string; siteId: number; issueId: number; timezone: string; search: AppSearch; onSearch: (next: AppSearch) => void; canEdit: boolean
}) {
  const issue = useAppIssue(siteId, issueId, search, timezone)
  // An older server ignores the parameter and sends them with the issue. A complete answer always has some keys.
  const inline = issue.data && Object.keys(issue.data.breakdowns).length > 0 ? issue.data.breakdowns : undefined
  const cards = useIssueBreakdowns(siteId, issueId, search, timezone, issue.isSuccess && !inline)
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
  const facts = (
    <span className="flex flex-wrap items-center gap-2">
      <Badge variant="outline">{issueKindLabel(data.kind)}</Badge>
      <StatusBadge status={data.status} />
      <span>{data.error_type}</span>
      <span>{t.detail.summary(data.event_count, fmt.date(data.first_seen, timezone), fmt.date(data.last_seen, timezone))}</span>
      {data.resolved_next ? <span>{t.detail.resolvedNext}</span> : null}
      {data.resolved_in_release ? <span className="min-w-0 whitespace-normal wrap-anywhere">{t.detail.resolvedIn(data.resolved_in_release)}</span> : null}
    </span>
  )
  return (
    <PageContainer>
      <PageHeader
        title={data.title}
        titleIsData
        description={facts}
        actions={canEdit ? (
          <IssueActions
            status={data.status}
            onStatus={(change, options) => setStatus.mutate(change, options)}
            onArchive={(value, options) => archive.mutate({ archive: value }, options)}
          />
        ) : undefined}
      />
      {/* The header has no room for them on a phone. */}
      <div className="text-sm wrap-anywhere text-muted-foreground md:hidden">{facts}</div>
      <OtherZone timeZone={timezone} />
      {nav}
      {setStatus.isError ? <p role="alert" className="text-sm text-destructive">{setStatus.error.message}</p> : null}
      {archive.isError ? <p role="alert" className="text-sm text-destructive">{archive.error.message}</p> : null}
      <IssueWorkflow siteId={siteId} timezone={timezone} issue={data} canEdit={canEdit} />
      <AvailableFrom day={issue.data?.data_available_from} />
      {issue.isError
        ? <ErrorState level="page" detail={issue.error.message} onRetry={() => void issue.refetch()} />
        : !issue.data ? <p role="status" className="text-sm text-muted-foreground">{t.detail.loading}</p> : (
          <Card>
            <CardHeader><CardTitle>{t.detail.eventsPerDay} <InfoTip label={t.detail.aboutEventsPerDay}>{t.detail.eventsPerDayTip}</InfoTip></CardTitle></CardHeader>
            <CardContent>
              {data.series.length === 0 ? <p className="rounded-lg bg-muted/30 p-8 text-center text-sm text-muted-foreground">{t.detail.noEvents}</p> : (
                <div dir="ltr" className="h-56" role="img" aria-label={t.detail.chartLabel}>
                  <ResponsiveContainer width="100%" height="100%">
                    <AreaChart accessibilityLayer data={data.series}>
                      <CartesianGrid vertical={false} stroke="var(--border)" strokeDasharray="3 3" />
                      <XAxis tickFormatter={formatDay} dataKey="day" tickLine={false} axisLine={false} minTickGap={24} />
                      <YAxis allowDecimals={false} tickLine={false} axisLine={false} width={36} />
                      <Tooltip labelFormatter={formatDay} {...tooltipStyles} />
                      <Area dataKey="events" name={t.detail.eventsSeries} fill="var(--chart-1)" stroke="var(--chart-1)" />
                    </AreaChart>
                  </ResponsiveContainer>
                </div>
              )}
            </CardContent>
          </Card>
        )}
      {data.introduced_in ? (
        <p className="text-sm wrap-anywhere" data-testid="introduced-in">
          {t.detail.introduced.beforeRelease}<span className="font-medium">{data.introduced_in.release}</span>{t.detail.introduced.afterRelease}
          {data.introduced_in.deploy_at ? t.detail.deployed(fmt.date(data.introduced_in.deploy_at, timezone)) : null}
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
      <IssueEvents key={JSON.stringify([search, eventOrder])} eventOrder={eventOrder} onEventOrder={onEventOrder} org={org} site={site} siteId={siteId} issueId={issueId} timezone={timezone} search={search} />
      <IssueFeedback siteId={siteId} timezone={timezone} issueId={issueId} />
      <IssueMerge siteId={siteId} issueId={issueId} canEdit={canEdit} />
      <IssueComments siteId={siteId} timezone={timezone} issueId={issueId} canEdit={canEdit} />
      <IssueActivity siteId={siteId} timezone={timezone} issueId={issueId} />
      {/* How many cards come is not known before. As the last part they move nothing that is read, clicked or written in. */}
      {issue.data && !issue.isError ? <Breakdowns rows={inline ?? cards.data?.breakdowns} loading={cards.isFetching} error={cards.isError ? cards.error : null} onRetry={() => void cards.refetch()} /> : null}
    </PageContainer>
  )
}
