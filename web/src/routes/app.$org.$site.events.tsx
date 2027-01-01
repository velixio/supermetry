import { resolveSite } from '@/lib/matchSite'
import { createFileRoute } from '@tanstack/react-router'

import { DatePicker } from '@/components/DatePicker'
import { FilterBar } from '@/components/FilterBar'
import { automaticEvents } from '@/features/events/api'
import { EventsPage } from '@/features/events/EventsPage'
import {
  addFilter,
  currentCursor,
  firstPage,
  nextPage,
  parseDashboardSearch,
  parsePaginationSearch,
  parseFilters,
  positiveSearchID,
  previousPage,
  removeFilter,
  replaceFilters,
  resolveRange,
  searchString,
} from '@/lib/search'
import { en } from '@/messages/en'

import { useMe } from './app.$org'
import { GoalFilterPage } from '@/features/goals/GoalFilterNotice'
import { isGoalFilter } from '@/features/goals/goalNames'
import { pagesSiteProfiles } from '@/messages/pagesSiteProfiles'

function parseEventsSearch(value: unknown) {
  const raw = value && typeof value === 'object' ? value as Record<string, unknown> : {}
  return {
    ...parseDashboardSearch(raw),
    ...parsePaginationSearch(raw),
    name: searchString(raw.name),
    ...(raw.automatic === 'show' ? { automatic: 'show' as const } : {}),
    property: searchString(raw.property),
    ...(positiveSearchID(raw.replay) ? { replay: positiveSearchID(raw.replay) } : {}),
  }
}

export const Route = createFileRoute('/app/$org/$site/events')({
  validateSearch: parseEventsSearch,
  component: EventsRoute,
})

function EventsRoute() {
  const search = Route.useSearch()
  const { org, site: siteSlug } = Route.useParams()
  const navigate = Route.useNavigate()
  const me = useMe()
  const membership = me.data?.memberships.find((item) => item.org.slug === org)
  const site = resolveSite(membership?.sites, siteSlug)
  if (!membership || !site) return null

  const { filters, dropped } = parseFilters(search.f)
  const dateRange = resolveRange(search.period, site.timezone || 'UTC', new Date(), search.from, search.to)

  const toolbar = (
    <>
      <FilterBar
        automatic={automaticEvents(site.kind === 'app', search.automatic === 'show')}
        canEdit={membership.role !== 'viewer'}
        dateRange={dateRange}
        dropped={dropped}
        goals={false}
        filters={filters}
        invalidNotice={en.dashboard.invalidFilter}
        orgId={membership.org.id}
        siteId={site.id}
        onAdd={(filter) => void navigate({ search: firstPage({ ...search, f: addFilter(search, filter).f }) })}
        onApply={(next) => void navigate({ search: firstPage({ ...search, f: replaceFilters(search, next).f }) })}
        onRemove={(index) => void navigate({ search: firstPage({ ...search, f: removeFilter(search, index).f }) })}
      />
      <DatePicker
        timezone={site.timezone || 'UTC'}
        labels={en.dashboard}
        search={search}
        onChange={(next) => void navigate({ search: firstPage({ ...search, ...next }) })}
      />
    </>
  )

  // The server answers this report only without a filter by a goal.
  if (filters.some(isGoalFilter)) return <GoalFilterPage title={pagesSiteProfiles.events.title} toolbar={toolbar} problem="unsupported" />

  return (
    <div className="flex min-w-0 flex-col gap-3">
      <EventsPage
        toolbar={toolbar}
        cursor={currentCursor(search)}
        dateRange={dateRange}
        timeZone={site.timezone || 'UTC'}
        filters={filters}
        name={search.name}
        orgId={membership.org.id}
        showAutomatic={search.automatic === 'show'}
        onAutomaticChange={(show) => void navigate({ search: firstPage({ ...search, automatic: show ? 'show' as const : undefined, property: '' }) })}
        app={site.kind === 'app'}
        org={org}
        replayId={search.replay}
        propertyKey={search.property}
        siteId={site.id}
        site={siteSlug}
        page={search.page ?? 1}
        onFirst={() => void navigate({ search: firstPage(search) })}
        onNameChange={(name) => void navigate({ search: firstPage({ ...search, name }) })}
        onNext={(cursor) => void navigate({ search: nextPage(search, cursor) })}
        onPrevious={() => void navigate({ search: previousPage(search) })}
        onPropertyChange={(property) => void navigate({ search: { ...search, property } })}
        onReplayChange={(replay, options) => void navigate({ search: { ...search, replay }, replace: options?.replace, resetScroll: false })}
      />
    </div>
  )
}
