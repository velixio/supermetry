import { createFileRoute, useLocation } from '@tanstack/react-router'
import { useEffect } from 'react'

import { readOrder, rememberOrder } from '@/lib/listOrder'
import { IssuesTable } from '@/features/apps/IssuesTable'
import { appIssuesSearchInput, parseAppIssuesSearch } from '@/features/apps/search'
import { useSite } from '@/features/settings/routeContext'
import { hasCapability } from '@/lib/authorization'
import { isAnonymousTracking } from '@/lib/tracking-policy'
import { routePages } from '@/messages/routePages'

export const Route = createFileRoute('/app/$org/$site/issues/')({
  validateSearch: (raw) => ({ ...appIssuesSearchInput(raw), ...(raw.sort === undefined ? { sort: undefined } : {}) }),
  component: IssuesRoute,
})

function IssuesRoute() {
  const { org, site: slug } = Route.useParams()
  const raw = Route.useSearch()
  const addressQuery = useLocation({ select: (location) => appIssuesSearchInput(location.search as Record<string, unknown>).q ?? '' })
  const key = `issues.${org}.${slug}`
  const search = parseAppIssuesSearch({ ...raw, sort: raw.sort ?? readOrder(key) })
  const navigate = Route.useNavigate()
  useEffect(() => {
    if (!raw.sort) void navigate({ replace: true, search: (prev) => ({ ...prev, sort: search.sort }) })
  }, [navigate, raw.sort, search.sort])
  const { site, membership } = useSite(org, slug)
  if (!site || site.kind !== 'app') return <p className="text-sm text-muted-foreground">{routePages.appsOnly}</p>
  return (
    <IssuesTable
      org={org} site={slug} siteId={site.id} timezone={site.timezone ?? 'UTC'} search={search} addressQuery={addressQuery} canEdit={membership?.role !== 'viewer'}
      canSearchUsers={hasCapability(membership, 'profiles.read') && !isAnonymousTracking(site)}
      onSearch={(next) => {
        if (next.sort !== search.sort) rememberOrder(key, next.sort)
        void navigate({ search: appIssuesSearchInput({ ...next }) })
      }}
    />
  )
}
