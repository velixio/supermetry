import { createFileRoute } from '@tanstack/react-router'

import { PageHeader } from '@/components/PageHeader'
import { subPageLabel } from '@/components/Sidebar'
import { DebugFiles } from '@/features/apps/DebugFiles'
import { useSite } from '@/features/settings/routeContext'
import { routePages } from '@/messages/routePages'

export const Route = createFileRoute('/app/$org/$site/settings/symbols')({ component: SymbolsRoute })

function SymbolsRoute() {
  const { org, site: slug } = Route.useParams()
  const { membership, site } = useSite(org, slug)
  if (!membership || !site || site.kind !== 'app') return <p className="text-sm text-muted-foreground">{routePages.appsOnly}</p>
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <PageHeader title={subPageLabel('symbols')} />
      <DebugFiles siteId={site.id} timezone={site.timezone ?? 'UTC'} role={membership.role} />
    </div>
  )
}
