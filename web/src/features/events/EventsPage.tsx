import { useCapability } from '@/lib/authorization'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'
import { useEffect, useState, type FormEvent, type ReactNode } from 'react'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { ErrorState } from '@/components/ErrorState'
import { ListPager } from '@/components/ListPager'
import { ReplayLink } from '@/components/replay/ReplayLink'
import { TimesIn } from '@/components/TimesIn'
import { ReplayOverlay, type ReplayOverlayRow } from '@/components/replay/ReplayOverlay'
import { BrowserLabel } from '@/components/visitor/BrowserLabel'
import { DeviceLabel } from '@/components/visitor/DeviceLabel'
import { Location } from '@/components/visitor/Location'
import { OsLabel } from '@/components/visitor/OsLabel'
import { Button } from '@/components/ui/button'
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import type { Filter } from '@/lib/search'

import { useEvents, useProperties, usePropertyValues } from './api'
import type { EventExploreItem } from './types'
import { fmt } from '@/lib/format'
import { pagesSiteProfiles } from '@/messages/pagesSiteProfiles'

type EventRow = EventExploreItem & Partial<{ city: string; os: string }>
type Paged<T> = T & Partial<{ total: number; total_capped: boolean }>

type EventsPageProps = {
  siteId: number
  orgId: number
  dateRange: { from: string; to: string }
  /** Zone of the project. */
  timeZone: string
  filters: Filter[]
  name: string
  propertyKey: string
  cursor?: string
  page: number
  onNameChange: (name: string) => void
  onPropertyChange: (key: string) => void
  onNext: (cursor: string) => void
  onPrevious: () => void
  onFirst: () => void
  org?: string
  site?: string
  /** App project: screens instead of pages, and no referrer source column. */
  app?: boolean
  replayId?: string
  onReplayChange?: (sessionId?: string, options?: { replace?: boolean }) => void
  /** Filter and date controls, placed in the page header row. */
  toolbar?: ReactNode
}

export function EventsPage({
  siteId, orgId, dateRange, timeZone, filters, name, propertyKey, cursor, page,
  onNameChange, onPropertyChange, onFirst, onNext, onPrevious, org, site, replayId, onReplayChange, app = false, toolbar,
}: EventsPageProps) {
  const t = pagesSiteProfiles.events
  const canReplay = useCapability('replay.read')
  const [draftName, setDraftName] = useState(name)
  useEffect(() => setDraftName(name), [name])
  const events = useEvents(siteId, orgId, dateRange, filters, name, cursor)
  const properties = useProperties(siteId, orgId, dateRange, name, filters)
  const values = usePropertyValues(siteId, orgId, propertyKey, dateRange, name, filters)
  const data = events.data as Paged<NonNullable<typeof events.data>> | undefined
  const replayRows: ReplayOverlayRow[] = []
  const replayIDs = new Set<string>()
  for (const event of events.data?.data ?? []) {
    if (!event.has_replay || replayIDs.has(event.session_id)) continue
    replayIDs.add(event.session_id)
    replayRows.push({
      sessionId: event.session_id,
      browser: event.browser,
      os: event.os,
      device: event.device,
      city: event.city,
      country: event.country,
    })
  }

  function submitName(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    onNameChange(draftName.trim())
  }

  return (
    <PageContainer>
      <PageHeader title={t.title} description={app ? t.appDescription : t.description} actions={toolbar} />
      <form className="flex items-end gap-2" onSubmit={submitName}>
        <FieldGroup className="max-w-sm flex-1">
          <Field>
            <FieldLabel htmlFor="event-name">{t.nameLabel}</FieldLabel>
            <Input id="event-name" placeholder={t.namePlaceholder} value={draftName} onChange={(event) => setDraftName(event.target.value)} />
          </Field>
        </FieldGroup>
        <Button type="submit" variant="outline">{t.applyName}</Button>
      </form>
      <section className="flex flex-col gap-3" aria-labelledby="properties-heading">
        <h2 id="properties-heading" className="font-medium">{t.properties}</h2>
        <div className="flex flex-wrap gap-2">
          {(properties.data ?? []).map((property) => (
            <Button
              key={property.key}
              aria-label={t.propertyLabel(property.key, property.events)}
              aria-pressed={propertyKey === property.key}
              size="sm"
              type="button"
              variant={propertyKey === property.key ? 'secondary' : 'outline'}
              onClick={() => onPropertyChange(propertyKey === property.key ? '' : property.key)}
            >
              {property.key} <span className="text-muted-foreground">{property.events}</span>
            </Button>
          ))}
        </div>
        {propertyKey ? (
          <div className="rounded-lg bg-card p-4">
            <h3 className="mb-3 text-sm font-medium">{t.topValuesFor(propertyKey)}</h3>
            <div className="flex flex-col gap-2">
              {(values.data ?? []).map((item) => (
                <div className="flex justify-between gap-4 text-sm" key={item.value}>
                  <span>{item.value}</span><span className="text-muted-foreground">{t.valueEvents(item.events)}</span>
                </div>
              ))}
            </div>
          </div>
        ) : null}
      </section>
      {events.isError ? (
        <ErrorState level="page" detail={events.error.message} error={events.error} onRetry={() => void events.refetch()} />
      ) : events.isPending ? (
        <div aria-label={t.loading} className="flex flex-col gap-3">
          <Skeleton className="h-10 w-full" /><Skeleton className="h-64 w-full" />
        </div>
      ) : events.data.data.length === 0 && filters.length === 0 && !name && !cursor ? (
        <FeatureEmptyState kind="events" />
      ) : events.data.data.length === 0 ? (
        <Empty><EmptyHeader><EmptyTitle>{t.noneTitle}</EmptyTitle><EmptyDescription>{t.noneDescription}</EmptyDescription></EmptyHeader></Empty>
      ) : (
        <section className="flex min-w-0 flex-col gap-2">
        <TimesIn timeZone={timeZone} />
        <div className="overflow-x-auto rounded-lg bg-card">
          <Table aria-label={t.tableLabel}>
            <TableHeader><TableRow>
              <TableHead>{t.columns.time}</TableHead><TableHead>{t.columns.kind}</TableHead><TableHead>{t.columns.name}</TableHead><TableHead>{app ? t.columns.screen : t.columns.page}</TableHead>
              {canReplay ? <TableHead>{t.columns.replay}</TableHead> : null}
              <TableHead>{t.columns.properties}</TableHead><TableHead>{t.columns.location}</TableHead><TableHead>{t.columns.browser}</TableHead><TableHead>{t.columns.os}</TableHead><TableHead>{t.columns.device}</TableHead>{app ? null : <TableHead>{t.columns.source}</TableHead>}
            </TableRow></TableHeader>
            <TableBody>{(events.data.data as EventRow[]).map((event, index) => (
              <TableRow key={`${event.ts}:${event.name}:${event.page}:${index}`}>
                <TableCell className="whitespace-nowrap">{fmt.dateTime(event.ts, timeZone)}</TableCell>
                <TableCell>{(t.kinds as Record<string, string>)[event.kind] ?? event.kind}</TableCell>
                {/* The signal of the tracker for how long a page was open. It has no name of its own. */}
                <TableCell>{event.name || (event.kind === 'event' ? <span className="text-muted-foreground">{t.timeOnPage}</span> : null)}</TableCell>
                <TableCell>{event.page || '—'}</TableCell>
                {canReplay ? <TableCell>{org && site ? <ReplayLink hasReplay={event.has_replay} org={org} site={site} sessionId={event.session_id} onOpen={onReplayChange ? (id) => onReplayChange(id) : undefined} /> : null}</TableCell> : null}
                <TableCell>{event.props ? Object.entries(event.props).map(([key, value]) => <span className="me-2 whitespace-nowrap" key={key}>{key}: {value}</span>) : '—'}</TableCell>
                <TableCell><Location city={event.city} country={event.country} /></TableCell>
                <TableCell><BrowserLabel value={event.browser} /></TableCell>
                <TableCell><OsLabel value={event.os} /></TableCell>
                <TableCell><DeviceLabel value={event.device} /></TableCell>
                {app ? null : <TableCell>{event.source || '—'}</TableCell>}
              </TableRow>
            ))}</TableBody>
          </Table>
        </div>
        </section>
      )}
      {!events.isPending && !events.isError ? (
        <ListPager
          fetching={events.isFetching}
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
