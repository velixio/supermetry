import { ChevronDownIcon, GlobeIcon, MonitorIcon, SmartphoneIcon, ZapIcon } from 'lucide-react'
import { useCapability } from '@/lib/authorization'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'
import { type ReactNode, useState } from 'react'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { ErrorState } from '@/components/ErrorState'
import { ListPager } from '@/components/ListPager'
import { ReplayLink } from '@/components/replay/ReplayLink'
import { TimesIn } from '@/components/TimesIn'
import { ReplayOverlay, type ReplayOverlayRow } from '@/components/replay/ReplayOverlay'
import { AgentIcon } from '@/components/visitor/AgentIcon'
import { BrowserLabel } from '@/components/visitor/BrowserLabel'
import { OsLabel } from '@/components/visitor/OsLabel'
import { DeviceLabel, deviceName } from '@/components/visitor/DeviceLabel'
import { Location } from '@/components/visitor/Location'
import { browserIcon, deviceIcon, osIcon } from '@/lib/agent-icons'
import { Button } from '@/components/ui/button'
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { Field, FieldLabel } from '@/components/ui/field'
import { SearchField } from '@/components/SearchField'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { useMinWidth } from '@/hooks/use-min-width'
import { Switch } from '@/components/ui/switch'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import type { Filter } from '@/lib/search'

import { automaticEvents, useEvents, useProperties, usePropertyValues } from './api'
import type { EventExploreItem } from './types'
import { fmt } from '@/lib/format'
import { pagesSiteProfiles } from '@/messages/pagesSiteProfiles'

type Paged<T> = T & Partial<{ total: number; total_capped: boolean }>

type EventsPageProps = {
  siteId: number
  orgId: number
  dateRange: { from: string; to: string }
  /** Zone of the project. */
  timeZone: string
  filters: Filter[]
  name: string
  /** The name in the address, which is ahead of `name` while the page loads. */
  addressName?: string
  propertyKey: string
  cursor?: string
  page: number
  showAutomatic?: boolean
  onAutomaticChange: (show: boolean) => void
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
  siteId, orgId, dateRange, timeZone, filters, name, addressName = name, propertyKey, cursor, page,
  showAutomatic = false, onAutomaticChange, onNameChange, onPropertyChange, onFirst, onNext, onPrevious, org, site, replayId, onReplayChange, app = false, toolbar,
}: EventsPageProps) {
  const t = pagesSiteProfiles.events
  const canReplay = useCapability('replay.read')
  const showTable = useMinWidth('64rem')
  const [openRows, setOpenRows] = useState<ReadonlySet<string>>(new Set())
  const automatic = automaticEvents(app, showAutomatic)
  const events = useEvents(siteId, orgId, dateRange, filters, name, automatic, cursor)
  const properties = useProperties(siteId, orgId, dateRange, name, filters, automatic)
  const values = usePropertyValues(siteId, orgId, propertyKey, dateRange, name, filters, automatic)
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

  // The key stays with the event when newer ones arrive above it. Equal events are counted from
  // the end of the list, so that a new equal one on top does not rename the others.
  const keys: string[] = []
  const equal = new Map<string, number>()
  for (const event of [...(events.data?.data ?? [])].reverse()) {
    const id = JSON.stringify({ ...event, has_replay: undefined })
    const count = equal.get(id) ?? 0
    equal.set(id, count + 1)
    keys.unshift(`${id}:${count}`)
  }

  function renderEvent(event: EventExploreItem, index: number) {
    const key = keys[index]
    const time = fmt.dateTime(event.ts, timeZone)
    const label = event.kind === 'pageview' ? (app ? t.columns.screen : t.kinds.pageview) : event.name || t.timeOnPage
    const properties = Object.entries(event.props ?? {}).map(([key, value]) => `${key}: ${value}`).join(', ') || '—'
    const replay = canReplay && org && site ? (
      <ReplayLink hasReplay={event.has_replay} org={org} site={site} sessionId={event.session_id} onOpen={onReplayChange ? (id) => onReplayChange(id) : undefined} />
    ) : null

    if (!showTable) {
      return (
        <li key={key}>
          <Card className="gap-3 py-3 wrap-anywhere">
            <CardHeader className="flex flex-wrap items-center justify-between gap-2">
              <CardTitle>{label}</CardTitle>
              <time className="text-xs text-muted-foreground" dateTime={event.ts}>{time}</time>
              {replay}
            </CardHeader>
            <CardContent className="flex min-w-0 flex-col gap-2 text-sm [&_span]:whitespace-normal">
              <p className="font-medium">{event.page || '—'}</p>
              <p>{properties}</p>
              <Location city={event.city} country={event.country} />
              <div className="flex flex-wrap gap-x-4 gap-y-2">
                <BrowserLabel value={event.browser} />
                <OsLabel value={event.os} />
                <DeviceLabel value={event.device} />
              </div>
              {!app && <dl className="flex gap-3"><dt className="text-muted-foreground">{t.columns.source}</dt><dd>{event.source || '—'}</dd></dl>}
            </CardContent>
          </Card>
        </li>
      )
    }

    // One line per event; opening a row shows its full text, also by touch and keyboard.
    const open = openRows.has(key)
    const cell = open ? 'whitespace-normal wrap-anywhere' : 'truncate'
    const toggle = () => setOpenRows((rows) => {
      const next = new Set(rows)
      if (!next.delete(key)) next.add(key)
      return next
    })

    return (
      <TableRow key={key} className={open ? 'align-top' : undefined}>
        <TableCell className="py-1">
          <div className="flex min-h-8 items-center gap-1">
            <time className={cell} title={time} dateTime={event.ts}>{time}</time>
            {replay}
          </div>
        </TableCell>
        <TableCell aria-description={event.kind === 'event' ? t.kinds.event : undefined}>
          <button type="button" aria-expanded={open} onClick={toggle} className="flex min-h-8 w-full min-w-0 items-center gap-1 rounded-sm text-start outline-none focus-visible:ring-2 focus-visible:ring-ring">
            {event.kind === 'event' && <ZapIcon aria-hidden="true" className="size-3.5 shrink-0" />}
            <span className={cell} title={label}>{label}</span>
            <ChevronDownIcon aria-hidden="true" className={open ? 'ms-auto size-3.5 shrink-0 rotate-180' : 'ms-auto size-3.5 shrink-0 text-muted-foreground'} />
          </button>
        </TableCell>
        <TableCell className={cell} title={event.page}>{event.page || '—'}</TableCell>
        <TableCell className={cell} title={properties}>{properties}</TableCell>
        <TableCell className={open ? cell : undefined}><Location truncate={!open} wrap={open} city={event.city} country={event.country} /></TableCell>
        {open ? (
          <TableCell colSpan={3} className="px-1 [&_span]:whitespace-normal [&_span]:wrap-anywhere">
            <div className="flex flex-col gap-1">
              <BrowserLabel value={event.browser} />
              <OsLabel value={event.os} />
              <DeviceLabel value={event.device} />
            </div>
          </TableCell>
        ) : (
          <>
            <TableCell className="px-1"><AgentIcon icon={browserIcon} value={event.browser} /></TableCell>
            <TableCell className="px-1"><AgentIcon icon={osIcon} value={event.os} /></TableCell>
            <TableCell className="px-1"><AgentIcon icon={deviceIcon} value={event.device} format={deviceName} /></TableCell>
          </>
        )}
        {!app && <TableCell className={cell} title={event.source}>{event.source || '—'}</TableCell>}
      </TableRow>
    )
  }

  return (
    <PageContainer>
      <PageHeader title={t.title} description={app ? t.appDescription : t.description} actions={toolbar} />
      <div className="flex flex-wrap items-end gap-4">
        <Field className="max-w-sm">
          <FieldLabel htmlFor="event-name">{t.nameLabel}</FieldLabel>
          <SearchField id="event-name" label={t.search} placeholder={t.namePlaceholder} value={addressName} onSearch={onNameChange} />
        </Field>
        {!app && (
          <div className="min-w-0 flex-[1_1_20rem]">
            <label className="flex min-h-7 items-center gap-2 text-sm font-medium">
              <Switch checked={showAutomatic} onCheckedChange={onAutomaticChange} className="rtl:[&>[data-state=checked]]:-translate-x-[calc(100%-2px)]" />
              {t.showAutomatic}
            </label>
          </div>
        )}
      </div>
      <section className="flex flex-col gap-3" aria-labelledby="properties-heading">
        <h2 id="properties-heading" className="font-medium">{t.properties}</h2>
        <div className="flex flex-wrap gap-2">
          {(properties.data ?? []).map((property) => (
            <Button
              className="h-auto min-h-8 max-w-full whitespace-normal wrap-anywhere"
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
          <div className="rounded-lg bg-card p-4 wrap-anywhere">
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
          {!showTable ? (
            <ol aria-label={t.tableLabel} className="flex flex-col gap-3">{events.data.data.map(renderEvent)}</ol>
          ) : (
            <div className="min-w-0 rounded-lg bg-card">
              <Table aria-label={t.tableLabel} className="table-fixed [&_th]:wrap-anywhere [&_th]:whitespace-normal">
                <TableHeader><TableRow>
                  <TableHead className="w-[21%]">{t.columns.time}</TableHead><TableHead>{t.columns.name}</TableHead><TableHead>{app ? t.columns.screen : t.columns.page}</TableHead>
                  <TableHead>{t.columns.properties}</TableHead><TableHead>{t.columns.location}</TableHead>
                  <TableHead className="w-8 px-1" aria-label={t.columns.browser} title={t.columns.browser}><GlobeIcon aria-hidden="true" className="mx-auto size-4" /></TableHead>
                  <TableHead className="w-8 px-1" aria-label={t.columns.os} title={t.columns.os}><MonitorIcon aria-hidden="true" className="mx-auto size-4" /></TableHead>
                  <TableHead className="w-8 px-1" aria-label={t.columns.device} title={t.columns.device}><SmartphoneIcon aria-hidden="true" className="mx-auto size-4" /></TableHead>
                  {app ? null : <TableHead>{t.columns.source}</TableHead>}
                </TableRow></TableHeader>
                <TableBody>{events.data.data.map(renderEvent)}</TableBody>
              </Table>
            </div>
          )}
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
