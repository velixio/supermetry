import { useId, type ReactNode, type Ref } from 'react'
import { Link } from '@tanstack/react-router'
import { DownloadIcon, MoonIcon, SearchIcon, SunIcon } from 'lucide-react'

import { Breadcrumbs } from './Breadcrumbs'
import { ContextPanelToggle } from './context-panel'
import { useShellPrefs } from './ShellPrefsContext'
import { HelpMenu } from './HelpMenu'
import { LiveBadge } from '@/components/LiveBadge'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { SidebarTrigger } from '@/components/ui/sidebar'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { useLiveSummary } from '@/features/realtime/useLiveSummary'
import { useUpdateStatus } from '@/features/admin/adminApi'
import { interpolate } from '@/lib/i18n'
import type { Membership, Site } from '@/lib/me'
import { isApplePlatform } from '@/lib/shortcuts'
import { isAnonymousTracking } from '@/lib/tracking-policy'
import { en } from '@/messages/en'
import { ui } from '@/messages/ui'

function SiteLiveBadge({ siteId, org, site, detailsAvailable }: { siteId: number; org: string; site: string; detailsAvailable: boolean }) {
  const descriptionId = useId()
  const summary = useLiveSummary(siteId)
  if (summary.isError) return null

  const description = summary.data
    ? interpolate(en.liveAccuracy.badgeDescription, {
      count: summary.data.active_visitors,
      thirty: summary.data.visitors_last_30m,
    })
    : ui.appShell.loadingLive

  const badge = (
    <LiveBadge
      count={summary.data?.active_visitors}
      disableLabel={description}
      enableLabel={description}
      enabled
      label={(count) => ui.appShell.live(count ?? '—')}
      muted={summary.isPending}
    />
  )
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        {detailsAvailable ? (
          <Link aria-describedby={descriptionId} params={{ org, site }} to="/app/$org/$site/realtime">
            {badge}
          </Link>
        ) : <span aria-describedby={descriptionId} tabIndex={0}>{badge}</span>}
      </TooltipTrigger>
      <TooltipContent>{description}</TooltipContent>
      <span className="sr-only" id={descriptionId}>{description}</span>
    </Tooltip>
  )
}

function UpdateNotice({ instanceAdmin }: { instanceAdmin: boolean }) {
  const status = useUpdateStatus(instanceAdmin)
  const jobStatus = status.data?.job?.status
  const updateActive = Boolean(jobStatus && !['complete', 'failed', 'recovery_required'].includes(jobStatus))
  if (!instanceAdmin || status.isError || !updateActive && !status.data?.update_available) return null
  return (
    <span role="status" aria-atomic="true">
      {/* On a phone an icon: the words would push the page name out of the bar. */}
      <Badge asChild variant="secondary" className="min-h-6 max-sm:size-[min(2rem,10vw)] max-sm:p-0 [&>svg]:size-4">
        <Link to="/app/admin/update">
          <DownloadIcon aria-hidden="true" className="sm:hidden" />
          <span className="max-sm:sr-only">{updateActive ? en.admin.updateInProgress : en.admin.updateAvailable}</span>
        </Link>
      </Badge>
    </span>
  )
}

function ThemeToggle() {
  const prefs = useShellPrefs()
  if (!prefs) return null
  const dark = prefs.theme === 'dark'
  const label = dark ? ui.menus.themeToLight : ui.menus.themeToDark
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <Button type="button" variant="ghost" size="icon" className="max-md:w-[min(2rem,10vw)]"
          aria-label={label} onClick={prefs.toggleTheme}>
          {dark ? <SunIcon aria-hidden="true" /> : <MoonIcon aria-hidden="true" />}
        </Button>
      </TooltipTrigger>
      <TooltipContent>{label}</TooltipContent>
    </Tooltip>
  )
}

/**
 * The single 48px sticky bar above every page: sidebar trigger, breadcrumbs, search field (opens the command palette), live badge, theme and help.
 * Outside an organization (no membership) there is no site, so no live badge.
 */
export function AppHeader({
  instanceAdmin = false,
  membership,
  site,
  requestedSite,
  onOpenHelp,
  onOpenAbout,
  onOpenPalette,
  paletteTriggerRef,
  notice,
  toolbarRef,
}: {
  instanceAdmin?: boolean
  membership?: Membership
  site?: Site
  requestedSite?: string
  onOpenHelp: () => void
  onOpenAbout: () => void
  onOpenPalette: () => void
  /** Lets the shell return focus here after a command that leaves focus nowhere else. */
  paletteTriggerRef?: Ref<HTMLButtonElement>
  /** A compact page-scoped status chip (the demo project), so it costs no page height. */
  notice?: ReactNode
  /** Receives the slot element that page controls are portalled into (see HeaderToolbar). */
  toolbarRef?: Ref<HTMLDivElement>
}) {
  return (
    <header aria-label={en.a11y2.applicationHeader} className="group/header sticky top-0 z-20 flex h-12 shrink-0 items-center justify-between gap-2 bg-background px-[min(1rem,5vw)]">
      <div className="flex min-w-0 shrink items-center gap-2 max-sm:@container/leading max-sm:flex-1 @max-[6rem]/leading:[&>nav]:hidden">
        <SidebarTrigger className="max-sm:max-w-[10vw]" aria-label={en.navigation.collapse} />
        <Breadcrumbs membership={membership} />
      </div>
      {/* The current page's filters and actions (HeaderToolbar portals them here on wide screens), so the
          page itself starts with content. It scrolls sideways rather than wrapping when a page has many controls;
          `relative` keeps its sr-only text inside the scroll box, or that text widens the page. */}
      <div
        ref={toolbarRef}
        className="relative flex min-w-0 flex-1 items-center gap-1.5 overflow-x-auto scroll-pe-64 [&>:first-child]:ms-auto [scrollbar-width:none] empty:hidden [&_.flex-wrap]:flex-nowrap [&>*]:shrink-0"
        data-slot="header-toolbar"
        role="group"
        aria-label={ui.appShell.pageControls}
      />
      {/* Leave room for the sidebar trigger and gap even at 200% text size. */}
      <div className="flex shrink-0 items-center gap-[min(0.25rem,1.25vw)] max-sm:max-w-[calc(100%-15vw)]">
        {/* One search field for the command palette. The shortcut hint sits beside the button's text,
            not inside it, so the button's name is exactly its visible text. Its width is not animated: until
            that ends, the controls of the page have too little room, and then they jump. */}
        <span className="relative inline-flex shrink-0">
          <Button
            ref={paletteTriggerRef}
            type="button"
            variant="ghost"
            size="sm"
            className="justify-start gap-2 px-3 text-sm font-normal transition-[color,background-color,box-shadow] text-muted-foreground max-md:w-[min(2rem,10vw)] max-md:justify-center max-md:px-0 md:w-64 md:pe-16 lg:w-72 lg:group-has-[[data-slot=header-toolbar]:not(:empty)]/header:w-8 lg:group-has-[[data-slot=header-toolbar]:not(:empty)]/header:justify-center lg:group-has-[[data-slot=header-toolbar]:not(:empty)]/header:px-0"
            aria-haspopup="dialog"
            aria-keyshortcuts="Control+K Meta+K"
            aria-label={ui.palette.searchField}
            onClick={onOpenPalette}
          >
            <SearchIcon aria-hidden="true" />
            <span aria-hidden="true" className="hidden flex-1 truncate text-start md:inline lg:group-has-[[data-slot=header-toolbar]:not(:empty)]/header:hidden">{ui.palette.searchField}</span>
          </Button>
          <kbd aria-hidden="true" className="pointer-events-none absolute top-1/2 inset-e-2 hidden -translate-y-1/2 rounded-sm bg-muted px-1.5 py-0.5 font-sans text-xs font-medium text-muted-foreground md:inline lg:group-has-[[data-slot=header-toolbar]:not(:empty)]/header:hidden">
            {isApplePlatform() ? ui.palette.keyHintApple : ui.palette.keyHint}
          </kbd>
        </span>
        {notice}
        <UpdateNotice instanceAdmin={instanceAdmin} />
        {membership && site && requestedSite && site.kind !== 'app' ? (
          <div className="hidden sm:block">
            <SiteLiveBadge
              detailsAvailable={!isAnonymousTracking(site)}
              org={membership.org.slug}
              site={requestedSite}
              siteId={site.id}
            />
          </div>
        ) : null}
        <ThemeToggle />
        <HelpMenu onOpenAbout={onOpenAbout} onOpenShortcuts={onOpenHelp} />
        <ContextPanelToggle />
      </div>
    </header>
  )
}
