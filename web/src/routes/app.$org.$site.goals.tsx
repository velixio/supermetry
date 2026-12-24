import { createFileRoute } from '@tanstack/react-router'

import { DatePicker } from '@/components/DatePicker'
import { GoalsPage } from '@/features/goals/GoalsPage'
import { dashboardSearch, resolveRange } from '@/lib/search'
import { en } from '@/messages/en'

import { useMe } from './app.$org'

export const Route = createFileRoute('/app/$org/$site/goals')({
  validateSearch: (search) => dashboardSearch.parse(search),
  component: GoalsRoute,
})

function GoalsRoute() {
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
    <GoalsPage
      toolbar={<DatePicker timezone={timezone} dateRange={dateRange} labels={en.dashboard} search={search} onChange={(next) => void navigate({ search: next })} />}
      dateRange={dateRange}
      siteId={site.id}
      canEdit={membership?.role !== 'viewer'}
      orgId={membership?.org.id}
      timezone={timezone}
      revenueCurrency={site.revenue_currency}
      revenueCurrencyState={site.revenue_currency_state}
    />
  )
}
