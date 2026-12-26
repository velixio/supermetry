import { createFileRoute } from '@tanstack/react-router'

import { ReleaseCompare } from '@/features/apps/ReleaseCompare'
import { appSearchInput, parseAppSearch, text } from '@/features/apps/search'
import { useSite } from '@/features/settings/routeContext'
import { routePages } from '@/messages/routePages'

export const Route = createFileRoute('/app/$org/$site/releases_/compare')({
  validateSearch: (search: Record<string, unknown>) => ({ ...appSearchInput(search), a: text(search.a), b: text(search.b) }),
  component: ReleaseCompareRoute,
})

function ReleaseCompareRoute() {
  const { org, site: slug } = Route.useParams()
  const raw = Route.useSearch()
  const search = parseAppSearch(raw)
  const navigate = Route.useNavigate()
  const { site } = useSite(org, slug)
  if (!site || site.kind !== 'app') return <p className="text-sm text-muted-foreground">{routePages.appsOnly}</p>
  return (
    <ReleaseCompare
      org={org} site={slug} siteId={site.id} timezone={site.timezone ?? 'UTC'} search={search} a={raw.a ?? ''} b={raw.b ?? ''}
      onSearch={(next) => void navigate({ search: { ...appSearchInput({ ...next }), a: raw.a, b: raw.b } })}
    />
  )
}
