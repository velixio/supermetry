import { pagesSiteReplay } from '@/messages/pagesSiteReplay'
import { createFileRoute } from '@tanstack/react-router'

import { PageHeader } from '@/components/PageHeader'
import { ReplaySettingsPage } from '@/components/replay/ReplaySettingsPage'
import { subPageLabel } from '@/components/Sidebar'
import { useSite } from '@/features/settings/routeContext'

export const Route = createFileRoute('/app/$org/$site/settings/replay')({ component: ReplaySettingsRoute })

function ReplaySettingsRoute() {
  const { org, site: siteSlug } = Route.useParams()
  const { membership, site } = useSite(org, siteSlug)
  if (!membership || !site) return null
  if (membership?.replay_visible === false) return <p role="status">{pagesSiteReplay.hidden}</p>
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <PageHeader title={subPageLabel('replay')} />
      <ReplaySettingsPage editable={membership.role === 'owner' || membership.role === 'admin'} siteId={site.id} />
    </div>
  )
}
