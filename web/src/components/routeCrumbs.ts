import { matchesSite } from '@/lib/matchSite'
import type { Membership } from '@/lib/me'
import { en } from '@/messages/en'
import { ui } from '@/messages/ui'

export type Crumb = { label: string; to?: string; params?: Record<string, string> }

const labelOf = (segment: string) => ui.crumbs.segments[segment]
// Section names that only exist under a site, so they cannot shadow an organization-level page.
function siteLabelOf(segment: string) {
  if (segment === 'users') return en.navigation.usersAndSessions
  return ui.crumbs.siteSegments[segment] ?? labelOf(segment) ?? menuLabelOf(segment) ?? ui.crumbs.pageSegments[segment]
}

/** Pages of an app that have their name in the sidebar. */
function menuLabelOf(segment: string): string | undefined {
  if (segment === 'performance') return en.navigation.performance
  if (segment === 'logs') return en.navigation.logs
  if (segment === 'metrics') return en.navigation.metrics
  return ui.sidebar.subPages[segment]
}

/** True for pages that belong to the organization rather than a site: settings, sites list, health, GitHub stars, account and admin. */
export function isOrgScopedPath(pathname: string): boolean {
  const [app, first, second] = pathname.split('/').filter(Boolean)
  if (app !== 'app') return false
  if (first === 'account' || first === 'admin') return true
  return !second || labelOf(second) !== undefined
}

/**
 * Section / Detail from a pathname. The organization and site are not crumbs: the sidebar
 * switcher shows them. Pure: no router access, so it is trivial to test. The last crumb is the current page and has no link.
 * Without a membership (sites overview, account, admin, an unknown organization)
 * only account and admin paths have crumbs.
 */
export function buildCrumbs(pathname: string, membership?: Membership): Crumb[] {
  const parts = pathname.split('/').filter(Boolean) // ['app', ...]
  if (parts[0] !== 'app') return []
  const rest = parts.slice(1)
  const crumbs: Crumb[] = []

  if (rest[0] === 'account' || rest[0] === 'admin') {
    const base = `/app/${rest[0]}`
    crumbs.push({ label: rest[0] === 'account' ? ui.crumbs.account : ui.crumbs.admin, to: base })
    pushTail(crumbs, rest.slice(1), base)
    return finish(crumbs)
  }

  const [org, second, ...after] = rest
  if (!org || !membership) return []
  // The organization and the site live in the sidebar switcher; the trail names only the page.
  if (!second) return [{ label: ui.crumbs.segments.sites }]

  const isOrgPage = labelOf(second) !== undefined
  if (isOrgPage) {
    pushTail(crumbs, [second, ...after], '/app/$org', { org })
    return finish(crumbs)
  }

  const site = membership.sites.find((item) => matchesSite(item, second))
  const home = site?.kind === 'app' ? ui.crumbs.appOverview : undefined
  pushTail(crumbs, after.length === 0 ? ['dashboard'] : after, '/app/$org/$site', { org, site: second }, home)
  return finish(crumbs)
}

// Each tail crumb links to its own prefix of the path (the last is unlinked by finish()).
function pushTail(crumbs: Crumb[], segments: string[], base: string, params?: Record<string, string>, dashboardLabel?: string) {
  const siteScoped = base === '/app/$org/$site'
  let previousKnown: string | undefined
  for (const [index, segment] of segments.entries()) {
    // Logs and metrics share this part of the address; it is not a page.
    if (siteScoped && segment === 'obs') continue
    const known = segment === 'dashboard' && dashboardLabel ? dashboardLabel : siteScoped ? siteLabelOf(segment) : labelOf(segment) ?? ui.crumbs.pageSegments[segment]
    let to = [base, ...segments.slice(0, index + 1)].join('/')
    // The site settings layout has no index route; its first tab is the landing page.
    if (segment === 'settings' && base === '/app/$org/$site') to += '/general'
    // A trace is opened from an issue, a transaction or a log entry; there is no list of traces.
    if (siteScoped && segment === 'traces') {
      crumbs.push({ label: known ?? segment })
      previousKnown = segment
    } else if (known) {
      crumbs.push({ label: known, to, ...(params && { params }) })
      previousKnown = segment
    } else if (previousKnown && previousKnown !== 'settings') {
      crumbs.push({ label: ui.crumbs.detail })
    } else {
      crumbs.push({ label: segment, to, ...(params && { params }) })
    }
  }
}

// Only the last crumb is the page; clear any link on it.
function finish(crumbs: Crumb[]): Crumb[] {
  return crumbs.map((crumb, index) => (index === crumbs.length - 1 ? { label: crumb.label } : crumb))
}
