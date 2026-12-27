import { resolveSite } from '@/lib/matchSite'
import { createFileRoute } from '@tanstack/react-router'

import { DatePicker } from '@/components/DatePicker'
import { FunnelsPage } from '@/features/funnels/FunnelsPage'
import { periodSearch, resolveRange } from '@/lib/search'
import { en } from '@/messages/en'

import { useMe } from './app.$org'

export const Route = createFileRoute('/app/$org/$site/funnels/')({
  validateSearch: (search) => periodSearch.parse(search),
  component: FunnelsRoute,
})

function FunnelsRoute() {
  const search = Route.useSearch()
  const navigate = Route.useNavigate()
  const { org, site: siteSlug } = Route.useParams()
  const me = useMe()
  const membership = me.data?.memberships.find((item) => item.org.slug === org)
  const site = resolveSite(membership?.sites, siteSlug)
  if (!site) return null

  const timezone = site.timezone || 'UTC'
  const dateRange = resolveRange(search.period, timezone, new Date(), search.from, search.to)
  return (
    <FunnelsPage
      key={site.id}
      onSelect={(id) => void navigate({ to: '/app/$org/$site/funnels/$id', params: { org, site: siteSlug, id: String(id) }, search: true })}
      toolbar={<DatePicker timezone={timezone} dateRange={dateRange} labels={en.dashboard} search={search} onChange={(next) => void navigate({ search: next })} />}
      app={site.kind === 'app'}
      dateRange={dateRange}
      siteId={site.id}
      canEdit={membership?.role !== 'viewer'}
      orgId={membership?.org.id}
    />
  )
}
