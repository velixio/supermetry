import { createFileRoute } from '@tanstack/react-router'

import { DatePicker } from '@/components/DatePicker'
import { FilterBar } from '@/components/FilterBar'
import { EventsPage } from '@/features/events/EventsPage'
import { countryName } from '@/lib/country'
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
} from '@/lib/search'
import { en } from '@/messages/en'

import { useMe } from './app.$org'
import { interpolate } from '@/lib/i18n'

function parseEventsSearch(value: unknown) {
  const raw = value && typeof value === 'object' ? value as Record<string, unknown> : {}
  return {
    ...parseDashboardSearch(raw),
    ...parsePaginationSearch(raw),
    name: typeof raw.name === 'string' ? raw.name : '',
    property: typeof raw.property === 'string' ? raw.property : '',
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
  const site = membership?.sites.find((item) =>
    item.slug === siteSlug || item.public_id === siteSlug || String(item.id) === siteSlug,
  )
  if (!membership || !site) return null

  const { filters, dropped } = parseFilters(search.f)
  const dateRange = resolveRange(search.period, site.timezone || 'UTC', new Date(), search.from, search.to)

  const toolbar = (
    <>
      <FilterBar
        canEdit={membership.role !== 'viewer'}
        dateRange={dateRange}
        dropped={dropped}
        filterLabel={(filter) => `${filter.dimension} ${filter.operator} ${filter.values.map((value) => filter.dimension === 'country' ? countryName(value) : value).join(', ')}`}
        filters={filters}
        invalidNotice={en.dashboard.invalidFilter}
        orgId={membership.org.id}
        removeLabel={(filter) => interpolate(en.dashboard.filterLabel, { dimension: filter.dimension, value: filter.values.map((value) => filter.dimension === 'country' ? countryName(value) : value).join(', ') })}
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

  return (
    <div className="flex min-w-0 flex-col gap-3">
      <EventsPage
        toolbar={toolbar}
        cursor={currentCursor(search)}
        dateRange={dateRange}
        filters={filters}
        name={search.name}
        orgId={membership.org.id}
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
