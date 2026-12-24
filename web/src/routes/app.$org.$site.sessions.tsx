import { hasCapability } from '@/lib/authorization'
import { createFileRoute } from '@tanstack/react-router'

import { DatePicker } from '@/components/DatePicker'
import { FilterBar } from '@/components/FilterBar'
import { ResponsiveFilters } from '@/components/ResponsiveFilters'
import { Checkbox } from '@/components/ui/checkbox'
import { Field, FieldLabel } from '@/components/ui/field'
import { SessionsPage } from '@/features/sessions/SessionsPage'
import { countryName } from '@/lib/country'
import { currentCursor, firstPage, nextPage, parseDashboardSearch, parseFilters, parsePaginationSearch, positiveSearchID, previousPage, removeFilter, replaceFilters, resolveRange, searchBoolean } from '@/lib/search'
import { en } from '@/messages/en'

import { useMe } from './app.$org'
import { interpolate } from '@/lib/i18n'
import { routePagesSite } from '@/messages/routePagesSite'

// metric, include_imported, and live are deliberate compatibility no-ops here.
// Shared navigation and old bookmarks may still send them; parsing them keeps
// those links valid while Sessions only acts on the fields used below.
export function parseSessionsSearch(search: unknown) {
  const raw = search && typeof search === 'object' ? search as Record<string, unknown> : {}
  const session = positiveSearchID(raw.session)
  const replay = positiveSearchID(raw.replay)
  return {
    ...parseDashboardSearch(raw),
    ...parsePaginationSearch(raw),
    ...(session ? { session } : {}),
    ...(raw.has_replay === undefined ? {} : { has_replay: searchBoolean(raw.has_replay) }),
    ...(replay ? { replay } : {}),
  }
}

export const Route = createFileRoute('/app/$org/$site/sessions')({
  validateSearch: parseSessionsSearch,
  component: SessionsRoute,
})

function SessionsRoute() {
  const search = Route.useSearch()
  const { org, site: siteSlug } = Route.useParams()
  const navigate = Route.useNavigate()
  const me = useMe()
  const membership = me.data?.memberships.find((item) => item.org.slug === org)
  const site = membership?.sites.find((item) =>
    item.slug === siteSlug || item.public_id === siteSlug || String(item.id) === siteSlug,
  )
  const canReplay = hasCapability(membership, 'replay.read')
  if (!site) return null

  const { filters, dropped } = parseFilters(search.f)
  const timezone = site.timezone || 'UTC'
  const toolbar = (
          <ResponsiveFilters>
          <FilterBar
            dropped={dropped}
            filterLabel={(filter) => `${filter.dimension} ${filter.operator} ${filter.values.map((value) => filter.dimension === 'country' ? countryName(value) : value).join(', ')}`}
            filters={filters}
            invalidNotice={en.dashboard.invalidFilter}
            removeLabel={(filter) => interpolate(en.dashboard.filterLabel, { dimension: filter.dimension, value: filter.values.map((value) => filter.dimension === 'country' ? countryName(value) : value).join(', ') })}
            onRemove={(index) => void navigate({ search: firstPage({ ...search, ...removeFilter(search, index) }) })}
            siteId={site.id}
            canEdit={membership?.role !== 'viewer'}
            onApply={(segmentFilters) => void navigate({ search: firstPage({ ...search, ...replaceFilters(search, segmentFilters) }) })}
          />
          <DatePicker
            timezone={timezone}
            labels={en.dashboard}
            search={search}
            onChange={(next) => void navigate({ search: firstPage({ ...search, ...next }) })}
          />
        {canReplay ? <Field className="w-auto max-sm:min-h-11" orientation="horizontal">
          <Checkbox id="sessions-has-replay" checked={search.has_replay ?? false} onCheckedChange={(checked) => void navigate({ search: firstPage({ ...search, has_replay: checked === true }) })} />
          <FieldLabel htmlFor="sessions-has-replay">{routePagesSite.sessions.hasReplay}</FieldLabel>
        </Field> : null}
          </ResponsiveFilters>
  )
  return (
    <div className="flex min-w-0 max-w-full flex-col gap-3 overflow-hidden [contain:inline-size]">
      <SessionsPage
        toolbar={toolbar}
        cursor={currentCursor(search)}
        dateRange={resolveRange(search.period, timezone, new Date(), search.from, search.to)}
        filters={filters}
        hasReplayOnly={canReplay && search.has_replay}
        org={org}
        page={search.page ?? 1}
        replayId={search.replay}
        onFirst={() => void navigate({ search: firstPage(search) })}
        onNext={(cursor) => void navigate({ search: nextPage(search, cursor) })}
        onPrevious={() => void navigate({ search: previousPage(search) })}
        onReplayChange={(replay, options) => void navigate({ search: { ...search, replay }, replace: options?.replace, resetScroll: false })}
        onSelect={(session) => void navigate({ search: { ...search, session }, resetScroll: false })}
        selectedSessionId={search.session}
        siteId={site.id}
        site={siteSlug}
      />
    </div>
  )
}
