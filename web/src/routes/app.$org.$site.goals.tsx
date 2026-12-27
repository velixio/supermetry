import { resolveSite } from '@/lib/matchSite'
import { createFileRoute } from '@tanstack/react-router'

import { DatePicker } from '@/components/DatePicker'
import { GoalsPage } from '@/features/goals/GoalsPage'
import { periodSearch, resolveRange } from '@/lib/search'
import { en } from '@/messages/en'

import { useMe } from './app.$org'

export const Route = createFileRoute('/app/$org/$site/goals')({
  validateSearch: (search) => periodSearch.parse(search),
  component: GoalsRoute,
})

function GoalsRoute() {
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
    <GoalsPage
      key={site.id}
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
