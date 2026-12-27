import { resolveSite } from '@/lib/matchSite'
import { createFileRoute, useMatch, useNavigate } from '@tanstack/react-router'

import { DatePicker } from '@/components/DatePicker'
import { FunnelsPage } from '@/features/funnels/FunnelsPage'
import { periodSearch, resolveRange } from '@/lib/search'
import { en } from '@/messages/en'

import { useMe } from './app.$org'

export const Route = createFileRoute('/app/$org/$site/funnels')({
  validateSearch: (search) => periodSearch.parse(search),
  component: FunnelsRoute,
})

function FunnelsRoute() {
  const search = Route.useSearch()
  const { org, site: siteSlug } = Route.useParams()
  const id = useMatch({ from: '/app/$org/$site/funnels/$id', shouldThrow: false })?.params.id
  const navigate = useNavigate({ from: id === undefined ? Route.fullPath : '/app/$org/$site/funnels/$id' })
  const funnelId = id === undefined || id === 'new' ? id : Number(id) || 0
  const me = useMe()
  const membership = me.data?.memberships.find((item) => item.org.slug === org)
  const site = resolveSite(membership?.sites, siteSlug)
  if (!site) return null

  const timezone = site.timezone || 'UTC'
  const dateRange = resolveRange(search.period, timezone, new Date(), search.from, search.to)
  return (
    <FunnelsPage
      key={site.id}
      funnelId={funnelId}
      onSelect={(next) => void navigate({
        to: '/app/$org/$site/funnels/$id',
        params: { org, site: siteSlug, id: String(next) },
        search: true,
        replace: funnelId === 'new',
        resetScroll: false,
      })}
      toolbar={<DatePicker timezone={timezone} dateRange={dateRange} labels={en.dashboard} search={search} onChange={(next) => void navigate({ search: next })} />}
      app={site.kind === 'app'}
      dateRange={dateRange}
      siteId={site.id}
      canEdit={membership?.role !== 'viewer'}
      orgId={membership?.org.id}
    />
  )
}
