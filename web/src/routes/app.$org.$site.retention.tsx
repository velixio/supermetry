import { resolveSite } from '@/lib/matchSite'
import { createFileRoute } from '@tanstack/react-router'

import { DatePicker } from '@/components/DatePicker'
import { FilterBar } from '@/components/FilterBar'
import { RetentionPage } from '@/features/retention/RetentionPage'
import { parseDashboardSearch, parseFilters, removeFilter, replaceFilters, resolveRange } from '@/lib/search'
import { en } from '@/messages/en'

import { useMe } from './app.$org'
import { isCohortFilter, UnsupportedCohortPage } from '@/features/cohorts/FilterBarCohorts'
import { GoalFilterPage } from '@/features/goals/GoalFilterNotice'
import { isGoalFilter } from '@/features/goals/goalNames'
import { pagesReportRetention } from '@/messages/pagesReportRetention'

function parseRetentionSearch(value: unknown) {
  const raw = value && typeof value === 'object' ? value as Record<string, unknown> : {}
  const identity = raw.identity === 'anonymous' || raw.identity === 'profile' ? raw.identity : undefined
  return {
    ...parseDashboardSearch(raw),
    interval: raw.interval === 'day' || raw.interval === 'week' || raw.interval === 'month' ? raw.interval : undefined,
    identity,
  } as const
}

export const Route = createFileRoute('/app/$org/$site/retention')({
  validateSearch: parseRetentionSearch,
  component: RetentionRoute,
})

function RetentionRoute() {
  const search = Route.useSearch()
  const { org, site: siteSlug } = Route.useParams()
  const navigate = Route.useNavigate()
  const me = useMe()
  const membership = me.data?.memberships.find((item) => item.org.slug === org)
  const site = resolveSite(membership?.sites, siteSlug)
  if (!site) return null

  const { filters, dropped } = parseFilters(search.f)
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
        onChange={(next) => void navigate({ search: { ...search, ...next } })}
      />
    </>
  )

  const dateRange = resolveRange(search.period, timezone, new Date(), search.from, search.to)
  // Days of a long range make a wide table of nearly empty cells.
  const long = Date.parse(dateRange.to) - Date.parse(dateRange.from) >= 27 * 24 * 60 * 60 * 1000

  if (filters.some(isCohortFilter)) return <UnsupportedCohortPage title={pagesReportRetention.page.title} toolbar={toolbar} />
  if (filters.some(isGoalFilter)) return <GoalFilterPage title={pagesReportRetention.page.title} toolbar={toolbar} problem="unsupported" />

  return (
    <div className="flex min-w-0 flex-col gap-3">
      <RetentionPage
        toolbar={toolbar}
        dateRange={dateRange}
        filters={filters}
        identity={search.identity}
        interval={search.interval ?? (long ? 'week' : 'day')}
        app={site.kind === 'app'}
        profilesEnabled={Boolean(site.profiles_enabled)}
        siteId={site.id}
        onIdentityChange={(identity) => void navigate({ search: { ...search, identity } })}
        onIntervalChange={(interval) => void navigate({ search: { ...search, interval } })}
      />
    </div>
  )
}
