import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { useQueryClient } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { useState } from 'react'

import { AppCreateFlow } from '@/features/sites/AppCreateFlow'
import { KindChoice } from '@/features/sites/KindChoice'
import { PixelProjectForm } from '@/features/sites/PixelProjectForm'
import { markCreated } from '@/features/sites/justCreated'
import { SiteForm } from '@/features/sites/SiteForm'
import { createSite } from '@/features/sites/api'
import type { SiteInput, SiteKind } from '@/features/sites/types'
import { en } from '@/messages/en'
import { defaultSearch } from '@/lib/search'
import { retentionPolicy, useInstanceConfig } from '@/lib/instanceConfig'
import { useMe } from './app.$org'
import { routePagesOrg } from '@/messages/routePagesOrg'

export const Route = createFileRoute('/app/$org/sites/new')({ component: NewSiteRoute })

function NewSiteRoute() {
  const [kind, setKind] = useState<SiteKind>('web')
  const { org } = Route.useParams()
  const navigate = Route.useNavigate()
  const me = useMe()
  const queryClient = useQueryClient()
  const membership = me.data?.memberships.find((item) => item.org.slug === org)
  const config = useInstanceConfig()

  if (!membership || (membership.role !== 'owner' && membership.role !== 'admin')) {
    return <p role="alert" className="text-sm text-muted-foreground">{routePagesOrg.newProject.noPermission}</p>
  }

  async function submit(input: SiteInput) {
    if (!membership) return
    const site = await createSite(input, membership.org.id)
    const params = { org, site: site.slug ?? site.public_id }
    // The shell reloads the account for a project it does not know yet. Reloading it here instead would first clear
    // this page, because the list of projects changes. Replaced, so that Back does not return to a sent form.
    if (input.kind === 'pixel') await navigate({ to: '/app/$org/$site', params, search: defaultSearch(), replace: true })
    else {
      markCreated(site.id)
      await navigate({ to: '/app/$org/$site/install', params, replace: true })
    }
  }

  return (
    <PageContainer width="narrow">
      <PageHeader title={en.pixels.measureTitle} description={routePagesOrg.newProject.description} />
      <section className="flex flex-col gap-4 rounded-lg bg-card p-4 md:p-5">
        <KindChoice value={kind} onChange={setKind} />
        {kind === 'app'
          ? <AppCreateFlow
              orgId={membership.org.id}
              createSite={(input) => createSite(input, membership.org.id)}
              retention={config.data ? retentionPolicy(config.data) : undefined}
              onDone={(site) => {
                void queryClient.invalidateQueries({ queryKey: ['me'] })
                void navigate({ to: '/app/$org/$site/settings/installation', params: { org, site: site.slug ?? site.public_id } })
              }}
            />
          : kind === 'pixel'
          ? <PixelProjectForm submitLabel={en.pixels.createProject} onSubmit={submit} />
          : <SiteForm submitLabel={routePagesOrg.newProject.submit} onSubmit={submit} retention={config.data ? retentionPolicy(config.data) : undefined} requireDomain={config.data?.managed === true} />}
      </section>
    </PageContainer>
  )
}
