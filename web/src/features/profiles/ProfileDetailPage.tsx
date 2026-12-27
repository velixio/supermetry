import type { ComponentProps } from 'react'
import { InfoTip } from '@/components/InfoTip'
import { useCapability, AccessDenied } from '@/lib/authorization'
import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { ErrorState } from '@/components/ErrorState'
import { ListPager } from '@/components/ListPager'
import { TimesIn } from '@/components/TimesIn'
import { ReplayLink } from '@/components/replay/ReplayLink'
import { ReplayOverlay, type ReplayOverlayRow } from '@/components/replay/ReplayOverlay'
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import type { Role } from '@/components/Sidebar'
import { fmt } from '@/lib/format'
import { dataErrors } from '@/messages/dataErrors'
import { pagesSiteProfiles } from '@/messages/pagesSiteProfiles'

import { useDeleteProfile, useProfile, useProfileErasure, useRetryProfileErasure, type ErasureRequest, type ErasureStatus } from './api'

type Paged<T> = T & Partial<{ total: number; total_capped: boolean }>

function displayValue(value: unknown): string {
  return typeof value === 'string' ? value : JSON.stringify(value)
}

function ProfileErasureState({
  erasureId,
  result,
  lastError,
  onDeleted,
  onRetry,
  retrying,
  status,
}: {
  erasureId: number
  result?: ErasureRequest
  lastError?: string | null
  onDeleted: () => void
  onRetry: (id: number) => void
  retrying: boolean
  status: ErasureStatus
}) {
  const t = pagesSiteProfiles.profile.erasure
  const failed = status === 'failed'
  const done = status === 'done'
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t.title} <InfoTip label={t.tipLabel}>{t.tip}</InfoTip></CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col items-start gap-3">
        <Badge variant={failed ? 'destructive' : done ? 'outline' : 'secondary'}>
          {failed ? t.failed : done ? t.done : t.inProgress}
        </Badge>
        {!done && lastError ? <p className="text-sm text-muted-foreground">{lastError}</p> : null}
        {failed ? <Button disabled={retrying} onClick={() => onRetry(erasureId)}>{t.retry}</Button> : null}
        {done ? (
          <div className="flex flex-col gap-1 text-sm text-muted-foreground">
            {result?.custom_events_kept ? <p>{t.customEventsKept(result.custom_events_kept)}</p> : null}
            {result?.shared_sessions_kept ? <p>{t.sharedSessionsKept(result.shared_sessions_kept)}</p> : null}
            {result?.linked_app_events_anonymized ? <p>{t.linkedAppCleared(result.linked_app_events_anonymized)}</p> : null}
            {result?.linked_app_records_kept ? <p>{t.linkedAppKept(result.linked_app_records_kept)}</p> : null}
            <p>{t.limits}</p>
          </div>
        ) : null}
        {done ? <Button variant="outline" onClick={onDeleted}>{t.back}</Button> : null}
      </CardContent>
    </Card>
  )
}

function ProfileDetailPageContent({
  profileId,
  timeZone,
  siteId,
  app,
  orgId,
  role,
  onDeleted,
  org,
  site,
  cursor,
  page,
  replayId,
  onFirst,
  onPrevious,
  onNext,
  onReplayChange,
}: {
  profileId: number
  /** Zone of the project. */
  timeZone: string
  siteId: number
  app: boolean
  orgId: number
  role: Role
  onDeleted: () => void
  org?: string
  site?: string
  cursor?: string
  page: number
  replayId?: string
  onFirst: () => void
  onPrevious: () => void
  onNext: (cursor: string) => void
  onReplayChange?: (sessionId?: string, options?: { replace?: boolean }) => void
}) {
  const t = pagesSiteProfiles.profile
  const canReplay = useCapability('replay.read')
  const profile = useProfile(profileId, orgId, siteId, cursor)
  const remove = useDeleteProfile(siteId, orgId)
  const erasureId = remove.data?.erasure_id
  const erasure = useProfileErasure(erasureId, orgId)
  const retryErasure = useRetryProfileErasure(orgId)
  const canDelete = role === 'owner' || role === 'admin'

  // First, because the profile is gone before its recordings are.
  const erasureStatus = erasure.data?.status ?? remove.data?.status

  if (erasureId && erasureStatus) {
    return (
      <PageContainer>
        <PageHeader title={profile.data?.site_id === siteId ? profile.data.external_id : t.erasure.title} description={t.kind} />
        <ProfileErasureState
          erasureId={erasureId}
          result={erasure.data}
          lastError={erasure.data?.last_error}
          retrying={retryErasure.isPending}
          status={erasureStatus}
          onDeleted={onDeleted}
          onRetry={(id) => retryErasure.mutate(id)}
        />
      </PageContainer>
    )
  }

  if (profile.isError) return <ErrorState level="page" detail={profile.error?.message} error={profile.error} onRetry={() => void profile.refetch?.()} />
  if (profile.isPending || !profile.data) return <Skeleton className="h-72 w-full" />
  if (profile.data.site_id !== siteId) return <AccessDenied subject={t.deniedOtherProjectSubject} />
  const data = profile.data as Paged<typeof profile.data>
  const replayRows: ReplayOverlayRow[] = []
  const replayIDs = new Set<string>()
  for (const event of profile.data.timeline) {
    if (!event.has_replay || replayIDs.has(event.session_id)) continue
    replayIDs.add(event.session_id)
    replayRows.push({ sessionId: event.session_id })
  }
  const firstReplayId = replayRows[0]?.sessionId

  return (
    <PageContainer>
      <PageHeader
        title={profile.data.external_id}
        description={t.kind}
        actions={
          <>
          {org && site ? <ReplayLink hasReplay={Boolean(firstReplayId)} org={org} site={site} sessionId={firstReplayId} onOpen={onReplayChange ? (id) => onReplayChange(id) : undefined} /> : null}
          {canDelete ? (
            <AlertDialog>
              <AlertDialogTrigger asChild><Button variant="destructive">{t.delete}</Button></AlertDialogTrigger>
              <AlertDialogContent>
                <AlertDialogHeader>
                  <AlertDialogTitle>{t.deleteTitle(profile.data.external_id)}</AlertDialogTitle>
                  <AlertDialogDescription>{app ? `${t.deleteDescriptionApp} ` : null}{t.deleteDescription}</AlertDialogDescription>
                </AlertDialogHeader>
                <AlertDialogFooter>
                  <AlertDialogCancel>{t.cancel}</AlertDialogCancel>
                  <AlertDialogAction disabled={remove.isPending} variant="destructive" onClick={() => remove.mutate(profileId)}>{t.deleteConfirm}</AlertDialogAction>
                </AlertDialogFooter>
              </AlertDialogContent>
            </AlertDialog>
          ) : null}
          </>
        }
      />
      <Card>
        <CardHeader>
          <CardTitle>{t.traits} <InfoTip label={t.traitsTipLabel}>{t.traitsTip}</InfoTip></CardTitle>
        </CardHeader>
        <CardContent>
          {Object.keys(profile.data.traits).length === 0 ? (
            <p className="text-sm text-muted-foreground">{t.noTraits}</p>
          ) : (
            <dl className="grid gap-3 sm:grid-cols-2">
              {Object.entries(profile.data.traits).map(([key, value]) => (
                <div className="flex flex-col gap-1" key={key}>
                  <dt className="text-sm text-muted-foreground">{key}</dt>
                  <dd className="break-words text-sm font-medium">{displayValue(value)}</dd>
                </div>
              ))}
            </dl>
          )}
        </CardContent>
      </Card>
      <section className="flex flex-col gap-4">
        <header className="flex flex-col gap-1">
          <h2 className="text-lg font-semibold">{t.recentEvents}</h2>
          <p className="text-sm text-muted-foreground">{t.recentEventsDescription}</p>
          <TimesIn timeZone={timeZone} />
        </header>
        {data.data_available_from ? <p className="rounded-md bg-muted px-3 py-2 text-sm text-muted-foreground" role="status">{dataErrors.common.rawRange(fmt.date(data.data_available_from, 'UTC'))}</p> : null}
        {profile.data.timeline.length === 0 ? (
          <Empty><EmptyHeader><EmptyTitle>{t.noEventsTitle}</EmptyTitle><EmptyDescription>{t.noEventsDescription}</EmptyDescription></EmptyHeader></Empty>
        ) : (
          <div className="rounded-lg bg-card">
            <Table aria-label={t.timelineLabel}>
              <TableHeader><TableRow><TableHead>{t.columns.time}</TableHead><TableHead>{t.columns.event}</TableHead><TableHead>{t.columns.path}</TableHead>{canReplay ? <TableHead>{t.columns.replay}</TableHead> : null}</TableRow></TableHeader>
              <TableBody>
                {profile.data.timeline.map((event, index) => (
                  <TableRow key={`${event.ts}-${event.name}-${index}`}>
                    <TableCell>{fmt.dateTime(event.ts, timeZone)}</TableCell>
                    <TableCell className="font-medium">{event.name || (event.kind === 0 ? pagesSiteProfiles.events.kinds.pageview : pagesSiteProfiles.events.timeOnPage)}</TableCell>
                    <TableCell>{event.path || '—'}</TableCell>
                    {canReplay ? <TableCell>{org && site ? <ReplayLink hasReplay={event.has_replay} org={org} site={site} sessionId={event.session_id} onOpen={onReplayChange ? (id) => onReplayChange(id) : undefined} /> : null}</TableCell> : null}
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        )}
        <ListPager
          fetching={profile.isFetching}
          hasNext={Boolean(data.next_cursor)}
          page={page}
          pageSize={50}
          rowCount={data.timeline.length}
          total={data.total}
          totalCapped={data.total_capped}
          onFirst={onFirst}
          onNext={() => data.next_cursor && onNext(data.next_cursor)}
          onPrevious={onPrevious}
        />
      </section>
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

export function ProfileDetailPage(props: ComponentProps<typeof ProfileDetailPageContent>) {
  const allowed = useCapability('profiles.read')
  if (!allowed) return <AccessDenied subject={pagesSiteProfiles.profile.deniedSubject} />
  return <ProfileDetailPageContent {...props} />
}
