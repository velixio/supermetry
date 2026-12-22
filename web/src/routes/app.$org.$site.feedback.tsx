import { createFileRoute } from '@tanstack/react-router'

import { FeedbackPage } from '@/features/apps/FeedbackPage'
import { feedbackSearchInput } from '@/features/apps/search'
import { useSite } from '@/features/settings/routeContext'
import { routePages } from '@/messages/routePages'

export const Route = createFileRoute('/app/$org/$site/feedback')({
  validateSearch: feedbackSearchInput,
  component: FeedbackRoute,
})

function FeedbackRoute() {
  const { org, site: slug } = Route.useParams()
  const { show } = Route.useSearch()
  const navigate = Route.useNavigate()
  const { site } = useSite(org, slug)
  if (!site || site.kind !== 'app') return <p className="text-sm text-muted-foreground">{routePages.appsOnly}</p>
  return (
    <FeedbackPage
      org={org} site={slug} siteId={site.id} timezone={site.timezone ?? 'UTC'} filter={show ?? 'all'}
      onFilter={(next) => void navigate({ search: feedbackSearchInput({ show: next }) })}
    />
  )
}
