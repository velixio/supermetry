import { createFileRoute } from '@tanstack/react-router'

import { appSearchInput, parseAppSearch } from '@/features/apps/search'
import { PerformanceOverview } from '@/features/apps/performance/PerformanceOverview'
import { useSite } from '@/features/settings/routeContext'
import { routePages } from '@/messages/routePages'

export const Route = createFileRoute('/app/$org/$site/performance/')({
  validateSearch: appSearchInput,
  component: PerformanceRoute,
})

function PerformanceRoute() {
  const { org, site: slug } = Route.useParams()
  const search = parseAppSearch(Route.useSearch())
  const navigate = Route.useNavigate()
  const { site } = useSite(org, slug)
  if (!site || site.kind !== 'app') return <p className="text-sm text-muted-foreground">{routePages.appsOnly}</p>
  return (
    <PerformanceOverview
      org={org} site={slug} siteId={site.id} timezone={site.timezone ?? 'UTC'} search={search}
      onSearch={(next) => void navigate({ search: appSearchInput({ ...next }) })}
    />
  )
}
