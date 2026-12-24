import { createFileRoute } from '@tanstack/react-router'

import { DatePicker } from '@/components/DatePicker'
import { FilterBar } from '@/components/FilterBar'
import { JourneysPage } from '@/features/journeys/JourneysPage'
import { countryName } from '@/lib/country'
import { boundedSearchInteger, parseDashboardSearch, parseFilters, removeFilter, replaceFilters, resolveRange, searchEnum } from '@/lib/search'
import { en } from '@/messages/en'

import { useMe } from './app.$org'
import { interpolate } from '@/lib/i18n'

function parseJourneysSearch(value: unknown) {
  const raw = value && typeof value === 'object' ? value as Record<string, unknown> : {}
  return {
    ...parseDashboardSearch(raw),
    direction: searchEnum(raw.direction, ['start', 'end'] as const, 'start'),
    path: typeof raw.path === 'string' ? raw.path : '',
    steps: boundedSearchInteger(raw.steps, 2, 5, 3),
  }
}

export const Route = createFileRoute('/app/$org/$site/journeys')({
  validateSearch: parseJourneysSearch,
  component: JourneysRoute,
})

function JourneysRoute() {
  const search = Route.useSearch()
  const { org, site: siteSlug } = Route.useParams()
  const navigate = Route.useNavigate()
  const me = useMe()
  const membership = me.data?.memberships.find((item) => item.org.slug === org)
  const site = membership?.sites.find((item) =>
    item.slug === siteSlug || item.public_id === siteSlug || String(item.id) === siteSlug,
  )
  if (!site) return null

  const { filters, dropped } = parseFilters(search.f)
  const updateDashboardSearch = (next: typeof search) => void navigate({ search: next })
  const timezone = site.timezone || 'UTC'

  const toolbar = (
    <>
      <FilterBar
        dropped={dropped}
        filterLabel={(filter) => `${filter.dimension} ${filter.operator} ${filter.values.map((value) => filter.dimension === 'country' ? countryName(value) : value).join(', ')}`}
        filters={filters}
        invalidNotice={en.dashboard.invalidFilter}
        removeLabel={(filter) => interpolate(en.dashboard.filterLabel, { dimension: filter.dimension, value: filter.values.map((value) => filter.dimension === 'country' ? countryName(value) : value).join(', ') })}
        onRemove={(index) => void navigate({ search: { ...search, ...removeFilter(search, index) } })}
        siteId={site.id}
        canEdit={membership?.role !== 'viewer'}
        onApply={(segmentFilters) => void navigate({ search: { ...search, ...replaceFilters(search, segmentFilters) } })}
      />
      <DatePicker
        timezone={timezone}
        labels={en.dashboard}
        search={search}
        onChange={(next) => updateDashboardSearch({ ...search, ...next })}
      />
    </>
  )

  return (
    <div className="flex min-w-0 flex-col gap-3">
      <JourneysPage
        toolbar={toolbar}
        dateRange={resolveRange(search.period, timezone, new Date(), search.from, search.to)}
        direction={search.direction}
        filters={filters}
        path={search.path}
        siteId={site.id}
        steps={search.steps}
        app={site.kind === 'app'}
        onControlsChange={(controls) => void navigate({ search: { ...search, ...controls } })}
      />
    </div>
  )
}
