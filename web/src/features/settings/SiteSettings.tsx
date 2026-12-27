import type { ReactNode } from 'react'
import { pagesSettingsTracking } from '@/messages/pagesSettingsTracking'
import { Link } from '@tanstack/react-router'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'

import { SiteIcon } from '@/components/SiteIcon'
import type { Role } from '@/components/Sidebar'
import { Button } from '@/components/ui/button'
import { InfoTip } from '@/components/InfoTip'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { refetchSiteIcon } from '@/features/sites/api'
import type { TrackingPaths } from './installRecipes'
import { AdBlockerSetup, AiInstallPrompt, InstallRecipes, SiteDetails, type VerifyResult } from './InstallRecipes'
import { TrackingSnippet } from './TrackingSnippet'
import { InstallStatusCard, InstallTroubleshooting, type InstallStatus } from '@/features/sites/InstallStatus'
import { LocalServerNotice } from '@/features/sites/LocalServerNotice'
import { uiFlows } from '@/messages/uiFlows'

type CachedMe = {
  memberships: Array<{ sites: Array<{ id: number; icon_url?: string }> }>
}

function updateMeIcon(me: CachedMe | undefined, siteId: number, iconUrl: string): CachedMe | undefined {
  if (!me) return me
  return {
    ...me,
    memberships: me.memberships.map((membership) => ({
      ...membership,
      sites: membership.sites.map((site) =>
        site.id === siteId ? { ...site, icon_url: iconUrl } : site,
      ),
    })),
  }
}

export function SiteIconSettings({
  iconUrl,
  name,
  orgId,
  role,
  siteId,
}: {
  iconUrl?: string
  name: string
  orgId: number
  role: Role
  siteId: number
}) {
  const queryClient = useQueryClient()
  const refetch = useMutation({
    mutationFn: () => refetchSiteIcon(siteId, orgId),
    onSuccess: (site) => {
      queryClient.setQueryData(['site', siteId], site)
      queryClient.setQueriesData<CachedMe>({ queryKey: ['me'] }, (me) =>
        updateMeIcon(me, siteId, site.icon_url ?? ''),
      )
      if (site.icon_url) toast.success(pagesSettingsTracking.icon.updated)
      else toast.info(pagesSettingsTracking.icon.notFound)
    },
    onError: (error) => {
      if (typeof error === 'object' && error && 'status' in error && error.status === 429) {
        toast.error(pagesSettingsTracking.icon.rateLimited)
        return
      }
      toast.error(error instanceof Error ? error.message : pagesSettingsTracking.icon.failed)
    },
  })
  const canRefetch = role === 'owner' || role === 'admin'

  return (
    <section aria-labelledby="site-icon-heading" className="flex flex-wrap items-center gap-3">
      <SiteIcon iconUrl={iconUrl} name={name} size={40} />
      <div className="flex min-w-0 flex-1 items-center gap-1.5">
        <h2 id="site-icon-heading" className="text-sm font-medium">{pagesSettingsTracking.icon.heading}</h2>
        <InfoTip label={pagesSettingsTracking.icon.about}>{pagesSettingsTracking.icon.tip}</InfoTip>
      </div>
      {canRefetch ? (
        <Button
          type="button"
          variant="secondary"
          disabled={refetch.isPending}
          onClick={() => refetch.mutate()}
        >
          {refetch.isPending ? pagesSettingsTracking.icon.refetching : pagesSettingsTracking.icon.refetch}
        </Button>
      ) : null}
    </section>
  )
}

// Tab labels are in pagesSettingsTracking.tabs, read when rendering.
const settingsTabs = [
  ['general', '/app/$org/$site/settings/general'],
  ['installation', '/app/$org/$site/settings/installation'],
  ['symbols', '/app/$org/$site/settings/symbols'],
  ['integrations', '/app/$org/$site/settings/integrations'],
  ['tracking', '/app/$org/$site/settings/tracking'],
  ['replay', '/app/$org/$site/settings/replay'],
  ['shares', '/app/$org/$site/settings/shares'],
  ['reports', '/app/$org/$site/settings/reports'],
  ['alerts', '/app/$org/$site/settings/alerts'],
  ['alert-silences', '/app/$org/$site/settings/alert-silences'],
  ['monitors', '/app/$org/$site/settings/monitors'],
  ['notification-history', '/app/$org/$site/settings/notification-history'],
  ['imports', '/app/$org/$site/settings/imports'],
  ['app', '/app/$org/$site/settings/app'],
] as const

/** Tabs that apply to an app: general settings (name, time zone, retention, danger zone), alerts and its own page. */
const appSettingsTabs: readonly string[] = ['general', 'installation', 'symbols', 'alerts', 'alert-silences', 'monitors', 'app']

export function SiteSettingsTabs({ org, site, current, showReplay = false, trackingRestricted = false, kind }: { org: string; site: string; current: string; showReplay?: boolean; trackingRestricted?: boolean; kind?: string }) {
  return (
    <nav aria-label={pagesSettingsTracking.tabs.label} className="overflow-x-auto">
      <div className="flex min-w-max gap-1">
        {settingsTabs.filter(([value]) => (kind === 'app' ? appSettingsTabs.includes(value) : value !== 'app') && (value !== 'replay' || showReplay) && (!trackingRestricted || value !== 'imports')).map(([value, to]) => (
          <Link
            key={value}
            aria-current={current === value ? 'page' : undefined}
            className="inline-flex h-8 items-center rounded-md px-2.5 text-sm font-medium text-muted-foreground hover:text-foreground aria-[current=page]:bg-accent aria-[current=page]:text-foreground max-md:min-h-11"
            to={to}
            params={{ org, site }}
          >
            {pagesSettingsTracking.tabs[value]}
          </Link>
        ))}
      </div>
    </nav>
  )
}

/** Poll every few seconds while the first event is awaited, then every thirty. */
export function installationStatusInterval(status?: InstallStatus): number {
  return status === 'receiving' || status === 'quiet' ? 30_000 : 5_000
}

// Feature names and instructions are in pagesSettingsTracking.featureSetup.items, read when rendering.
const featureSetup: { id: keyof typeof pagesSettingsTracking.featureSetup.items; code?: string }[] = [
  { id: 'pageviews' },
  { id: 'clicks' },
  { id: 'vitals' },
  { id: 'notFound', code: '<meta name="supermetry:404">' },
  { id: 'events', code: "supermetry.track('Signup', { plan: 'pro' })" },
  { id: 'revenue', code: "supermetry.track('Purchase', { plan: 'pro' }, { revenue: { amount: '49.90', currency: 'USD' } })" },
  { id: 'heatmaps' },
  { id: 'optOut', code: 'supermetry.optOut()' },
  { id: 'profiles', code: "supermetry.identify('user-123', { plan: 'pro' })" },
]

function FeatureSetup({ currency }: { currency?: string }) {
  return (
    <section aria-label={pagesSettingsTracking.featureSetup.heading} className="flex flex-col gap-3">
      <h3 className="text-sm font-medium">{pagesSettingsTracking.featureSetup.heading}</h3>
      <ul className="text-sm">
        {featureSetup.map((item) => (
          <li key={item.id} className="flex flex-col gap-1 py-3 first:pt-0">
            <span className="font-medium">{pagesSettingsTracking.featureSetup.items[item.id].feature}</span>
            <span className="text-muted-foreground">{pagesSettingsTracking.featureSetup.items[item.id].needs}</span>
            {item.code ? (
              <pre dir="ltr" className="overflow-x-auto rounded-md bg-muted p-2 text-xs select-all" tabIndex={0}>
                <code>{item.id === 'revenue' && currency ? item.code.replace("'USD'", `'${currency}'`) : item.code}</code>
              </pre>
            ) : null}
          </li>
        ))}
      </ul>
    </section>
  )
}

export function InstallGuide({ publicId, allowedHosts, snippet, paths, fullSnippet, installStatus, lastSeenAt, revenueCurrency, verify, now = new Date(), dashboardHref, domainsHref, snippetLoading = false, snippetFailed = false, onRetrySnippet, managed = false, refusedHosts }: {
  publicId: string; allowedHosts?: string[]; snippet?: string; paths?: TrackingPaths; fullSnippet?: string; installStatus?: InstallStatus; lastSeenAt?: string | null; revenueCurrency?: string
  /** Managed (Cloud) instance: the proxy recipes use the site's proxy key. */
  managed?: boolean
  verify?: () => Promise<VerifyResult | undefined>; now?: Date
  /** In-app links for the status card; omitted outside the router. */
  dashboardHref?: string; domainsHref?: string
  /** Below the status: the hosts whose events were refused. */
  refusedHosts?: ReactNode
  snippetLoading?: boolean; snippetFailed?: boolean; onRetrySnippet?: () => void
}) {
  const renderLink = (href: string, label: string) => <Link className="font-medium text-foreground underline underline-offset-4" to={href}>{label}</Link>
  const troubleshooting = <InstallTroubleshooting domainsHref={domainsHref} renderLink={renderLink} />
  const showRecipes = Boolean(snippet) || (!snippetLoading && !snippetFailed)
  return (
    <div className="flex flex-col gap-6">
      <InstallStatusCard
        status={installStatus}
        lastSeenAt={lastSeenAt}
        now={now}
        troubleshooting={troubleshooting}
        dashboardLink={dashboardHref ? <Button asChild><Link to={dashboardHref}>{uiFlows.install.openDashboard}</Link></Button> : undefined}
      />
      {refusedHosts}
      <LocalServerNotice snippet={snippet} allowedHosts={allowedHosts} />
      <TrackingSnippet publicId={publicId} snippet={snippet} fullSnippet={fullSnippet} loading={snippetLoading} failed={snippetFailed} onRetry={onRetrySnippet} />
      {showRecipes && <>
        <SiteDetails publicId={publicId} snippet={snippet} />
        <AiInstallPrompt paths={paths} publicId={publicId} snippet={snippet} />
        <InstallRecipes paths={paths} publicId={publicId} allowedHosts={allowedHosts} snippet={snippet} verify={verify} troubleshooting={troubleshooting} />
      </>}
      <FeatureSetup currency={revenueCurrency} />
      <aside className="rounded-md bg-muted/50 p-3 text-sm">
        <p className="font-medium">{pagesSettingsTracking.customClicks.title}</p>
        <p className="text-muted-foreground">{pagesSettingsTracking.customClicks.body}</p>
        <pre dir="ltr" className="mt-2 overflow-x-auto rounded-md bg-background p-3 text-xs select-all" tabIndex={0}><code>{'<button data-supermetry-event="Signup" data-supermetry-prop-plan="pro">Start free trial</button>'}</code></pre>
      </aside>
      {showRecipes && <AdBlockerSetup paths={paths} publicId={publicId} snippet={snippet} managed={managed} />}
    </div>
  )
}
