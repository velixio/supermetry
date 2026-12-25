import type { ReactNode } from 'react'
import { Link } from '@tanstack/react-router'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Button } from '@/components/ui/button'
import { isAnonymousTracking, trackingPolicyKnown } from '@/lib/tracking-policy'
import type { Site } from '@/lib/me'
import { SourcesKeptContext, sourcesKept } from '@/lib/sources-kept'
import { shell } from '@/messages/shell'

// These screens issue detailed-history requests that anonymous instances deny.
// Keep this at the outlet: returning a notice from inside a page is too late
// once that page's query hooks have mounted.
const restrictedScreens = new Set([
  'events', 'sessions', 'profiles', 'journeys', 'retention', 'heatmaps',
  'replays', 'funnels', 'vitals', 'goals', 'realtime',
  'revenue', 'cohorts',
])

export function anonymousRouteRestricted(pathname: string): boolean {
  const [app, , , screen, setting] = pathname.split('/').filter(Boolean).map((segment) => {
    // TanStack matches structural route segments case-insensitively.
    try { return decodeURIComponent(segment).toLowerCase() } catch { return segment.toLowerCase() }
  })
  if (app !== 'app') return false
  return restrictedScreens.has(screen ?? '') ||
    (screen === 'settings' && ['imports', 'goals', 'funnels'].includes(setting ?? ''))
}

export function AnalyticsPrivacyBoundary({
  site, org, requestedSite, pathname, renderedPathnames = [], children,
}: {
  site?: Site
  org: string
  requestedSite?: string
  pathname: string
  renderedPathnames?: readonly string[]
  children: ReactNode
}) {
  const restricted = [pathname, ...renderedPathnames].some(anonymousRouteRestricted)
  if (!restricted || !isAnonymousTracking(site)) {
    return <SourcesKeptContext.Provider value={sourcesKept(site)}>{children}</SourcesKeptContext.Provider>
  }

  const known = trackingPolicyKnown(site)
  const t = shell.privacyBoundary
  return (
    <PageContainer width="narrow" className="py-6">
    <section aria-label={t.label} className="flex max-w-2xl flex-col items-start gap-4" role="status">
      <PageHeader title={known ? t.unavailableTitle : t.policyUnknownTitle} />
      <p className="text-sm leading-relaxed text-muted-foreground">
        {known
          ? t.unavailableBody
          : t.policyUnknownBody}
      </p>
      <p className="text-sm leading-relaxed text-muted-foreground">
        {t.supported}
      </p>
      {requestedSite ? <Button asChild variant="outline">
        <Link to="/app/$org/$site" params={{ org, site: requestedSite }} search={{ period: '30d', compare: 'off', f: [], metric: 'visitors', include_imported: false }}>
          {t.back}
        </Link>
      </Button> : null}
    </section>
    </PageContainer>
  )
}
