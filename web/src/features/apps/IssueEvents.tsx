import { Link } from '@tanstack/react-router'
import { lazy, Suspense, useState } from 'react'

import { InfoTip } from '@/components/InfoTip'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { useCopyStatus } from '@/features/settings/InstallRecipes'
import { appsMoreIssues as t } from '@/messages/appsMoreIssues'
import { en } from '@/messages/en'
import { uiFlows } from '@/messages/uiFlows'

import { EVENTS_PAGE, useIssueEvents, type AppIssueEvents, type EventOrder } from './api'
import { timeInZone } from './format'
import type { AppSearch } from './search'

const EventStack = lazy(() => import('./EventStack').then((module) => ({ default: module.EventStack })))

/** The scrubbed frame text every event keeps, also after its full body has aged out. */
function PlainFrames({ frames }: { frames: string }) {
  if (!frames) return <p className="text-xs text-muted-foreground">{t.detail.noFrames}</p>
  return <pre dir="ltr" role="group" tabIndex={0} aria-label={t.detail.frames} className="max-h-80 overflow-auto rounded-lg bg-muted p-3 font-mono text-xs"><code>{frames}</code></pre>
}

function EventRow({ event, org, site, siteId, issueId, timezone, initiallyOpen }: { event: AppIssueEvents['events'][number]; org: string; site: string; siteId: number; issueId: number; timezone: string; initiallyOpen: boolean }) {
  const [open, setOpen] = useState(initiallyOpen)
  const label = `${timeInZone(event.ts, timezone)} · ${event.release || t.detail.noRelease} · ${event.platform}${event.os_version ? ` ${event.os_version}` : ''}`
  return (
    <li>
      <button type="button" aria-expanded={open} className="flex w-full items-center justify-between gap-3 py-2 text-start text-sm" onClick={() => setOpen(!open)}>
        <span className="min-w-0 wrap-anywhere">{label}{event.sdk_name === 'otlp-logs' ? <Badge variant="outline" className="ms-2">{en.issueSourceLogs}</Badge> : null}</span>
        <span aria-hidden className="text-muted-foreground">{open ? '−' : '+'}</span>
      </button>
      {open ? (
        <div className="flex flex-col gap-2 pb-3">
          <dl className="grid grid-cols-2 gap-x-4 gap-y-1 text-xs text-muted-foreground md:grid-cols-4">
            {([[t.detail.eventFields.arch, event.arch], [t.detail.eventFields.device, event.device_class], [t.detail.eventFields.runtime, event.runtime], [t.detail.eventFields.signal, event.signal], [t.detail.eventFields.exitReason, event.exit_reason]] as const).filter(([, value]) => value).map(([name, value]) => (
              <div key={name}><dt className="inline">{name}: </dt><dd className="inline text-foreground">{value}</dd></div>
            ))}
          </dl>
          {event.event_id ? (
            <Suspense fallback={<p role="status" className="text-xs text-muted-foreground">{t.events.loadingStack}</p>}>
              <EventStack siteId={siteId} eventId={event.event_id} org={org} site={site} fallback={<PlainFrames frames={event.frames} />} />
            </Suspense>
          ) : <PlainFrames frames={event.frames} />}
          {event.frames ? <CopyFrames frames={event.frames} /> : null}
          {event.event_id ? (
            <div><Link className="text-sm font-medium underline" to="/app/$org/$site/issues/$issue/events/$event" params={{ org, site, issue: String(issueId), event: event.event_id }}>{t.detail.fullEvent}</Link></div>
          ) : null}
        </div>
      ) : null}
    </li>
  )
}

function CopyFrames({ frames }: { frames: string }) {
  const { copied, copy } = useCopyStatus()
  return (
    <div className="flex flex-wrap items-center gap-3">
      <Button type="button" size="sm" variant="outline" onClick={() => void copy(frames)}>{t.detail.copyFrames}</Button>
      {copied ? <span role="status" className="text-sm text-muted-foreground">{copied === 'yes' ? uiFlows.common.copied : uiFlows.common.copyManual}</span> : null}
    </div>
  )
}

/**
 * A paging button that keeps the keyboard focus when it has nowhere to go: a disabled button would lose it to the
 * page, and the reader would start again from the top.
 */
function PageButton({ off, onClick, children }: { off: boolean; onClick: () => void; children: string }) {
  return <Button type="button" size="sm" variant="outline" className="aria-disabled:cursor-default aria-disabled:opacity-50" aria-disabled={off} onClick={() => { if (!off) onClick() }}>{children}</Button>
}

/** Every event of the issue in the period, a page at a time from the newest or the oldest end. */
export function IssueEvents({ org, site, siteId, issueId, timezone, search }: { org: string; site: string; siteId: number; issueId: number; timezone: string; search: AppSearch }) {
  const [order, setOrder] = useState<EventOrder>('newest')
  // The cursors of the pages gone through; the last one is the page shown.
  const [cursors, setCursors] = useState([''])
  const page = useIssueEvents(siteId, issueId, search, timezone, order, cursors[cursors.length - 1])
  const events = page.data?.events ?? []
  const next = page.data?.next_cursor
  const paged = cursors.length > 1 || Boolean(next)
  const from = (cursors.length - 1) * EVENTS_PAGE + 1
  return (
    <Card>
      <CardHeader>
        <div className="flex flex-wrap items-center justify-between gap-3">
          <CardTitle>{t.events.title} <InfoTip label={t.events.about}>{t.events.tip}</InfoTip></CardTitle>
          <label className="flex items-center gap-2 text-sm">
            <span className="text-muted-foreground">{t.events.order}</span>
            <select className="h-9 rounded-lg border border-input bg-background px-2 text-sm" value={order} onChange={(event) => { setOrder(event.target.value as EventOrder); setCursors(['']) }}>
              <option value="newest">{t.events.newest}</option>
              <option value="oldest">{t.events.oldest}</option>
            </select>
          </label>
        </div>
      </CardHeader>
      <CardContent>
        {page.isError ? <p role="alert" className="text-sm text-destructive">{page.error.message}</p> : null}
        {page.isSuccess && events.length === 0 ? <p className="text-sm text-muted-foreground">{t.detail.noEvents}</p> : null}
        {events.length > 0 ? (
          <ul aria-label={t.events.title} aria-busy={page.isPlaceholderData}>
            {events.map((event, i) => <EventRow key={event.event_id + event.ts} event={event} org={org} site={site} siteId={siteId} issueId={issueId} timezone={timezone} initiallyOpen={i === 0 && cursors.length === 1 && order === 'newest'} />)}
          </ul>
        ) : null}
        <div className="mt-3 flex flex-wrap items-center gap-3">
          {paged ? (
            <nav aria-label={t.events.pages} className="flex gap-3">
              <PageButton off={cursors.length === 1} onClick={() => setCursors(cursors.slice(0, -1))}>{t.table.previous}</PageButton>
              <PageButton off={!next || page.isPlaceholderData} onClick={() => { if (next) setCursors([...cursors, next]) }}>{t.table.next}</PageButton>
            </nav>
          ) : null}
          <p role="status" className="text-sm tabular-nums text-muted-foreground">
            {page.isPending ? t.events.loading : paged && events.length > 0 && !page.isPlaceholderData ? t.events.range(from, from + events.length - 1) : null}
          </p>
        </div>
      </CardContent>
    </Card>
  )
}
