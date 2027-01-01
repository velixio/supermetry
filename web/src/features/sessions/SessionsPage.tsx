import type { ReactNode } from 'react'
import { useCapability } from '@/lib/authorization'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'
import { useMinWidth } from '@/hooks/use-min-width'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { ListPager } from '@/components/ListPager'
import { TimesIn } from '@/components/TimesIn'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { ErrorState } from '@/components/ErrorState'
import { ReplayLink } from '@/components/replay/ReplayLink'
import { ReplayOverlay, type ReplayOverlayRow } from '@/components/replay/ReplayOverlay'
import { BrowserLabel } from '@/components/visitor/BrowserLabel'
import { DeviceLabel, deviceName } from '@/components/visitor/DeviceLabel'
import { Location } from '@/components/visitor/Location'
import { OsLabel } from '@/components/visitor/OsLabel'
import { interpolate } from '@/lib/i18n'
import type { Filter } from '@/lib/search'
import { useSourcesKept } from '@/lib/sources-kept'
import { en } from '@/messages/en'
import { pagesReportMisc } from '@/messages/pagesReportMisc'
import { pagesSiteProfiles } from '@/messages/pagesSiteProfiles'
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/ui/tooltip'
import { browserIcon, deviceIcon, osIcon } from '@/lib/agent-icons'
import { shell } from '@/messages/shell'
import { CircleHelpIcon, GlobeIcon, MonitorIcon, PlayIcon, SmartphoneIcon } from 'lucide-react'

import { useSession, useSessions } from './api'
import { TimelineItem } from './TimelineItem'
import type { SessionSummary } from './types'
import { fmt } from '@/lib/format'

type Paged<T> = T & Partial<{ total: number; total_capped: boolean }>

function formatDuration(milliseconds: number): string {
  if (milliseconds < 1000) return '<1s'
  const seconds = Math.round(milliseconds / 1000)
  if (seconds < 60) return `${seconds}s`
  const minutes = Math.floor(seconds / 60)
  const remainder = seconds % 60
  return `${minutes}m ${remainder}s`
}

function SessionPath({ session, card }: { session: SessionSummary; card?: boolean }) {
  const { entry_page: entry, exit_page: exit, pageviews } = session
  const single = pageviews === 1 && entry === exit
  const path = single ? entry : `${entry} → ${exit}`
  if (card) return <p className="wrap-anywhere font-medium" dir="ltr" title={path}>{path}</p>
  return (
    <span className="flex min-w-0 items-center gap-1" dir="ltr" title={path}>
      <span className="truncate">{entry}</span>
      {!single && <> → <span className="truncate">{exit}</span></>}
    </span>
  )
}

function AgentIcon({ value, icon, format }: { value: string; icon: (value: string) => string; format?: (value: string) => string }) {
  const raw = value?.trim() ?? ''
  const src = icon(raw)
  const label = !raw || raw === 'Unknown' ? shell.unknown : format ? format(raw) : raw
  return (
    <TooltipProvider>
      <Tooltip>
        <TooltipTrigger asChild>
          <span role="img" aria-label={label} tabIndex={0} className="flex size-6 items-center justify-center rounded-sm focus-visible:ring-2 focus-visible:ring-ring">
            {src.endsWith('/unknown.png') ? (
              <CircleHelpIcon aria-hidden="true" className="size-4 text-muted-foreground" />
            ) : (
              <img alt="" className="size-4 object-contain" loading="lazy" src={src} />
            )}
          </span>
        </TooltipTrigger>
        <TooltipContent>{label}</TooltipContent>
      </Tooltip>
    </TooltipProvider>
  )
}

function SessionFields({ session, canReadProfiles }: { session: SessionSummary; canReadProfiles: boolean }) {
  const t = pagesSiteProfiles.sessions
  const sourcesAreKept = useSourcesKept()
  return (
    <>
      <SessionPath card session={session} />
      <Location city={session.city} country={session.country} />
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <BrowserLabel value={session.browser} />
        <OsLabel value={session.os} />
        <DeviceLabel value={session.device} />
      </div>
      <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1 text-xs">
        <dt className="text-muted-foreground">{en.sessions.card.source}</dt>
        <dd className="[overflow-wrap:anywhere]">{session.source || (sourcesAreKept ? t.directSource : '—')}</dd>
        <dt className="text-muted-foreground">{en.sessions.card.profile}</dt>
        <dd className="[overflow-wrap:anywhere]">{(canReadProfiles ? session.external_id : undefined) ?? t.anonymous}</dd>
      </dl>
    </>
  )
}

function SessionCard({
  session,
  timeZone,
  canReadProfiles,
  canReplay,
  org,
  site,
  onReplayChange,
  onSelect,
}: {
  session: SessionSummary
  timeZone: string
  canReadProfiles: boolean
  canReplay: boolean
  org?: string
  site?: string
  onReplayChange?: (sessionId?: string, options?: { replace?: boolean }) => void
  onSelect: (sessionId?: string) => void
}) {
  const t = pagesSiteProfiles.sessions
  const started = fmt.dateTime(session.started_at, timeZone)
  const hasReplay = (session as SessionSummary & { has_replay?: boolean }).has_replay

  return (
    <li aria-label={t.sessionStartedAt(started)}>
      <Card className="gap-3 py-3">
        <CardHeader className="flex items-start justify-between gap-2">
          <CardTitle>
            <Button
              aria-label={t.viewSession(session.id)}
              className="max-sm:min-h-11 justify-start px-0 text-start whitespace-normal"
              variant="link"
              onClick={() => onSelect(session.id)}
            >
              <time dateTime={session.started_at}>{started}</time>
            </Button>
          </CardTitle>
          {canReplay && org && site ? (
            onReplayChange && hasReplay ? (
              <Button aria-label={t.playReplay} className="max-sm:size-11" size="icon" type="button" variant="ghost" onClick={() => onReplayChange(session.id)}>
                <PlayIcon />
              </Button>
            ) : (
              <div className="[&_[data-slot=button]]:size-11">
                <ReplayLink hasReplay={hasReplay} org={org} site={site} sessionId={session.id} />
              </div>
            )
          ) : null}
        </CardHeader>
        <CardContent className="flex min-w-0 flex-col gap-3 text-sm">
          <SessionFields session={session} canReadProfiles={canReadProfiles} />
        </CardContent>
        <CardFooter className="flex-wrap gap-x-4 gap-y-2 text-xs text-muted-foreground tabular-nums">
          <span>{formatDuration(session.duration_ms)}</span>
          <span>{interpolate(t.pageCount, { count: session.pageviews })}</span>
          <span>{interpolate(t.eventCount, { count: session.events })}</span>
        </CardFooter>
      </Card>
    </li>
  )
}

export function SessionsPage({
  siteId,
  dateRange,
  timeZone,
  filters,
  cursor,
  page,
  selectedSessionId,
  onFirst,
  onPrevious,
  onNext,
  onSelect,
  hasReplayOnly = false,
  org,
  site,
  replayId,
  onReplayChange,
  toolbar,
}: {
  siteId: number
  dateRange: { from: string; to: string }
  /** Zone of the project. */
  timeZone: string
  filters: Filter[]
  cursor?: string
  page: number
  selectedSessionId?: string
  onFirst: () => void
  onPrevious: () => void
  onNext: (cursor: string) => void
  onSelect: (sessionId?: string) => void
  hasReplayOnly?: boolean
  org?: string
  site?: string
  replayId?: string
  onReplayChange?: (sessionId?: string, options?: { replace?: boolean }) => void
  /** Filter and date controls, placed in the page header row. */
  toolbar?: ReactNode
}) {
  const t = pagesSiteProfiles.sessions
  const sourcesAreKept = useSourcesKept()
  const canReplay = useCapability('replay.read')
  const canReadProfiles = useCapability('profiles.read')
  const showTable = useMinWidth('48rem')
  const sessions = useSessions(siteId, dateRange, filters, cursor, canReplay && hasReplayOnly)
  const detail = useSession(siteId, selectedSessionId)
  const data = sessions.data as Paged<NonNullable<typeof sessions.data>> | undefined
  const replayRows: ReplayOverlayRow[] = sessions.data?.data
    .filter((session) => session.has_replay)
    .map((session) => ({
      sessionId: session.id,
      startedAt: session.started_at,
      browser: session.browser,
      os: session.os,
      device: session.device,
      city: session.city,
      country: session.country,
      durationMs: session.duration_ms,
      actions: session.pageviews + session.events,
      pages: session.pageviews,
    })) ?? []

  return (
    <PageContainer>
      <PageHeader title={t.title} description={t.description} actions={toolbar} />
      {data?.cohort_available_from ? <p className="text-xs text-muted-foreground" role="status">{pagesReportMisc.cohorts.dataFrom(fmt.date(data.cohort_available_from, 'UTC'))}</p> : null}
      {sessions.isError ? (
        <ErrorState level="page" detail={sessions.error?.detail} error={sessions.error} onRetry={() => void sessions.refetch()} />
      ) : sessions.isPending ? (
        <div aria-label={t.loading} className="flex flex-col gap-3">
          <Skeleton className="h-10 w-full" />
          <Skeleton className="h-52 w-full" />
        </div>
      ) : sessions.data.data.length === 0 && filters.length === 0 && !cursor && !hasReplayOnly ? (
        <FeatureEmptyState kind="sessions" />
      ) : sessions.data.data.length === 0 ? (
        <Empty>
          <EmptyHeader>
            <EmptyTitle>{t.noneTitle}</EmptyTitle>
            <EmptyDescription>{t.noneDescription}</EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <section className="flex min-w-0 max-w-full flex-col gap-2">
          <TimesIn timeZone={timeZone} />
          {!showTable ? (
            <ol aria-label={t.listLabel} className="flex flex-col gap-3 md:hidden">
              {sessions.data.data.map((session) => (
                <SessionCard
                  key={`${session.started_at}:${session.id}`}
                  canReadProfiles={canReadProfiles}
                  canReplay={canReplay}
                  onReplayChange={onReplayChange}
                  onSelect={onSelect}
                  org={org}
                  session={session}
                  site={site}
                  timeZone={timeZone}
                />
              ))}
            </ol>
          ) : (
            <div className="hidden min-w-0 max-w-full overflow-hidden rounded-lg bg-card md:block">
              <Table aria-label={t.listLabel} className="min-w-[680px] table-fixed [&_th]:wrap-anywhere [&_th]:whitespace-normal [&_th]:text-xs">
                <TableHeader>
                  <TableRow>
                    <TableHead className="sticky inset-s-0 w-40 bg-card">{t.columns.started}</TableHead>
                    {canReplay ? <TableHead className="w-16 text-center">{t.columns.replay}</TableHead> : null}
                    <TableHead>{t.columns.entryExit}</TableHead>
                    <TableHead className="hidden xl:table-cell w-[10%]">{t.columns.source}</TableHead>
                    <TableHead className="hidden lg:table-cell w-[16%]">{t.columns.location}</TableHead>
                    <TableHead className="hidden w-8 px-1 lg:table-cell" aria-label={t.columns.browser} title={t.columns.browser}><GlobeIcon aria-hidden="true" className="mx-auto size-4" /></TableHead>
                    <TableHead className="hidden w-8 px-1 lg:table-cell" aria-label={t.columns.os} title={t.columns.os}><MonitorIcon aria-hidden="true" className="mx-auto size-4" /></TableHead>
                    <TableHead className="hidden w-8 px-1 xl:table-cell" aria-label={t.columns.device} title={t.columns.device}><SmartphoneIcon aria-hidden="true" className="mx-auto size-4" /></TableHead>
                    <TableHead className="hidden xl:table-cell w-[11%]">{t.columns.profile}</TableHead>
                    <TableHead className="text-end w-20">{t.columns.duration}</TableHead>
                    <TableHead className="text-end w-24">{t.columns.viewsEvents}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {sessions.data.data.map((session) => (
                    <TableRow key={`${session.started_at}:${session.id}`}>
                      <TableCell className="sticky inset-s-0 bg-card">
                        <Button aria-label={t.viewSession(session.id)} className="h-auto min-h-6 max-w-full p-0 text-start whitespace-normal" variant="link" onClick={() => onSelect(session.id)}>
                          <time dateTime={session.started_at}>{fmt.dateTime(session.started_at, timeZone)}</time>
                        </Button>
                      </TableCell>
                      {canReplay ? <TableCell className="py-1 text-center">{org && site ? <ReplayLink hasReplay={session.has_replay} org={org} site={site} sessionId={session.id} onOpen={onReplayChange ? (id) => onReplayChange(id) : undefined} /> : null}</TableCell> : null}
                      <TableCell><SessionPath session={session} /></TableCell>
                      <TableCell className="hidden truncate xl:table-cell" title={session.source}>{session.source || (sourcesAreKept ? t.directSource : '—')}</TableCell>
                      <TableCell className="hidden lg:table-cell [&_span]:wrap-anywhere [&_span]:whitespace-normal"><Location city={session.city} country={session.country} /></TableCell>
                      <TableCell className="hidden px-1 lg:table-cell"><AgentIcon icon={browserIcon} value={session.browser} /></TableCell>
                      <TableCell className="hidden px-1 lg:table-cell"><AgentIcon icon={osIcon} value={session.os} /></TableCell>
                      <TableCell className="hidden px-1 xl:table-cell"><AgentIcon icon={deviceIcon} value={session.device} format={deviceName} /></TableCell>
                      <TableCell className="hidden truncate xl:table-cell" title={canReadProfiles ? session.external_id : undefined}>{(canReadProfiles ? session.external_id : undefined) ?? t.anonymous}</TableCell>
                      <TableCell className="text-end tabular-nums wrap-anywhere whitespace-normal">{formatDuration(session.duration_ms)}</TableCell>
                      <TableCell className="text-end tabular-nums wrap-anywhere whitespace-normal">{session.pageviews} / {session.events}</TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          )}
        </section>
      )}

      {!sessions.isPending && !sessions.isError ? (
        <ListPager
          fetching={sessions.isFetching}
          hasNext={Boolean(data?.next_cursor)}
          page={page}
          pageSize={50}
          rowCount={data?.data.length ?? 0}
          total={data?.total}
          totalCapped={data?.total_capped}
          onFirst={onFirst}
          onNext={() => data?.next_cursor && onNext(data.next_cursor)}
          onPrevious={onPrevious}
        />
      ) : null}

      <Sheet open={Boolean(selectedSessionId)} onOpenChange={(open) => !open && onSelect(undefined)}>
        <SheetContent className="sm:max-w-lg">
          <SheetHeader>
            <SheetTitle>{t.timelineTitle}</SheetTitle>
            <SheetDescription>{t.timelineDescription}</SheetDescription>
            <TimesIn timeZone={timeZone} />
          </SheetHeader>
          {detail.isError ? (
            <div className="px-4"><ErrorState detail={detail.error?.detail} error={detail.error} onRetry={() => void detail.refetch()} /></div>
          ) : detail.isPending ? (
            <div aria-label={t.timelineLoading} className="flex flex-col gap-3 px-4">
              <Skeleton className="h-16 w-full" />
              <Skeleton className="h-16 w-full" />
            </div>
          ) : detail.data ? (
            <>
              <div className="flex min-w-0 flex-col gap-3 px-4 text-sm [&_span]:wrap-anywhere [&_span]:whitespace-normal">
                <SessionFields session={detail.data.session} canReadProfiles={canReadProfiles} />
              </div>
              <ol className="flex flex-col gap-4 px-4 pb-6">
                {detail.data.timeline.map((item, index) => <TimelineItem item={item} timeZone={timeZone} key={`${item.ts}:${index}`} />)}
              </ol>
            </>
          ) : null}
        </SheetContent>
      </Sheet>
      {canReplay && org && site && onReplayChange ? (
        <ReplayOverlay
          open={Boolean(replayId)}
          org={org}
          rows={replayRows}
          sessionId={replayId}
          site={site}
          siteId={siteId}
          timeZone={timeZone}
          onOpenChange={(open) => !open && onReplayChange(undefined, { replace: true })}
          onSessionChange={(id) => onReplayChange(id, { replace: true })}
        />
      ) : null}
    </PageContainer>
  )
}
