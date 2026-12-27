import { createFileRoute } from '@tanstack/react-router'

import { ReleaseDetail } from '@/features/apps/ReleaseDetail'
import { appSearchInput, parseAppSearch } from '@/features/apps/search'
import { useSite } from '@/features/settings/routeContext'
import { routePages } from '@/messages/routePages'

export const Route = createFileRoute('/app/$org/$site/releases_/$release')({
  validateSearch: appSearchInput,
  component: ReleaseDetailRoute,
})

function ReleaseDetailRoute() {
  const { org, site: slug, release } = Route.useParams()
  const search = parseAppSearch(Route.useSearch())
  const navigate = Route.useNavigate()
  const { site } = useSite(org, slug)
  if (!site || site.kind !== 'app') return <p className="text-sm text-muted-foreground">{routePages.appsOnly}</p>
  return (
    <ReleaseDetail
      org={org} site={slug} siteId={site.id} timezone={site.timezone ?? 'UTC'} search={{ ...search, release }} release={release}
      onSearch={({ release: selected, ...filters }) => {
        const params = { org, site: slug }
        const search = appSearchInput(filters)
        if (selected) {
          void navigate({ to: '/app/$org/$site/releases/$release', params: { ...params, release: selected }, search })
        } else {
          void navigate({ to: '/app/$org/$site/releases', params, search })
        }
      }}
    />
  )
}
