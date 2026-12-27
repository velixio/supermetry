import { resolveSite } from '@/lib/matchSite'
import { createFileRoute } from '@tanstack/react-router'

import { DatePicker } from '@/components/DatePicker'
import { FilterBar } from '@/components/FilterBar'
import { JourneysPage } from '@/features/journeys/JourneysPage'
import { boundedSearchInteger, parseDashboardSearch, parseFilters, removeFilter, replaceFilters, resolveRange, searchEnum, searchString } from '@/lib/search'
import { en } from '@/messages/en'

import { useMe } from './app.$org'
import { isCohortFilter, UnsupportedCohortPage } from '@/features/cohorts/FilterBarCohorts'
import { GoalFilterPage } from '@/features/goals/GoalFilterNotice'
import { isGoalFilter } from '@/features/goals/goalNames'
import { mainJourneys } from '@/messages/mainJourneys'

function parseJourneysSearch(value: unknown) {
  const raw = value && typeof value === 'object' ? value as Record<string, unknown> : {}
  return {
    ...parseDashboardSearch(raw),
    direction: searchEnum(raw.direction, ['start', 'end'] as const, 'start'),
    path: searchString(raw.path),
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
  const site = resolveSite(membership?.sites, siteSlug)
  if (!site) return null

  const { filters, dropped } = parseFilters(search.f)
  const updateDashboardSearch = (next: typeof search) => void navigate({ search: next })
  const timezone = site.timezone || 'UTC'

  const toolbar = (
    <>
      <FilterBar
        dropped={dropped}
        goals={false}
        cohorts={false}
        filters={filters}
        invalidNotice={en.dashboard.invalidFilter}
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

  if (filters.some(isCohortFilter)) return <UnsupportedCohortPage title={mainJourneys.title} toolbar={toolbar} />
  if (filters.some(isGoalFilter)) return <GoalFilterPage title={mainJourneys.title} toolbar={toolbar} problem="unsupported" />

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
