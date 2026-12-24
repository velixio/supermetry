import { canCreateSites } from '@/components/Sidebar'
import type { Me } from '@/lib/me'

/** Where `/app` sends this user: a project, or the settings of an organization without projects for them. */
export function landingTarget(me: Me): string | undefined {
  const sites = me.memberships.flatMap((membership) => membership.sites.map((site) => ({ membership, site })))
  if (sites.length === 0) {
    const membership = me.memberships[0]
    return membership && !me.memberships.some((item) => canCreateSites(item.role)) ? `/app/${membership.org.slug}/settings` : undefined
  }
  if ((me.preferences?.landing_page ?? 'last_site') === 'overview') return undefined
  const selected = sites.find(({ site }) => site.id === me.preferences?.last_site_id) ?? sites[0]
  return `/app/${selected.membership.org.slug}/${selected.site.slug ?? selected.site.public_id ?? String(selected.site.id)}`
}
