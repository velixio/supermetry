import { CircleHelpIcon, GlobeIcon, MonitorIcon, SmartphoneIcon, ZapIcon } from 'lucide-react'
import { useCapability } from '@/lib/authorization'
import { FeatureEmptyState } from '@/features/onboarding/FeatureEmptyState'
import { useEffect, useId, useState, type FormEvent, type ReactNode } from 'react'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { ErrorState } from '@/components/ErrorState'
import { ListPager } from '@/components/ListPager'
import { ReplayLink } from '@/components/replay/ReplayLink'
import { TimesIn } from '@/components/TimesIn'
import { ReplayOverlay, type ReplayOverlayRow } from '@/components/replay/ReplayOverlay'
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/ui/tooltip'
import { deviceName } from '@/components/visitor/DeviceLabel'
import { Location } from '@/components/visitor/Location'
import { browserIcon, deviceIcon, osIcon } from '@/lib/agent-icons'
import { shell } from '@/messages/shell'
import { Button } from '@/components/ui/button'
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { Field, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import type { Filter } from '@/lib/search'

import { automaticEvents, useEvents, useProperties, usePropertyValues } from './api'
import type { EventExploreItem } from './types'
import { fmt } from '@/lib/format'
import { pagesSiteProfiles } from '@/messages/pagesSiteProfiles'

function AgentIcon({ value, icon, format }: { value?: string; icon: (value: string) => string; format?: (value: string) => string }) {
  const labelId = useId()
  const raw = value?.trim() ?? ''
  const src = icon(raw)
  const label = !raw || raw === 'Unknown' ? shell.unknown : format ? format(raw) : raw
  return (
    <TooltipProvider>
      <Tooltip>
        <TooltipTrigger asChild>
          <span role="img" aria-labelledby={labelId} tabIndex={0} className="flex size-6 items-center justify-center rounded-sm focus-visible:ring-2 focus-visible:ring-ring">
            <span id={labelId} className="sr-only">{label}</span>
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
  siteId, orgId, dateRange, timeZone, filters, name, propertyKey, cursor, page,
  showAutomatic = false, onAutomaticChange, onNameChange, onPropertyChange, onFirst, onNext, onPrevious, org, site, replayId, onReplayChange, app = false, toolbar,
}: EventsPageProps) {
  const t = pagesSiteProfiles.events
  const canReplay = useCapability('replay.read')
  const [draftName, setDraftName] = useState(name)
  useEffect(() => setDraftName(name), [name])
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

  function submitName(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    onNameChange(draftName.trim())
  }

  return (
    <PageContainer>
      <PageHeader title={t.title} description={app ? t.appDescription : t.description} actions={toolbar} />
      <div className="flex flex-wrap items-end gap-4">
        <form className="w-full max-w-sm" onSubmit={submitName}>
          <Field>
            <FieldLabel htmlFor="event-name">{t.nameLabel}</FieldLabel>
            <Input id="event-name" type="search" enterKeyHint="search" placeholder={t.namePlaceholder} value={draftName} onChange={(event) => setDraftName(event.target.value)} />
          </Field>
        </form>
        {!app && (
          <div className="min-w-0 flex-[1_1_20rem]">
            <label className="flex min-h-7 items-center gap-2 text-sm font-medium">
              <Switch checked={showAutomatic} onCheckedChange={onAutomaticChange} className="rtl:[&>[data-state=checked]]:-translate-x-[calc(100%-2px)]" />
              {t.showAutomatic}
            </label>
            <p className="text-xs text-muted-foreground">{t.exportScope}</p>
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
        <div className="overflow-x-auto rounded-lg bg-card">
          <Table aria-label={t.tableLabel} className="min-w-[54rem] wrap-anywhere [&_th]:whitespace-normal [&_td]:whitespace-normal [&_td>span]:whitespace-normal [&_td>span]:gap-1">
            <TableHeader><TableRow>
              <TableHead>{t.columns.time}</TableHead><TableHead>{t.columns.name}</TableHead><TableHead>{app ? t.columns.screen : t.columns.page}</TableHead>
              <TableHead>{t.columns.properties}</TableHead><TableHead>{t.columns.location}</TableHead>
              <TableHead className="w-8 px-1" aria-label={t.columns.browser} title={t.columns.browser}><GlobeIcon aria-hidden="true" className="mx-auto size-4" /></TableHead>
              <TableHead className="w-8 px-1" aria-label={t.columns.os} title={t.columns.os}><MonitorIcon aria-hidden="true" className="mx-auto size-4" /></TableHead>
              <TableHead className="w-8 px-1" aria-label={t.columns.device} title={t.columns.device}><SmartphoneIcon aria-hidden="true" className="mx-auto size-4" /></TableHead>
              {app ? null : <TableHead>{t.columns.source}</TableHead>}
            </TableRow></TableHeader>
            <TableBody>{(events.data.data as EventRow[]).map((event, index) => (
              <TableRow key={`${event.ts}:${event.name}:${event.page}:${index}`}>
                <TableCell>
                  <div className="flex min-w-24 items-center gap-1">
                    <time dateTime={event.ts}>{fmt.dateTime(event.ts, timeZone)}</time>
                    {canReplay && org && site ? <ReplayLink hasReplay={event.has_replay} org={org} site={site} sessionId={event.session_id} onOpen={onReplayChange ? (id) => onReplayChange(id) : undefined} /> : null}
                  </div>
                </TableCell>
                <TableCell aria-description={event.kind === 'event' ? t.kinds.event : undefined}>
                  {event.kind === 'pageview' ? (app ? t.columns.screen : t.kinds.pageview) : (
                    <span className="flex max-w-44 items-center gap-1" title={t.kinds.event}>
                      <ZapIcon aria-hidden="true" className="size-3.5 shrink-0" />
                      {event.name || <span className="text-muted-foreground">{t.timeOnPage}</span>}
                    </span>
                  )}
                </TableCell>
                <TableCell><div className="max-w-56">{event.page || '—'}</div></TableCell>
                <TableCell>
                  {event.props ? <div className="flex max-w-48 flex-wrap gap-x-2">
                    {Object.entries(event.props).map(([key, value]) => <span key={key}>{key}: {value}</span>)}
                  </div> : '—'}
                </TableCell>
                <TableCell><Location city={event.city} country={event.country} /></TableCell>
                <TableCell className="px-1"><AgentIcon icon={browserIcon} value={event.browser} /></TableCell>
                <TableCell className="px-1"><AgentIcon icon={osIcon} value={event.os} /></TableCell>
                <TableCell className="px-1"><AgentIcon icon={deviceIcon} value={event.device} format={deviceName} /></TableCell>
                {app ? null : <TableCell><div className="max-w-32">{event.source || '—'}</div></TableCell>}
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
