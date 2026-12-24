import { createFileRoute } from '@tanstack/react-router'

import { DatePicker } from '@/components/DatePicker'
import { FunnelsPage } from '@/features/funnels/FunnelsPage'
import { dashboardSearch, resolveRange } from '@/lib/search'
import { en } from '@/messages/en'

import { useMe } from './app.$org'

export const Route = createFileRoute('/app/$org/$site/funnels/')({
  validateSearch: (search) => dashboardSearch.parse(search),
  component: FunnelsRoute,
})

function FunnelsRoute() {
  const search = Route.useSearch()
  const navigate = Route.useNavigate()
  const { org, site: siteSlug } = Route.useParams()
  const me = useMe()
  const membership = me.data?.memberships.find((item) => item.org.slug === org)
  const site = membership?.sites.find((item) =>
    item.slug === siteSlug || item.public_id === siteSlug || String(item.id) === siteSlug,
  )
  if (!site) return null

  const timezone = site.timezone || 'UTC'
  const dateRange = resolveRange(search.period, timezone, new Date(), search.from, search.to)
  return (
    <FunnelsPage
      toolbar={<DatePicker timezone={timezone} dateRange={dateRange} labels={en.dashboard} search={search} onChange={(next) => void navigate({ search: next })} />}
      app={site.kind === 'app'}
      dateRange={dateRange}
      siteId={site.id}
      canEdit={membership?.role !== 'viewer'}
      orgId={membership?.org.id}
    />
  )
}
