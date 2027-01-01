import { resolveSite, siteSlug as projectSlug } from '@/lib/matchSite'
import { isAnonymousTracking, isAnonymousFilterAllowed, trackingPolicyKnown } from '@/lib/tracking-policy'
import { createFileRoute } from '@tanstack/react-router'
import { useQuery } from '@tanstack/react-query'
import { lazy, Suspense, useEffect, useRef, useState, type CSSProperties } from 'react'

import { DashboardChart } from '../components/DashboardChart'
import { rememberInterval, rememberedInterval } from '@/lib/chart'
import { DeferredContent } from '../components/DeferredContent'
import { CompareSelect, DatePicker } from '../components/DatePicker'
import { SiteIcon } from '@/components/SiteIcon'
import { DashboardExportMenu } from '../components/DashboardExportMenu'
import { FilterBar, FilterChip, FilterChips, InvalidFilterNotice } from '../components/FilterBar'
import { DashboardNoDataBanner } from '../components/NoDataBanner'
import { GettingStartedChecklist } from '@/features/onboarding/GettingStartedChecklist'
import { StatsStrip } from '../components/StatsStrip'
import { OtherZone } from '../components/TimesIn'
import { DashboardSummary } from '@/features/dashboard-summary/DashboardSummary'
import { Button } from '../components/ui/button'
import { ViewOptionsMenu } from '../components/ViewOptionsMenu'
import { Skeleton } from '../components/ui/skeleton'
import { useShortcuts } from '../lib/shortcuts'
import { GoalFilterNotice } from '../features/goals/GoalFilterNotice'
import { isGoalFilter, namedGoalFilter, useGoalFilterProblem, useGoalName } from '../features/goals/goalNames'
import { filterText, removeFilterText } from '../lib/filterText'
import { type StatsQuery } from '../lib/stats'
import {
  addFilter,
  dashboardSearch,
  parseFilters,
  removeFilter,
  replaceFilters,
  resolveRange,
  type Filter,
} from '../lib/search'
import { activeInspectTarget, inspectAllowed, inspectFilter, nextInspect, parseInspect, parseInspectSearch, serializeInspect, withoutInspect, type InspectControl, type InspectTarget } from '../lib/inspect'
import { DashboardPanels } from '@/components/DashboardPanels'
import { Inspector, inspectorDimensionLabel, inspectorTitle } from '@/components/Inspector'
import { en } from '../messages/en'
import { createAuthConfigApi } from '@/features/auth/api'
import { PixelDashboard } from '@/features/pixels/PixelDashboard'
import { getSite } from '@/features/sites/api'
import { siteNeedsDetails, type Site } from '@/lib/me'
import { sourcesKept } from '@/lib/sources-kept'
import { appFilterSearch, parseAppSearch } from '@/features/apps/search'
import { PageContainer } from '@/components/PageContainer'
import { HeaderFilters, switcherWidth } from '@/components/HeaderFilters'
import { useHeaderToolbar } from '@/components/HeaderToolbar'
import { InfoTip } from '@/components/InfoTip'
import { PageHeader } from '@/components/PageHeader'
import type { Dashboard } from '../features/dashboards/api'
import { dashKey, parseDashKey } from '../features/dashboards/layout'
import type { TemplateKey } from '../features/dashboards/editor/model'
import { useMe } from './app.$org'
import { routePagesDashboard } from '@/messages/routePagesDashboard'

const loadDashboardBelowFold = () => import('@/components/DashboardBelowFold')
const DashboardBelowFold = (import.meta as ImportMeta & { env: { MODE: string } }).env.MODE === 'test'
  ? (await loadDashboardBelowFold()).DashboardBelowFold
  : lazy(() => loadDashboardBelowFold().then((module) => ({ default: module.DashboardBelowFold })))

const loadAppOverview = () => import('@/features/apps/AppOverview')
const AppOverview = (import.meta as ImportMeta & { env: { MODE: string } }).env.MODE === 'test'
  ? (await loadAppOverview()).AppOverview
  : lazy(() => loadAppOverview().then((module) => ({ default: module.AppOverview })))

const loadDashboardViewer = () => import('@/features/dashboards/DashboardViewer')
const loadDashboardSwitcher = () => import('@/features/dashboards/DashboardSwitcher')
const isTest = (import.meta as ImportMeta & { env: { MODE: string } }).env.MODE === 'test'
const DashboardViewer = isTest
  ? (await loadDashboardViewer()).DashboardViewer
  : lazy(() => loadDashboardViewer().then((module) => ({ default: module.DashboardViewer })))
const DashboardSwitcher = isTest
  ? (await loadDashboardSwitcher()).DashboardSwitcher
  : lazy(() => loadDashboardSwitcher().then((module) => ({ default: module.DashboardSwitcher })))

const loadDashboardEditor = () => import('@/features/dashboards/editor/DashboardEditor')
const loadDashboardManage = () => import('@/features/dashboards/DashboardManage')
const DashboardEditor = isTest
  ? (await loadDashboardEditor()).DashboardEditor
  : lazy(() => loadDashboardEditor().then((module) => ({ default: module.DashboardEditor })))
const DashboardManage = isTest
  ? (await loadDashboardManage()).DashboardManage
  : lazy(() => loadDashboardManage().then((module) => ({ default: module.DashboardManage })))

type EditState = { kind: 'edit'; id: number } | { kind: 'new'; template: TemplateKey } | null

export const Route = createFileRoute('/app/$org/$site/')({
  validateSearch: (search) => ({ ...dashboardSearch.parse(search), ...parseInspectSearch(search), ...appFilterSearch(search) }),
  // Opening or closing the inspector must not re-run the dashboard prefetch.
  loaderDeps: ({ search }) => withoutInspect(search),
  loader: ({ deps, params }) => {
    void import('@/lib/dashboard-prefetch').then(({ prefetchDashboard }) => prefetchDashboard(params.org, params.site, deps))
  },
  component: DashboardStateRoute,
})

function DashboardStateRoute() {
  const { org, site: requestedSite } = Route.useParams()
  const me = useMe()
  const membership = me.data?.memberships.find((item) => item.org.slug === org)
  const site = resolveSite(membership?.sites, requestedSite)
  const siteDetails = useQuery({
    queryKey: ['site', site?.id],
    queryFn: () => getSite(site!.id, membership!.org.id),
    enabled: Boolean(site && membership && siteNeedsDetails(site.kind)),
  })
  const resolvedSite = siteDetails.data?.id === site?.id ? siteDetails.data : site
  if (site && siteNeedsDetails(site.kind) && siteDetails.isPending) return <PageContainer><PageHeader title={en.navigation.dashboard} /><p className="sr-only">{en.loadingDashboard}</p></PageContainer>
  if (resolvedSite?.kind === 'pixel') return <PixelDashboardRoute site={resolvedSite} />
  if (resolvedSite?.kind === 'app') return <AppOverviewRoute org={org} site={requestedSite} siteId={resolvedSite.id} timezone={resolvedSite.timezone ?? 'UTC'} />
  return <WebDashboardStateRoute />
}

function AppOverviewRoute({ org, site, siteId, timezone }: { org: string; site: string; siteId: number; timezone: string }) {
  const search = Route.useSearch()
  const navigate = Route.useNavigate()
  return (
    <Suspense fallback={null}>
      <AppOverview
        org={org} site={site} siteId={siteId} timezone={timezone} search={parseAppSearch(search)}
        onSearch={(next) => void navigate({ search: (prev) => ({ ...prev, period: next.period, release: next.release, environment: next.environment, platform: next.platform }) })}
      />
    </Suspense>
  )
}

function PixelDashboardRoute({ site }: { site: Site }) {
  const config = useQuery({ queryKey: ['auth-config'], queryFn: createAuthConfigApi(), staleTime: 300_000 })
  return <PixelDashboard site={site} homepage={config.data?.homepage_url ?? 'https://supermetry.com'} />
}

/** The app header has no room for the sentence, so there it is one hover, focus or tap away. */
function AnonymousFilterHint() {
  const { active } = useHeaderToolbar()
  const { hint } = routePagesDashboard.anonymousFilters
  return active ? <InfoTip className="size-9">{hint}</InfoTip> : <p className="text-sm text-muted-foreground">{hint}</p>
}

function WebDashboardStateRoute() {
  const search = Route.useSearch()
  const { org, site: siteSlug } = Route.useParams()
  const navigate = Route.useNavigate()
  const me = useMe()
  const { filters, dropped } = parseFilters(search.f)
  const membership = me.data?.memberships.find((item) => item.org.slug === org)
  const site = resolveSite(membership?.sites, siteSlug)
  const updateSearch = (next: typeof search) => {
    void navigate({ search: next })
  }
  const dashboardId = parseDashKey(search.dash)
  const [edit, setEdit] = useState<EditState>(null)
  const [newDashboardOpen, setNewDashboardOpen] = useState(false)
  // The control that opened the inspector; focus returns to it on close.
  const inspectorOrigin = useRef<HTMLElement | null>(null)
  // The sticky filter row wraps (notice, chips); the sticky inspector clears its real height via --dashboard-filter-h.
  const [filterRow, setFilterRow] = useState<HTMLDivElement | null>(null)
  const [filterRowHeight, setFilterRowHeight] = useState<number | undefined>(undefined)
  useEffect(() => {
    if (!filterRow || typeof ResizeObserver === 'undefined') {
      setFilterRowHeight(undefined)
      return
    }
    const observer = new ResizeObserver((entries) => {
      const entry = entries[entries.length - 1]
      const height = entry?.borderBoxSize?.[0]?.blockSize ?? (entry?.target as HTMLElement | undefined)?.offsetHeight
      if (height) setFilterRowHeight(height)
    })
    observer.observe(filterRow)
    return () => observer.disconnect()
  }, [filterRow])
  // Moving to another dashboard (switcher, link, back button) ends edit mode unless the editor itself moved there.
  useEffect(() => {
    setEdit((current) => (current && !(current.kind === 'edit' && current.id === dashboardId) ? null : current))
  }, [dashboardId])

  useShortcuts({
    m: () => updateSearch({ ...search, period: '30d', from: undefined, to: undefined }),
    c: () =>
      updateSearch({
        ...search,
        compare: search.compare === 'off' ? 'previous_period' : 'off',
      }),
  })

  const namesGoal = parseInspect(search.inspect)?.dimension === 'goal' || filters.some(isGoalFilter)
  const goalName = useGoalName(site?.id ?? 0, namesGoal && site !== undefined && trackingPolicyKnown(site) && !isAnonymousTracking(site))

  const readsGoals = site !== undefined && trackingPolicyKnown(site) && !isAnonymousTracking(site)
  const goalProblem = useGoalFilterProblem(site?.id ?? 0, readsGoals ? filters : [], 'all')
  const inspected = parseInspect(search.inspect)
  const inspectedAs = inspected && inspectFilter(inspected)
  const inspectProblem = useGoalFilterProblem(site?.id ?? 0, readsGoals && inspectedAs ? [inspectedAs] : [], 'all')

  if (!site) return <PageContainer><PageHeader title={en.navigation.dashboard} /><p className="sr-only">{en.loadingDashboard}</p></PageContainer>

  if (!trackingPolicyKnown(site)) {
    return <PageContainer><PageHeader title={en.navigation.dashboard} /><section className="rounded-lg bg-card p-5 space-y-3" role="status">
      <h2 className="font-medium">{routePagesDashboard.policyUnknown.title}</h2>
      <p className="text-sm text-muted-foreground">{routePagesDashboard.policyUnknown.body}</p>
      <Button variant="outline" onClick={() => void me.refetch()}>{routePagesDashboard.policyUnknown.reload}</Button>
    </section></PageContainer>
  }
  const canManage = membership?.role === 'owner' || membership?.role === 'admin'
  const anonymous = isAnonymousTracking(site)
  if (anonymous && filters.some((filter) => !isAnonymousFilterAllowed(filter))) {
    return <PageContainer><PageHeader title={en.navigation.dashboard} /><section className="rounded-lg bg-card p-5 space-y-3" role="status">
      <h2 className="font-medium">{routePagesDashboard.anonymousFilters.title}</h2>
      <p className="text-sm text-muted-foreground">{routePagesDashboard.anonymousFilters.body}</p>
      <Button variant="outline" onClick={() => updateSearch(replaceFilters(search, filters.filter(isAnonymousFilterAllowed)))}>{routePagesDashboard.anonymousFilters.clear}</Button>
    </section></PageContainer>
  }
  const timezone = site.timezone || 'UTC'

  const query: StatsQuery = {
    siteId: site.id,
    trackingMode: anonymous ? 'anonymous' : 'identified',
    dateRange: resolveRange(
      search.period,
      timezone,
      new Date(),
      search.from,
      search.to,
    ),
    metrics: ['visitors'],
    filters,
    compare: search.compare,
    timezone,
    live: search.live,
    includeImported: search.include_imported,
  }
  const openDashboard = (key: string, dashboard?: Dashboard, replace = false) => {
    // A saved dashboard's own period and comparison are the starting point; the standard one keeps yours.
    void navigate({
      search: dashboard
        ? { ...search, dash: key, period: dashboard.layout.period ?? '30d', from: undefined, to: undefined, compare: dashboard.layout.compare ?? 'off' }
        : { ...search, dash: key },
      replace,
    })
  }
  const onFilter = (filter: Filter) => {
    if (!anonymous || isAnonymousFilterAllowed(filter)) void navigate({ search: addFilter(search, filter) })
  }
  const removeFilterAt = (index: number) => updateSearch(removeFilter(search, index))
  const shortenToRawRange = (from: string) => {
    const to = query.dateRange.to < from ? resolveRange('today', timezone, new Date()).to : query.dateRange.to
    updateSearch({ ...search, period: 'custom', from, to })
  }
  const demo = membership?.sites.find((item) => item.is_demo)
  const standardDashboard = edit === null && dashboardId === undefined
  // An ignored or blocked `inspect` value intentionally stays in the URL and reappears on the standard dashboard.
  const inspectTarget = activeInspectTarget(search.inspect, { anonymous, standardDashboard })
  // History policy: opening or switching pushes, so Back closes the inspector; closing replaces, so Back never reopens it.
  const closeInspector = () => {
    void navigate({ search: { ...search, inspect: undefined }, replace: true })
  }
  // Same value again toggles it closed. Used by the Inspect controls.
  const openInspector = (target: InspectTarget) => {
    const next = nextInspect(inspectTarget, target)
    if (next === undefined) closeInspector()
    else void navigate({ search: { ...search, inspect: next } })
  }
  const trafficMetric = search.metric === 'pageviews' ? 'pageviews' : 'visitors'
  const inspectControl: InspectControl | undefined = standardDashboard ? {
    selected: inspectTarget,
    can: (target) => inspectAllowed(target, anonymous),
    open: (target, origin) => {
      inspectorOrigin.current = origin
      openInspector(target)
    },
  } : undefined

  // Dashboard switcher, manage, view options and export: one quiet cluster at the end of the filters.
  const dashboardActions = (
    <>
      {/* A viewer sees the switcher only if there are saved dashboards. */}
      <Suspense fallback={membership?.role === 'viewer' ? null : <div className={`h-8 shrink-0 ${switcherWidth}`} />}>
        <DashboardSwitcher
          siteId={site.id}
          value={search.dash}
          onChange={(key, dashboard) => openDashboard(key, dashboard)}
          onDefault={(key, dashboard) => openDashboard(key, dashboard, true)}
          canWrite={membership?.role !== 'viewer'}
          onNew={() => setNewDashboardOpen(true)}
        />
      </Suspense>
      {membership?.role !== 'viewer' ? (
        <Suspense fallback={null}>
          <DashboardManage
            canWrite
            currentId={dashboardId}
            editing={edit !== null}
            onEdit={(id) => setEdit({ kind: 'edit', id })}
            onNew={(template) => setEdit({ kind: 'new', template })}
            newOpen={newDashboardOpen}
            onNewOpenChange={setNewDashboardOpen}
          />
        </Suspense>
      ) : null}
      {edit ? null : <ViewOptionsMenu
        includeImported={search.include_imported}
        onIncludeImportedChange={(include_imported) => updateSearch({ ...search, include_imported })}
      />}
      {edit ? null : <DashboardExportMenu dashboardId={dashboardId} query={query} anonymous={anonymous} interval={search.granularity ?? rememberedInterval(site.id)} metric={search.metric} />}
    </>
  )

  return (
    <PageContainer>
      <div
        className="contents"
        data-filter-count={filters.length}
        style={filterRowHeight === undefined ? undefined : ({ '--dashboard-filter-h': `${filterRowHeight}px` } as CSSProperties)}
      >
      {/* The project name is in the breadcrumbs; the page keeps one h1 for assistive tech and no visible title row. */}
      <PageHeader title={site.name} titleHidden />
      {edit ? <div className="flex flex-wrap items-center justify-end gap-1">
        {dashboardActions}
      </div> : null}
      {dropped.length > 0 && !edit ? <InvalidFilterNotice>{en.dashboard.invalidFilter}</InvalidFilterNotice> : null}
      {edit ? null : (
        <HeaderFilters
          rowRef={setFilterRow}
          lead={<DatePicker
            search={search}
            dateRange={query.dateRange}
            labels={en.dashboard}
            onChange={updateSearch}
            timezone={timezone}
            shorten
          />}
          trailing={dashboardActions}
          controls={anonymous ? <AnonymousFilterHint /> : <FilterBar
            siteId={site.id}
            orgId={membership?.org.id}
            canEdit={membership?.role !== 'viewer'}
            dateRange={query.dateRange}
            filters={filters}
            dropped={dropped}
            invalidNotice={en.dashboard.invalidFilter}
            onApply={(segmentFilters) =>
              updateSearch(replaceFilters(search, segmentFilters))
            }
            onAdd={onFilter}
            onRemove={removeFilterAt}
            controlsOnly
          />}
          chips={filters.length === 0 ? null : <div className="flex flex-wrap items-center gap-2">
            {anonymous
              ? filters.map((filter, index) => <FilterChip key={index} filter={filter} label={removeFilterText(namedGoalFilter(filter, goalName))} size="sm" text={filterText(namedGoalFilter(filter, goalName))} variant="outline" onRemove={() => removeFilterAt(index)} />)
              : <FilterChips filters={filters} siteId={site.id} onRemove={removeFilterAt} />}
          </div>}
        />
      )}
      <DashboardNoDataBanner
        key={site.id}
        siteId={site.id}
        orgId={membership?.org.id}
        enabled={!site.is_demo}
        mayBeNew={!me.isStale && site.install_status === 'waiting'}
        firstEvent={standardDashboard && membership ? {
          publicId: site.public_id ?? String(site.id),
          canEdit: membership.role !== 'viewer',
          demoHref: demo ? `/app/${org}/${projectSlug(demo)}` : undefined,
        } : undefined}
        canManage={canManage}
        href={`/app/${org}/${siteSlug}/settings/installation`}
        setup={(fallback) => membership && me.data ? (
          <GettingStartedChecklist
            fallback={fallback}
            orgId={membership.org.id}
            orgSlug={org}
            siteId={site.id}
            siteSlug={siteSlug}
            userId={me.data.user.id}
            canManage={canManage}
            isDemo={site.is_demo}
            anonymous={anonymous}
          />
        ) : fallback}
      >
      {edit || goalProblem || dashboardId !== undefined ? <OtherZone timeZone={timezone} /> : null}
      {edit ? (
        <Suspense fallback={<Skeleton className="h-64 w-full rounded-lg" />}>
          <DashboardEditor
            revenueCurrency={site.revenue_currency}
            anonymous={anonymous}
            base={query}
            canWrite={membership?.role !== 'viewer'}
            mode={edit}
            orgId={membership?.org.id}
            siteId={site.id}
            siteKind={site.kind}
            timezone={timezone}
            onDeleted={() => { setEdit(null); openDashboard('builtin') }}
            onExit={() => setEdit(null)}
            onOpen={(dashboard) => { setEdit({ kind: 'edit', id: dashboard.id }); openDashboard(dashKey(dashboard.id), dashboard) }}
          />
        </Suspense>
      ) : goalProblem ? (
        <GoalFilterNotice problem={goalProblem} />
      ) : dashboardId !== undefined ? (
        <Suspense fallback={<Skeleton className="h-64 w-full rounded-lg" />}>
          <DashboardViewer
            revenueCurrency={site.revenue_currency}
            anonymous={anonymous}
            base={query}
            compare={search.compare}
            dashboardId={dashboardId}
            from={search.from}
            period={search.period}
            timezone={timezone}
            to={search.to}
            urlFilters={filters}
            onFilter={onFilter}
            onOpenStandard={() => openDashboard('builtin')}
            onShorten={shortenToRawRange}
          />
        </Suspense>
      ) : (
        <DashboardPanels
          returnFocusRef={inspectorOrigin}
          inspector={inspectTarget ? {
            key: serializeInspect(inspectTarget),
            title: inspectorTitle(inspectTarget, sourcesKept(site), goalName),
            dimension: inspectorDimensionLabel(inspectTarget.dimension),
            onClose: closeInspector,
            body: inspectProblem ? <GoalFilterNotice problem={inspectProblem} filtered={false} /> : (
              <Inspector
                key={serializeInspect(inspectTarget)}
                anonymous={anonymous}
                query={query}
                target={inspectTarget}
                trafficMetric={trafficMetric}
                onFilter={onFilter}
              />
            ),
          } : undefined}
          main={
            <>
              {/* Figures and chart are one block: the figures are the chart's tabs. */}
              <div className="overflow-hidden rounded-lg border bg-card text-card-foreground" data-testid="kpi-chart">
              <StatsStrip
                query={query}
                compare={search.compare}
                selected={search.metric}
                variant="tabs"
                onSelectMetric={(metric) => updateSearch({ ...search, metric })}
                zone={<OtherZone timeZone={timezone} />}
                footnote={<DashboardSummary
                  compact
                  anonymous={anonymous}
                  collapsed={false}
                  compare={search.compare}
                  filtered={filters.length > 0}
                  period={search.period}
                  query={query}
                  range={query.dateRange}
                />}
              />
              <DashboardChart
                revenueCurrency={site.revenue_currency}
                embedded
                controls={<CompareSelect
                  className="min-w-0"
                  labels={en.dashboard}
                  size="sm"
                  value={search.compare}
                  onChange={(compare) => updateSearch({ ...search, compare })}
                />}
                controlsPinned={search.compare !== 'off'}
                anonymous={anonymous}
                canEdit={membership?.role !== 'viewer'}
                compare={search.compare}
                metric={search.metric}
                query={query}
                siteId={site.id}
                interval={search.granularity ?? rememberedInterval(site.id)}
                onIntervalChange={(granularity) => {
                  rememberInterval(site.id, granularity)
                  updateSearch({ ...search, granularity })
                }}
              />
              </div>
              <DeferredContent className="min-h-[3000px] lg:min-h-[1600px]" label={routePagesDashboard.breakdowns}>
                <Suspense fallback={<Skeleton className="size-full min-h-[inherit] rounded-lg" />}>
                  <DashboardBelowFold
                    allowedHosts={site.allowed_hosts}
                    anonymous={anonymous}
                    filters={filters}
                    inspect={inspectControl}
                    metric={search.metric}
                    onFilter={onFilter}
                    onShorten={shortenToRawRange}
                    query={query}
                  />
                </Suspense>
              </DeferredContent>
            </>
          }
        />
      )}
      </DashboardNoDataBanner>
      </div>
    </PageContainer>
  )
}
