import { useEffect } from 'react'
import { getRouteApi, useRouter } from '@tanstack/react-router'

import { canCreateSites } from '@/components/Sidebar'
import { en } from '@/messages/en'
import type { Me } from '@/routes/app.$org'

import { landingTarget } from './landingTarget'
import { SitesOverview } from './SitesOverview'

const route = getRouteApi('/app/')

export function SitesOverviewLanding({ me }: { me: Me }) {
  const router = useRouter()
  const search = route.useSearch()
  const navigate = route.useNavigate()
  const target = landingTarget(me)

  useEffect(() => {
    if (target) router.history.replace(target)
  }, [router, target])

  if (target) return <p className="text-sm text-muted-foreground" role="status">{en.loadingDashboard}</p>

  return (
    <SitesOverview
      canAdd={me.memberships.some((item) => canCreateSites(item.role))}
      orgs={me.memberships.map((item) => ({ ...item.org, canCreate: canCreateSites(item.role) }))}
      org={search.org ?? ''}
      period={search.period ?? '24h'}
      query={search.q ?? ''}
      sort={search.sort ?? 'visitors'}
      view={me.preferences?.sites_view ?? 'cards'}
      onSearchChange={(q) => void navigate({ search: { ...search, q } })}
      onClearFilters={() => void navigate({ search: { ...search, q: undefined, org: undefined } })}
      onOrgChange={(org) => void navigate({ search: { ...search, org } })}
      onPeriodChange={(period) => void navigate({ search: { ...search, period } })}
      onSortChange={(sort) => void navigate({ search: { ...search, sort } })}
    />
  )
}
