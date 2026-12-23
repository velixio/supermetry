import { useEffect, useRef, useState } from 'react'
import { Link } from '@tanstack/react-router'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Button } from '@/components/ui/button'
import { useMe, type Membership } from '@/lib/me'
import { uiFlows } from '@/messages/uiFlows'

function siteHref(membership: Membership, site: Membership['sites'][number]) {
  return `/app/${membership.org.slug}/${site.slug ?? site.public_id ?? String(site.id)}`
}

/**
 * Shown inside the app shell when the URL names a site the account cannot see. The account is
 * reloaded once first, so a site created a moment ago is never reported missing.
 */
export function UnknownSite({ membership }: { membership: Membership }) {
  const me = useMe()
  const [checked, setChecked] = useState(false)
  const started = useRef(false)
  useEffect(() => {
    if (started.current) return
    started.current = true
    void me.refetch().finally(() => setChecked(true))
  }, [me])
  if (!checked) return <p role="status" className="text-sm text-muted-foreground">{uiFlows.errors.loadingSite}</p>
  return (
    <PageContainer width="narrow">
      <PageHeader title={uiFlows.errors.siteNotFoundTitle} description={uiFlows.errors.siteNotFoundBody} />
      {membership.sites.length > 0 ? (
        <nav aria-label={uiFlows.errors.yourSites} className="flex flex-col gap-2">
          <h2 className="text-sm font-medium">{uiFlows.errors.yourSites}</h2>
          <ul className="flex flex-col gap-1.5">
            {membership.sites.map((site) => (
              <li key={site.id}><Link className="text-sm text-primary underline-offset-4 hover:underline" to={siteHref(membership, site)}>{site.name}</Link></li>
            ))}
          </ul>
        </nav>
      ) : null}
      <div className="mt-4 flex flex-wrap gap-2">
        <Button asChild variant="outline"><Link to="/app/$org/sites" params={{ org: membership.org.slug }}>{uiFlows.errors.allSites}</Link></Button>
      </div>
    </PageContainer>
  )
}
