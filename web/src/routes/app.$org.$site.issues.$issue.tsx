import { createFileRoute } from '@tanstack/react-router'

import { IssueDetail } from '@/features/apps/IssueDetail'
import { appSearchInput, parseAppSearch } from '@/features/apps/search'
import { useSite } from '@/features/settings/routeContext'
import { routePages } from '@/messages/routePages'

export const Route = createFileRoute('/app/$org/$site/issues/$issue')({
  validateSearch: appSearchInput,
  component: IssueDetailRoute,
})

function IssueDetailRoute() {
  const { org, site: slug, issue } = Route.useParams()
  const search = parseAppSearch(Route.useSearch())
  const navigate = Route.useNavigate()
  const { membership, site } = useSite(org, slug)
  const issueId = Number(issue)
  if (!site || site.kind !== 'app' || !Number.isInteger(issueId)) return <p className="text-sm text-muted-foreground">{routePages.appsOnly}</p>
  return <IssueDetail key={issueId} org={org} site={slug} siteId={site.id} issueId={issueId} timezone={site.timezone ?? 'UTC'} search={search} onSearch={(next) => void navigate({ search: appSearchInput({ ...next }) })} canEdit={membership?.role !== 'viewer'} />
}
