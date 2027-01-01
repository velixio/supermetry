import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { useDeferredValue, useEffect, useId, useMemo, useState } from 'react'
import { type QueryClient, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { ArrowDownIcon, ArrowUpIcon, EllipsisIcon, LayoutGridIcon, ListIcon, PlusIcon } from 'lucide-react'

import { ErrorState } from '@/components/ErrorState'
import { SiteIcon } from '@/components/SiteIcon'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import {
  Dialog, DialogClose, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from '@/components/ui/dialog'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from '@/components/ui/empty'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { useDemoHeartbeat } from '@/features/demo/useDemoHeartbeat'
import { isReauthRequired } from '@/lib/reauth'
import { useReauth } from '@/lib/useReauth'
import { ApiProblem } from '@/lib/apiProblem'
import { copyWithToast } from '@/lib/copyWithToast'
import { fmt, knownZone } from '@/lib/format'
import { appsMoreReleases } from '@/messages/appsMoreReleases'
import { appsCore } from '@/messages/appsCore'
import { uiOnboarding } from '@/messages/uiOnboarding'
import { en } from '@/messages/en'
import { pagesSettingsMembers } from '@/messages/pagesSettingsMembers'
import { pagesSiteSites } from '@/messages/pagesSiteSites'
import { shell } from '@/messages/shell'

import { deleteSite, listSitesOverview, type OverviewPeriod, type OverviewSite } from './api'
import { InstallStatusView } from './InstallStatus'
import { appErrors, highlightsSummary, ProjectHighlights } from './ProjectHighlights'
import type { SitesOverviewSort, SitesOverviewView } from './overviewSearch'
import { privateRequest } from '@/features/settings/privateApi'
import { activeLocale } from '@/lib/i18n/intl'
import { defaultSearch } from '@/lib/search'

export type { OverviewSite } from './api'
export type { SitesOverviewSort, SitesOverviewView } from './overviewSearch'
import { toastError } from '@/lib/toastError'

export const sitesOverviewKey = (period: OverviewPeriod) => ['sites', 'overview', { period, limit: 200 }] as const

/** A refusal also removes the projects loaded before, for every period. Other failures keep them. */
async function loadOverview(client: QueryClient, period: OverviewPeriod) {
  try {
    return await listSitesOverview(period)
  } catch (problem) {
    if (problem instanceof ApiProblem && problem.status === 403) {
      for (const query of client.getQueryCache().findAll({ queryKey: ['sites', 'overview'] })) {
        // A period without a running request gets the refusal: as `pending` it would show the skeleton without end.
        query.setState({ data: undefined, dataUpdatedAt: 0, ...(query.state.fetchStatus === 'idle' ? { status: 'error', error: problem } : { status: 'pending' }) })
      }
    }
    throw problem
  }
}

function DemoHeartbeat({ site }: { site: OverviewSite }) {
  useDemoHeartbeat(site.id, site.org_id)
  return null
}

function changeLabel(site: OverviewSite): string {
  if (site.change_percent === null) return pagesSiteSites.overview.noComparison
  const prefix = site.change_percent > 0 ? '+' : ''
  return pagesSiteSites.overview.changeVsPrevious(`${prefix}${fmt.percent(site.change_percent)}`)
}

function lastEvent(site: OverviewSite): string | null {
  if (!site.last_event_at) return null
  return new Intl.DateTimeFormat(activeLocale(), { dateStyle: 'medium', timeStyle: 'short', timeZone: knownZone(site.timezone) }).format(new Date(site.last_event_at))
}

function Sparkline({ site, card = false }: { site: OverviewSite; card?: boolean }) {
  const descriptionId = useId()
  const errors = appErrors(site)
  const values = errors?.series ?? site.sparkline.map((point) => point.visitors)
  const high = Math.max(1, ...values)
  const low = values.length > 0 ? Math.min(...values) : 0
  const peak = values.length > 0 ? Math.max(...values) : 0
  const points = values.map((value, index) => {
    const x = values.length <= 1 ? 50 : (index / (values.length - 1)) * 100
    const y = 30 - (value / high) * 26
    return `${x},${y}`
  }).join(' ')
  const label = errors ? `${site.name} · ${appsMoreReleases.health.errors}` : pagesSiteSites.overview.trafficFor(site.name)
  const summary = errors ? values.map((value) => fmt.number(value)).join(' · ') : pagesSiteSites.overview.sparklineSummary(low, peak, values.length)
  return (
    <div className={card ? 'h-[clamp(4rem,18cqw,12rem)] w-full' : 'h-9 w-full'} role="img" aria-label={label} aria-describedby={descriptionId}>
      <svg aria-hidden="true" className="size-full" preserveAspectRatio="none" viewBox="0 0 100 32">
        {card && values.length > 1 ? <>
          <defs>
            <linearGradient id={`${descriptionId}-fill`} x2="0" y2="1">
              <stop stopColor="var(--chart-1)" stopOpacity="0.16" />
              <stop offset="1" stopColor="var(--chart-1)" stopOpacity="0" />
            </linearGradient>
          </defs>
          <polygon points={`0,32 ${points} 100,32`} fill={`url(#${descriptionId}-fill)`} />
        </> : null}
        <polyline fill="none" points={points} stroke="var(--chart-1)" strokeLinecap="round" strokeLinejoin="round" strokeWidth="2" vectorEffect="non-scaling-stroke" />
      </svg>
      <span className="sr-only" id={descriptionId}>{summary}</span>
    </div>
  )
}

function ChangeBadge({ site }: { site: OverviewSite }) {
  return <Badge variant={site.change_percent === null ? 'outline' : 'secondary'}>{changeLabel(site)}</Badge>
}

/** An app opens on its own dashboard, whose search is just the period; the web metric params mean nothing there. */
function siteSearch(site: OverviewSite) {
  return site.kind === 'app' ? ({ period: '30d' } as unknown as ReturnType<typeof defaultSearch>) : defaultSearch()
}

function canInstall(site: OverviewSite) {
  return site.kind !== 'pixel' && site.role !== 'viewer'
}

function hasData(site: OverviewSite) {
  return Boolean(site.has_data || site.last_event_at || site.app?.events)
}

function SiteActions({ site, onDelete }: { site: OverviewSite; onDelete(site: OverviewSite): void }) {
  const canEdit = site.role !== 'viewer'
  const canDelete = site.role === 'owner' || site.role === 'admin'
  const t = pagesSiteSites.overview
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button type="button" size="icon" variant="ghost" aria-label={t.actionsFor(site.name)}><EllipsisIcon /></Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuGroup>
          <DropdownMenuItem asChild><Link to="/app/$org/$site" params={{ org: site.organization.slug, site: site.slug ?? site.public_id }} search={siteSearch(site)}>{t.openDashboard}</Link></DropdownMenuItem>
          {canEdit ? <DropdownMenuItem asChild><Link to="/app/$org/$site/settings/general" params={{ org: site.organization.slug, site: site.slug ?? site.public_id }}>{t.projectSettings}</Link></DropdownMenuItem> : null}
          {canInstall(site) ? <DropdownMenuItem asChild><Link to="/app/$org/$site/settings/installation" params={{ org: site.organization.slug, site: site.slug ?? site.public_id }}>{t.installation}</Link></DropdownMenuItem> : null}
          <DropdownMenuItem onSelect={() => void copyWithToast(site.tracking_snippet, t.copySnippet)}>{t.copySnippet}</DropdownMenuItem>
          {canDelete ? <DropdownMenuItem variant="destructive" onSelect={() => onDelete(site)}>{t.deleteProject}</DropdownMenuItem> : null}
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

const projectGrid = 'grid grid-cols-[repeat(auto-fit,minmax(min(100%,21rem),1fr))] gap-4'

function VisitorChange({ site }: { site: OverviewSite }) {
  const change = site.change_percent ?? 0
  const Arrow = change > 0 ? ArrowUpIcon : ArrowDownIcon
  const tone = !change ? 'text-muted-foreground' : change > 0 ? 'text-success' : 'text-destructive'
  return (
    <span className={`inline-flex items-center gap-1 text-xs font-medium tabular-nums ${tone}`}>
      {change ? <Arrow aria-hidden="true" className="size-3 shrink-0" /> : null}
      {changeLabel(site)}
    </span>
  )
}

function InstallPrompt({ site }: { site: OverviewSite }) {
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-2 text-sm">
      <p className="text-muted-foreground">{pagesSiteSites.installStatus.noEvent}</p>
      {canInstall(site) ? <Link className="inline-flex min-h-6 items-center font-medium underline underline-offset-4" to="/app/$org/$site/settings/installation" params={{ org: site.organization.slug, site: site.slug ?? site.public_id }}>
        {uiOnboarding.checklist.items.snippet.action}
      </Link> : null}
    </div>
  )
}

function cardName(site: OverviewSite) {
  if (!hasData(site)) return site.name
  const highlights = highlightsSummary(site)
  const t = pagesSiteSites.overview
  if (site.app) {
    const errors = appErrors(site)
    const primary = errors ? [appsMoreReleases.health.errors, fmt.number(errors.events)] : [t.visitors, fmt.number(site.visitors), changeLabel(site)]
    return [site.name, ...primary, appsCore.overview.crashes, fmt.number(site.app.crashes), highlights].filter(Boolean).join(' · ')
  }
  return highlights
    ? t.cardNameWithHighlights(site.name, site.visitors, site.live_visitors, changeLabel(site), highlights)
    : t.cardName(site.name, site.visitors, site.live_visitors, changeLabel(site))
}

function SiteCard({ site, multipleOrganizations, onDelete }: { site: OverviewSite; multipleOrganizations: boolean; onDelete(site: OverviewSite): void }) {
  const t = pagesSiteSites.overview
  const errors = appErrors(site)
  return (
    <Card data-testid="site-overview-card" className="@container min-w-0 content-auto [contain-intrinsic-block-size:18rem]">
      <CardHeader className="grid-cols-[auto_minmax(0,1fr)_auto] grid-rows-1 items-center gap-3">
        <SiteIcon iconUrl={site.icon_url} name={site.name} size={40} />
        <div className="min-w-0">
          <CardTitle className="text-base font-semibold [overflow-wrap:anywhere]"><Link aria-label={cardName(site)} className="outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring" to="/app/$org/$site" params={{ org: site.organization.slug, site: site.slug ?? site.public_id }} search={siteSearch(site)}>{site.name}</Link></CardTitle>
          <p className="truncate text-sm text-muted-foreground">{site.domain}</p>
          {multipleOrganizations ? <p className="truncate text-xs text-muted-foreground">{site.organization.name}</p> : null}
        </div>
        <SiteActions site={site} onDelete={onDelete} />
      </CardHeader>
      {!hasData(site) ? <CardContent><InstallPrompt site={site} /></CardContent> : <>
        <CardContent className="grid gap-3 [overflow-wrap:anywhere]">
          <div className="grid grid-cols-[minmax(0,1fr)_auto] gap-3">
            <div>
              <p className="text-xs font-medium text-muted-foreground">{errors ? appsMoreReleases.health.errors : t.visitors}</p>
              <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
                <span className="text-2xl font-semibold tabular-nums">{fmt.number(errors?.events ?? site.visitors)}</span>
                {errors ? null : <VisitorChange site={site} />}
              </div>
            </div>
            <div className="text-end">
              <p className="text-xs font-medium text-muted-foreground">{site.app ? appsCore.overview.crashes : t.live}</p>
              <p className="text-2xl font-semibold tabular-nums">{fmt.number(site.app?.crashes ?? site.live_visitors)}</p>
            </div>
          </div>
          <Sparkline site={site} card />
        </CardContent>
        <CardFooter className="mt-auto flex-col items-start gap-2">
          <ProjectHighlights className="[overflow-wrap:anywhere]" site={site} />
          {site.last_event_at ? <InstallStatusView inline status={site.install_status} lastSeenAt={site.last_event_at} /> : null}
        </CardFooter>
      </>}
    </Card>
  )
}

function SitesTable({ sites, multipleOrganizations, onDelete }: { sites: OverviewSite[]; multipleOrganizations: boolean; onDelete(site: OverviewSite): void }) {
  const t = pagesSiteSites.overview
  const hasErrors = sites.some((site) => appErrors(site) && hasData(site))
  const hasApps = sites.some((site) => site.app && hasData(site))
  return (
    <div className="rounded-lg bg-card">
      <Table aria-label={t.tableLabel}><TableHeader><TableRow>
        <TableHead>{t.columns.project}</TableHead>{multipleOrganizations ? <TableHead>{t.columns.organization}</TableHead> : null}<TableHead>{pagesSettingsMembers.access.role}</TableHead><TableHead>{t.columns.created}</TableHead><TableHead>{t.columns.visitors}{hasErrors ? ` / ${appsMoreReleases.health.errors}` : null}</TableHead><TableHead>{t.columns.change}</TableHead><TableHead>{t.columns.traffic}</TableHead><TableHead>{t.columns.live}{hasApps ? ` / ${appsCore.overview.crashes}` : null}</TableHead><TableHead>{t.columns.lastEvent}</TableHead><TableHead>{t.columns.status}</TableHead><TableHead><span className="sr-only">{t.columns.actions}</span></TableHead>
      </TableRow></TableHeader><TableBody>{sites.map((site) => (
        <TableRow className="h-24" key={site.id}>
          <TableCell><div className="flex items-center gap-3"><SiteIcon iconUrl={site.icon_url} name={site.name} size={32} /><div className="min-w-0"><Link className="font-medium hover:underline" to="/app/$org/$site" params={{ org: site.organization.slug, site: site.slug ?? site.public_id }} search={siteSearch(site)}>{site.name}</Link><p className="max-w-52 truncate text-xs text-muted-foreground">{site.domain}</p>{hasData(site) ? <ProjectHighlights className="max-w-72" site={site} /> : null}</div></div></TableCell>
          {multipleOrganizations ? <TableCell>{site.organization.name}</TableCell> : null}
          <TableCell>{pagesSettingsMembers.roles[site.role]}</TableCell>
          <TableCell>{fmt.date(site.created_at, site.timezone)}</TableCell>
          {!hasData(site) ? <TableCell colSpan={6}><InstallPrompt site={site} /></TableCell> : <>
            <TableCell className="tabular-nums">{site.app ? (appErrors(site) ? appsMoreReleases.health.errors : t.visitors) : null} {fmt.number(appErrors(site)?.events ?? site.visitors)}</TableCell>
            <TableCell>{appErrors(site) ? null : <ChangeBadge site={site} />}</TableCell>
            <TableCell className="w-36"><Sparkline site={site} /></TableCell>
            <TableCell className="tabular-nums">{site.app ? appsCore.overview.crashes : null} {fmt.number(site.app?.crashes ?? site.live_visitors)}</TableCell>
            <TableCell>{lastEvent(site)}</TableCell>
            <TableCell>{site.last_event_at ? <InstallStatusView status={site.install_status} lastSeenAt={site.last_event_at} /> : null}</TableCell>
          </>}
          <TableCell><SiteActions site={site} onDelete={onDelete} /></TableCell>
        </TableRow>
      ))}</TableBody></Table>
    </div>
  )
}

export function SitesOverview({ canAdd, orgs, org = '', period, query, sort, view, onSearchChange, onPeriodChange, onSortChange, onOrgChange, onClearFilters, onViewChange }: {
  canAdd: boolean
  orgs: Array<{ id: number; name: string; slug: string; canCreate?: boolean }>
  org?: string
  period: OverviewPeriod
  query: string
  sort: SitesOverviewSort
  view: SitesOverviewView
  onSearchChange(value: string): void
  onPeriodChange(value: OverviewPeriod): void
  onSortChange(value: SitesOverviewSort): void
  onOrgChange(value: string): void
  onClearFilters?(): void
  onViewChange?(value: SitesOverviewView): void
}) {
  const t = pagesSiteSites.overview
  const [enabled, setEnabled] = useState(false)
  const [pendingDelete, setPendingDelete] = useState<OverviewSite>()
  const deferredQuery = useDeferredValue(query.trim().toLocaleLowerCase())
  const queryClient = useQueryClient()
  useEffect(() => setEnabled(true), [])
  const overview = useQuery({
    queryKey: sitesOverviewKey(period),
    queryFn: () => loadOverview(queryClient, period),
    enabled,
    refetchInterval: (query) => {
      const total = query.state.data?.data.length ?? 0
      return total > 0 && total <= 20 ? 60_000 : false
    },
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    refetchIntervalInBackground: false,
  })
  const { withReauth, reauthDialog } = useReauth()
  const deletion = useMutation({
    mutationFn: (site: OverviewSite) => withReauth(() => deleteSite(site.id, site.org_id)),
    onSuccess: () => {
      setPendingDelete(undefined)
      return Promise.all([
        queryClient.invalidateQueries({ queryKey: ['me'] }),
        queryClient.invalidateQueries({ queryKey: ['sites', 'overview'] }),
      ])
    },
    onError: (error) => { if (!isReauthRequired(error)) toastError(error) },
  })
  const viewPreference = useMutation({
    mutationFn: (sitesView: SitesOverviewView) => privateRequest('PATCH', '/api/private/me', { body: { preferences: { sites_view: sitesView } } }),
    onError: toastError,
    onMutate: (sitesView) => {
      onViewChange?.(sitesView)
      queryClient.setQueryData<Record<string, unknown>>(['me'], (current) => current ? {
        ...current,
        preferences: { landing_page: 'overview', ...(current.preferences as object | undefined), sites_view: sitesView },
      } : current)
    },
  })
  const filtered = useMemo(() => {
    const rows = (overview.data?.data ?? []).filter((site) => (!org || site.organization.slug === org) && (!deferredQuery || `${site.name} ${site.domain}`.toLocaleLowerCase().includes(deferredQuery)))
    return [...rows].sort((left, right) => {
      if (sort === 'name') return left.name.localeCompare(right.name)
      if (sort === 'created') return new Date(right.created_at).getTime() - new Date(left.created_at).getTime()
      if (sort === 'last_event') return (right.last_event_at ?? '').localeCompare(left.last_event_at ?? '')
      if (sort === 'change') return (right.change_percent ?? -Infinity) - (left.change_percent ?? -Infinity)
      return right.visitors - left.visitors
    })
  }, [deferredQuery, org, overview.data?.data, sort])
  const multipleOrganizations = new Set((overview.data?.data ?? []).map((site) => site.org_id)).size > 1
  const addOrg = orgs.find((item) => item.slug === org && item.canCreate !== false) ?? orgs.find((item) => item.canCreate !== false)

  return (
    <PageContainer>
      {enabled && filtered.map((site) => site.is_demo ? <DemoHeartbeat key={site.id} site={site} /> : null)}
      <PageHeader
        title={en.sitesOverview.title}
        description={en.sitesOverview.description}
        actions={canAdd && addOrg ? <Button asChild><Link to="/app/$org/sites/new" params={{ org: addOrg.slug }}><PlusIcon data-icon="inline-start" />{t.addProject}</Link></Button> : undefined}
      />
      <div className="flex flex-wrap items-center gap-2">
        <Input className="min-w-48 flex-1 sm:max-w-xs" aria-label={t.searchLabel} type="search" placeholder={t.searchPlaceholder} value={query} onChange={(event) => onSearchChange(event.target.value)} />
        {orgs.length > 1 ? <Select value={org || 'all'} onValueChange={(value) => onOrgChange(value === 'all' ? '' : value)}><SelectTrigger aria-label={t.organizationFilter}><SelectValue /></SelectTrigger><SelectContent><SelectGroup><SelectItem value="all">{t.allOrganizations}</SelectItem>{orgs.map((item) => <SelectItem key={item.id} value={item.slug}>{item.name}</SelectItem>)}</SelectGroup></SelectContent></Select> : null}
        <Select value={period} onValueChange={(value) => onPeriodChange(value as OverviewPeriod)}><SelectTrigger aria-label={t.periodFilter}><SelectValue /></SelectTrigger><SelectContent><SelectGroup><SelectItem value="24h">{t.periods.day}</SelectItem><SelectItem value="7d">{t.periods.week}</SelectItem><SelectItem value="30d">{t.periods.month}</SelectItem></SelectGroup></SelectContent></Select>
        <Select value={sort} onValueChange={(value) => onSortChange(value as SitesOverviewSort)}><SelectTrigger aria-label={t.sortLabel}><SelectValue /></SelectTrigger><SelectContent><SelectGroup><SelectItem value="visitors">{t.sort.visitors}</SelectItem><SelectItem value="change">{t.sort.change}</SelectItem><SelectItem value="name">{t.sort.name}</SelectItem><SelectItem value="created">{t.sort.created}</SelectItem><SelectItem value="last_event">{t.sort.lastEvent}</SelectItem></SelectGroup></SelectContent></Select>
        <ToggleGroup aria-label={t.viewLabel} type="single" value={view} onValueChange={(value) => { if (value) viewPreference.mutate(value as SitesOverviewView) }}><ToggleGroupItem value="cards" aria-label={t.cardView}><LayoutGridIcon /></ToggleGroupItem><ToggleGroupItem value="table" aria-label={t.tableView}><ListIcon /></ToggleGroupItem></ToggleGroup>
      </div>
      {overview.isError && overview.data ? <div className="flex flex-wrap items-center gap-3" role="status"><p className="text-sm text-muted-foreground">{t.refreshFailed}</p><Button type="button" size="sm" variant="outline" onClick={() => void overview.refetch()}>{shell.errorState.retry}</Button></div> : null}
      {!enabled || overview.isPending ? <div className={projectGrid} role="status" aria-label={t.loading}>{Array.from({ length: 6 }, (_, index) => <Skeleton className="h-80 rounded-lg" key={index} />)}</div>
        : overview.isError && !overview.data ? <ErrorState level="page" detail={overview.error.message} onRetry={() => void overview.refetch()} />
          : (overview.data?.data.length ?? 0) === 0 ? <Empty><EmptyHeader><EmptyTitle>{t.emptyTitle}</EmptyTitle><EmptyDescription>{t.emptyDescription}</EmptyDescription></EmptyHeader>{canAdd && addOrg ? <Button asChild><Link to="/app/$org/sites/new" params={{ org: addOrg.slug }}>{t.addFirstProject}</Link></Button> : null}</Empty>
            : filtered.length === 0 ? <Empty><EmptyHeader><EmptyTitle>{t.noMatchTitle}</EmptyTitle><EmptyDescription>{t.noMatchDescription}</EmptyDescription></EmptyHeader><Button variant="outline" onClick={onClearFilters ?? (() => onSearchChange(''))}>{t.clearFilters}</Button></Empty>
              : view === 'cards' ? <div className={projectGrid}>{filtered.map((site) => <SiteCard key={site.id} site={site} multipleOrganizations={multipleOrganizations} onDelete={setPendingDelete} />)}</div>
                : <SitesTable sites={filtered} multipleOrganizations={multipleOrganizations} onDelete={setPendingDelete} />}
      <Dialog open={Boolean(pendingDelete)} onOpenChange={(open) => { if (!open) setPendingDelete(undefined) }}><DialogContent role="alertdialog"><DialogHeader><DialogTitle>{t.deleteTitle(pendingDelete?.name ?? '')}</DialogTitle><DialogDescription>{pendingDelete?.is_demo ? pagesSiteSites.list.deleteDemoDescription : t.deleteDescription}</DialogDescription></DialogHeader><DialogFooter><DialogClose asChild><Button variant="outline">{t.cancel}</Button></DialogClose><Button variant="destructive" disabled={deletion.isPending} onClick={() => { if (pendingDelete) deletion.mutate(pendingDelete) }}>{t.deleteProject}</Button></DialogFooter></DialogContent></Dialog>
      {reauthDialog}
    </PageContainer>
  )
}
