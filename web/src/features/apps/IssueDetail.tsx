import { Link } from '@tanstack/react-router'
import { useState } from 'react'
import { Area, AreaChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts'

import { InfoTip } from '@/components/InfoTip'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { copyText } from '@/lib/clipboard'
import { fmt } from '@/lib/format'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'
import { en } from '@/messages/en'

import { useAppIssue, useSetIssueStatus, useUpdateIssue, type AppIssueDetailData } from './api'
import { IssueActivity } from './IssueActivity'
import { IssueComments } from './IssueComments'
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

function EventRow({ event, org, site, issueId }: { event: AppIssueDetailData['latest_events'][number]; org: string; site: string; issueId: number }) {
  const [open, setOpen] = useState(false)
  const label = `${event.ts.slice(0, 19).replace('T', ' ')} · ${event.release || t.detail.noRelease} · ${event.platform}${event.os_version ? ` ${event.os_version}` : ''}`
  return (
    <li className="">
      <button type="button" aria-expanded={open} className="flex w-full items-center justify-between gap-3 py-2 text-start text-sm" onClick={() => setOpen(!open)}>
        <span>{label}{event.sdk_name === 'otlp-logs' ? <Badge variant="outline" className="ms-2">{en.issueSourceLogs}</Badge> : null}</span>
        <span aria-hidden className="text-muted-foreground">{open ? '−' : '+'}</span>
      </button>
      {open ? (
        <div className="flex flex-col gap-2 pb-3">
          <dl className="grid grid-cols-2 gap-x-4 gap-y-1 text-xs text-muted-foreground md:grid-cols-4">
            {([[t.detail.eventFields.arch, event.arch], [t.detail.eventFields.device, event.device_class], [t.detail.eventFields.runtime, event.runtime], [t.detail.eventFields.signal, event.signal], [t.detail.eventFields.exitReason, event.exit_reason]] as const).filter(([, value]) => value).map(([name, value]) => (
              <div key={name}><dt className="inline">{name}: </dt><dd className="inline text-foreground">{value}</dd></div>
            ))}
          </dl>
          {event.frames ? (
            <>
              <pre className="max-h-80 overflow-auto rounded-lg bg-muted p-3 font-mono text-xs"><code>{event.frames}</code></pre>
              <div><Button type="button" size="sm" variant="outline" onClick={() => void copyText(event.frames)}>{t.detail.copyFrames}</Button></div>
            </>
          ) : <p className="text-xs text-muted-foreground">{t.detail.noFrames}</p>}
          {event.event_id ? (
            <div><Link className="text-sm font-medium underline" to="/app/$org/$site/issues/$issue/events/$event" params={{ org, site, issue: String(issueId), event: event.event_id }}>{t.detail.fullEvent}</Link></div>
          ) : null}
        </div>
      ) : null}
    </li>
  )
}

export function IssueDetail({ org, site, siteId, issueId, timezone, search, canEdit }: {
  org: string; site: string; siteId: number; issueId: number; timezone: string; search: AppSearch; canEdit: boolean
}) {
  const issue = useAppIssue(siteId, issueId, search, timezone)
  const setStatus = useSetIssueStatus(siteId, issueId)
  const archive = useUpdateIssue(siteId, issueId)
  if (issue.isPending) return <PageContainer><PageHeader title={t.detail.title} /><p role="status" className="text-sm text-muted-foreground">{t.detail.loading}</p></PageContainer>
  if (issue.isError) return <PageContainer><PageHeader title={t.detail.title} /><p role="alert" className="text-sm text-destructive">{issue.error.message}</p></PageContainer>
  const data = issue.data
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
      <Link className="text-sm font-medium underline" to="/app/$org/$site/issues" params={{ org, site }}>{t.detail.allIssues}</Link>
      {setStatus.isError ? <p role="alert" className="text-sm text-destructive">{setStatus.error.message}</p> : null}
      {archive.isError ? <p role="alert" className="text-sm text-destructive">{archive.error.message}</p> : null}
      <IssueWorkflow siteId={siteId} issue={data} canEdit={canEdit} />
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
      <Card>
        <CardHeader><CardTitle>{t.detail.latestEvents} <InfoTip label={t.detail.aboutLatestEvents}>{t.detail.latestEventsTip}</InfoTip></CardTitle></CardHeader>
        <CardContent>
          {data.latest_events.length === 0 ? <p className="text-sm text-muted-foreground">{t.detail.noEvents}</p> : <ul>{data.latest_events.map((event) => <EventRow key={event.ts + event.release} event={event} org={org} site={site} issueId={issueId} />)}</ul>}
        </CardContent>
      </Card>
      <IssueFeedback siteId={siteId} issueId={issueId} />
      <IssueMerge siteId={siteId} issueId={issueId} canEdit={canEdit} />
      <IssueComments siteId={siteId} issueId={issueId} canEdit={canEdit} />
      <IssueActivity siteId={siteId} issueId={issueId} />
    </PageContainer>
  )
}
