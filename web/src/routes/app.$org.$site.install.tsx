import { createFileRoute, Navigate } from '@tanstack/react-router'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { useSite } from '@/features/settings/routeContext'
import { SiteInstallStep } from '@/features/sites/SiteInstallStep'

/** Where a new website lands. It has its own address, so a reload or a change of the project list keeps it. */
export const Route = createFileRoute('/app/$org/$site/install')({ component: InstallRoute })

function InstallRoute() {
  const { org, site: slug } = Route.useParams()
  const { membership, site } = useSite(org, slug)
  if (!membership || !site) return null
  if ((site.kind ?? 'web') !== 'web' || site.is_demo) return <Navigate to="/app/$org/$site/settings/installation" params={{ org, site: slug }} replace />
  const home = `/app/${org}/${slug}`
  return (
    <PageContainer width="narrow">
      <PageHeader title={site.name} titleIsData />
      <section className="rounded-lg bg-card p-4 md:p-5">
        <SiteInstallStep orgId={membership.org.id} siteId={site.id} publicId={site.public_id ?? String(site.id)} dashboardHref={home} domainsHref={`${home}/settings/general`} canEdit={membership.role !== 'viewer'} />
      </section>
    </PageContainer>
  )
}
