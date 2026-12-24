import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  Outlet,
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
} from '@tanstack/react-router'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { queryClient } from '@/lib/queryClient'

// Every test starts on a page of its own, which is no change of page.
vi.mock('@/lib/returnFocus', async (original) => ({ ...(await original<typeof import('@/lib/returnFocus')>()), pageChanged: () => undefined }))

const { loadPalette, useLiveSummary, useUpdateStatus, useReplayAvailability, privateRequest, shortcuts, toggleTheme, requestLogout } = vi.hoisted(() => ({
  loadPalette: vi.fn(),
  useLiveSummary: vi.fn(),
  useUpdateStatus: vi.fn(),
  useReplayAvailability: vi.fn(),
  privateRequest: vi.fn(),
  shortcuts: { current: {} as Record<string, () => void> },
  toggleTheme: vi.fn(),
  requestLogout: vi.fn(),
}))

vi.mock('@/features/realtime/useLiveSummary', () => ({ useLiveSummary }))
vi.mock('@/features/admin/adminApi', () => ({ useUpdateStatus }))
vi.mock('@/components/replay/api', () => ({
  useReplayAvailability,
}))
vi.mock('@/lib/shortcuts', async (importOriginal) => ({
  ...await importOriginal<typeof import('@/lib/shortcuts')>(),
  useShortcuts: (map: Record<string, () => void>) => { shortcuts.current = map },
}))
vi.mock('./paletteLoader', () => ({ loadPalette }))
vi.mock('@/lib/theme', () => ({ useTheme: () => ({ theme: 'light', toggle: toggleTheme }) }))
vi.mock('@/lib/session-lifecycle', async (importOriginal) => ({
  ...await importOriginal<typeof import('@/lib/session-lifecycle')>(),
  requestLogout,
}))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))

import type { Me, Membership } from '@/lib/me'
import { ui } from '@/messages/ui'

import { settle } from '@/test/settle'

import { AppShell } from './AppShell'
// Opened by many of these tests. Loaded here, it does not count against the first one.
import './CommandPalette'

const membership: Membership = {
  org: { id: 1, name: 'Acme', slug: 'acme' },
  role: 'owner',
  sites: [{ id: 8, name: 'Other', slug: 'other' }, { id: 7, name: 'Docs', slug: 'docs', public_id: 'docs-public', tracking_policy: { instance_mode: 'identified', effective_mode: 'anonymous', configured_profiles_enabled: false, restrictions: [] } }],
}

const me: Me = {
  user: { id: 1, name: 'Owner', email: 'owner@supermetry.test' },
  memberships: [membership],
}

async function renderShell(initialEntry: string, shellMembership = membership) {
  const root = createRootRoute({ component: Outlet })
  const app = createRoute({
    getParentRoute: () => root,
    path: 'app',
    component: Outlet,
  })
  const org = createRoute({
    getParentRoute: () => app,
    path: '$org',
    component: () => <AppShell me={{ ...me, memberships: [shellMembership] }} membership={shellMembership} />,
  })
  const site = createRoute({ getParentRoute: () => org, path: '$site', component: Outlet })
  const siteSettings = createRoute({ getParentRoute: () => site, path: 'settings', component: Outlet })
  const siteGeneral = createRoute({
    getParentRoute: () => siteSettings,
    path: 'general',
    component: () => <h1>Project settings</h1>,
  })
  const realtime = createRoute({
    getParentRoute: () => site,
    path: 'realtime',
    component: () => <h1>Realtime page</h1>,
  })
  const orgSettings = createRoute({ getParentRoute: () => org, path: 'settings', component: Outlet })
  const orgMembers = createRoute({
    getParentRoute: () => orgSettings,
    path: 'members',
    component: () => <h1>Organization members</h1>,
  })
  const router = createRouter({
    routeTree: root.addChildren([
      app.addChildren([org.addChildren([
        site.addChildren([siteSettings.addChildren([siteGeneral]), realtime]),
        orgSettings.addChildren([orgMembers]),
      ])]),
    ]),
    history: createMemoryHistory({ initialEntries: [initialEntry] }),
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
  await settle({ router, client })
  return { router, ...view }
}

function setWidth(width: number) {
  Object.defineProperty(window, 'innerWidth', { configurable: true, writable: true, value: width })
}

// The shell outside an organization: the /app route renders AppShell without a membership.
async function renderAppShell(initialEntry: string, shellMe: Me = me) {
  const root = createRootRoute({ component: Outlet })
  const app = createRoute({ getParentRoute: () => root, path: 'app', component: () => <AppShell me={shellMe} /> })
  const account = createRoute({ getParentRoute: () => app, path: 'account', component: Outlet })
  const profile = createRoute({ getParentRoute: () => account, path: 'profile', component: () => <h1>Profile</h1> })
  const admin = createRoute({ getParentRoute: () => app, path: 'admin', component: Outlet })
  const users = createRoute({ getParentRoute: () => admin, path: 'users', component: () => <h1>Users</h1> })
  const router = createRouter({
    routeTree: root.addChildren([app.addChildren([account.addChildren([profile]), admin.addChildren([users])])]),
    history: createMemoryHistory({ initialEntries: [initialEntry] }),
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
  await settle({ router, client })
  return { router, ...view }
}

describe('AppShell live visitor badge', () => {
  beforeEach(() => {
    // Settings pages sit outside every nav group, so open them all to keep the destinations reachable.
    localStorage.setItem('sm.sidebar.v1.1', JSON.stringify({ open: { analyze: true, behaviour: true, conversion: true, manage: true }, pinned: [] }))
    localStorage.removeItem('sm.palette.recent.v1.1')
    Element.prototype.scrollIntoView = () => undefined
    loadPalette.mockReset()
    loadPalette.mockImplementation(async () => (await vi.importActual<typeof import('./paletteLoader')>('./paletteLoader')).loadPalette())
    window.scrollTo = () => undefined
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      value: () => ({
        matches: false,
        addEventListener: () => undefined,
        removeEventListener: () => undefined,
      }),
    })
    vi.stubGlobal('ResizeObserver', class {
      observe() {}
      unobserve() {}
      disconnect() {}
    })
    useReplayAvailability.mockReturnValue({ enabled: false })
    useUpdateStatus.mockReturnValue({ data: undefined, isError: false })
    useLiveSummary.mockReturnValue({
      data: { active_visitors: 12, visitors_last_30m: 48 },
      isPending: false,
      isError: false,
    })
    privateRequest.mockResolvedValue({})
    setWidth(1440)
    document.cookie = 'sidebar_state=; path=/; max-age=0'
  })

  afterEach(async () => {
    document.cookie = 'sidebar_state=; path=/; max-age=0'
    cleanup()
    // Ends the watch over the focus that a closed dialog leaves behind.
    await new Promise((resolve) => setTimeout(resolve, 20))
    fireEvent.pointerDown(document.body)
    toast.dismiss()
    vi.clearAllMocks()
  })

  it.each([
    [1024, '', 'collapsed'],
    [1279, '', 'collapsed'],
    [1280, '', 'expanded'],
    [1024, 'sidebar_state=true', 'expanded'],
    [1440, 'sidebar_state=false', 'collapsed'],
  ])('at %ipx with cookie %j the sidebar starts %s', async (width, cookie, state) => {
    setWidth(width)
    if (cookie) document.cookie = `${cookie}; path=/`
    const { container } = await renderShell('/app/acme/docs/settings/general')
    await screen.findByRole('banner', { name: 'Application header' })
    expect(container.querySelector('[data-slot="sidebar"]')).toHaveAttribute('data-state', state)
  })

  it('shows counts, accessible detail, tooltip, and a realtime link on nested site routes', async () => {
    const { router } = await renderShell('/app/acme/docs-public/settings/general')

    const badge = await screen.findByRole('link', { name: /12 live/ })
    expect(badge).toHaveTextContent('● 12 live')
    expect(badge).toHaveAccessibleDescription('12 visitors in the last 5 minutes, 48 in the last 30. Bots, privacy signals and exclusions are not counted.')
    expect(badge).toHaveAttribute('href', '/app/acme/docs-public/realtime')

    fireEvent.focus(badge)
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      '12 visitors in the last 5 minutes, 48 in the last 30. Bots, privacy signals and exclusions are not counted.',
    )

    fireEvent.click(badge)
    await waitFor(() => expect(router.state.location.pathname).toBe('/app/acme/docs-public/realtime'))
  })

  it('shows a section-first trail in the header instead of a repeated site name', async () => {
    await renderShell('/app/acme/docs/settings/general')
    const nav = await screen.findByRole('navigation', { name: 'Breadcrumb' })
    // Org and site live in the switcher, so the trail is just the section and the page.
    expect(within(nav).queryByRole('link', { name: 'Acme' })).toBeNull()
    expect(within(nav).queryByRole('link', { name: 'Docs' })).toBeNull()
    expect(within(nav).getByRole('link', { name: 'Settings' })).toBeInTheDocument()
    expect(within(nav).getByText('General')).toHaveAttribute('aria-current', 'page')
  })

  it('keeps the site alias from the URL in the section crumb link', async () => {
    await renderShell('/app/acme/docs-public/settings/general')
    const nav = await screen.findByRole('navigation', { name: 'Breadcrumb' })
    expect(within(nav).getByRole('link', { name: 'Settings' })).toHaveAttribute('href', '/app/acme/docs-public/settings/general')
  })

  it('remembers a valid scoped site as the last visited site', async () => {
    await renderShell('/app/acme/docs-public/settings/general')
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('PATCH', '/api/private/me', {
      body: { preferences: { last_site_id: 7 } },
    }))
  })

  it('owns one labelled main landmark after a first-focusable skip link', async () => {
    const { container } = await renderShell('/app/acme/docs-public/settings/general')

    const skip = await screen.findByRole('link', { name: 'Skip to main content' })
    expect(container.querySelector('a,button,input,select,textarea,[tabindex]:not([tabindex="-1"])')).toBe(skip)
    expect(skip).toHaveAttribute('href', '#main-content')
    expect(skip).toHaveAttribute('data-slot', 'skip-link')
    expect(skip).toHaveClass('sr-only', 'focus:not-sr-only', 'focus:fixed', 'focus:z-[100]', 'focus:ring-2')
    expect(container.querySelectorAll('main')).toHaveLength(1)
    expect(screen.getByRole('main', { name: 'Main content' })).toHaveAttribute('id', 'main-content')
    expect(screen.getByRole('main', { name: 'Main content' })).toHaveAttribute('tabindex', '-1')
    expect(screen.getByRole('banner', { name: 'Application header' })).toBeVisible()
    expect(screen.getByRole('complementary', { name: 'Application sidebar' })).toBeVisible()
  })

  it('has no app footer: credits and version live in Help > About', async () => {
    const { container } = await renderShell('/app/acme/docs-public/settings/general')
    await screen.findByRole('banner', { name: 'Application header' })
    expect(container.querySelector('footer')).toBeNull()
    expect(screen.queryByTestId('app-version')).toBeNull()
    expect(screen.queryByText(/IP geolocation by/)).toBeNull()
  })

  const openAbout = async () => {
    fireEvent.keyDown(await screen.findByRole('button', { name: 'Help' }), { key: 'ArrowDown' })
    fireEvent.click(await screen.findByRole('menuitem', { name: 'About Supermetry' }))
    return screen.findByRole('dialog', { name: 'About Supermetry' })
  }

  it('credits the geolocation provider in Help > About', async () => {
    await renderShell('/app/acme/docs-public/settings/general')
    const about = await openAbout()
    expect(await within(about).findByRole('link', { name: 'IP geolocation by DB-IP.com' })).toHaveAttribute(
      'href',
      'https://db-ip.com',
    )
  })

  it('shows the powered-by link and build version in Help > About', async () => {
    await renderShell('/app/acme/docs-public/settings/general')
    const about = await openAbout()
    expect(within(about).getByRole('link', { name: 'Powered by Supermetry' })).toBeInTheDocument()
    expect(await within(about).findByTestId('app-version')).toHaveTextContent(/^(v\d+\.\d+\.\d+( · dev)?|dev)$/)
  })

  it.each(['docs', 'docs-public', '7'])('keeps current site context for the %s alias', async (alias) => {
    await renderShell(`/app/acme/${alias}/settings/general`)
    expect(await screen.findByRole('link', { name: /12 live/ })).toHaveAttribute('href', `/app/acme/${alias}/realtime`)
    expect(useLiveSummary).toHaveBeenCalledWith(7)
    const settings = screen.getByRole('navigation', { name: 'Settings' })
    expect(within(settings).getByRole('link', { name: 'Project settings' })).toHaveAttribute('href', '/app/acme/docs/settings/general')
  })

  it('keeps settings and account out of the header and offers them in the sidebar', async () => {
    await renderShell('/app/acme/docs/settings/general')
    const header = await screen.findByRole('banner', { name: 'Application header' })
    expect(within(header).queryByRole('button', { name: 'Settings' })).not.toBeInTheDocument()
    expect(within(header).queryByRole('button', { name: 'Account' })).not.toBeInTheDocument()
    const sidebar = screen.getByRole('complementary', { name: 'Application sidebar' })
    expect(within(sidebar).getByRole('navigation', { name: 'Settings' })).toBeInTheDocument()
    expect(within(sidebar).getByRole('button', { name: 'Account' })).toBeInTheDocument()
  })

  it('uses the same live label for one visitor', async () => {
    useLiveSummary.mockReturnValue({
      data: { active_visitors: 1, visitors_last_30m: 9 },
      isPending: false,
      isError: false,
    })
    await renderShell('/app/acme/docs-public/settings/general')

    expect(await screen.findByRole('link', { name: /1 live/ })).toHaveTextContent('● 1 live')
  })

  it('shows a muted placeholder while loading and hides errors', async () => {
    useLiveSummary.mockReturnValue({ data: undefined, isPending: true, isError: false })
    const { unmount } = await renderShell('/app/acme/docs-public/settings/general')
    expect((await screen.findByText('— live')).closest('output')).toHaveClass('text-muted-foreground')

    unmount()
    useLiveSummary.mockReturnValue({ data: undefined, isPending: false, isError: true })
    await renderShell('/app/acme/docs-public/settings/general')
    expect(screen.queryByText(/live$/)).not.toBeInTheDocument()
  })

  it.each([
    { name: 'enabled replay with grant', enabled: true, grant: true, visible: true },
    { name: 'disabled replay with grant', enabled: false, grant: true, visible: true },
    { name: 'enabled replay without grant', enabled: true, grant: false, visible: false },
  ])('preserves identified navigation for $name even when project profiles are off', async ({ enabled, grant, visible }) => {
    useReplayAvailability.mockReturnValue({ enabled })
    const identifiedMembership = { ...membership, effective_capabilities: grant ? ['replay.read'] : [] }
    await renderShell('/app/acme/docs-public/settings/general', identifiedMembership)
    await screen.findByRole('heading', { name: 'Project settings' })
    const link = screen.queryByRole('link', { name: 'Replays' })
    if (visible) {
      expect(link).toBeVisible()
      expect(new URL(link!.getAttribute('href')!, window.location.origin).pathname).toBe('/app/acme/docs/replays')
    } else {
      expect(link).not.toBeInTheDocument()
    }
    expect(useReplayAvailability).not.toHaveBeenCalled()
  })

  it('blocks a direct anonymous route before its outlet mounts and keeps only live counts', async () => {
    const anonymousMembership: Membership = { ...membership, sites: membership.sites.map((site) => ({ ...site, tracking_policy: { instance_mode: 'anonymous', effective_mode: 'anonymous', configured_profiles_enabled: true, restrictions: ['instance_anonymous'] } })) }
    await renderShell('/app/acme/docs-public/realtime', anonymousMembership)
    expect(await screen.findByRole('heading', { name: 'Unavailable in anonymous tracking mode' })).toBeVisible()
    expect(screen.queryByRole('heading', { name: 'Realtime page' })).not.toBeInTheDocument()
    const badge = screen.getByText('12 live').closest('[tabindex="0"]')
    expect(badge).toHaveTextContent('● 12 live')
    expect(badge).toHaveAccessibleDescription('12 visitors in the last 5 minutes, 48 in the last 30. Bots, privacy signals and exclusions are not counted.')
    expect(screen.queryByRole('link', { name: /12 live/ })).not.toBeInTheDocument()
    expect(useReplayAvailability).not.toHaveBeenCalled()
    for (const label of ['Events', 'Sessions', 'Profiles', 'Replays', 'Journeys', 'Retention', 'Heatmaps', 'Web Vitals', 'Funnels', 'Realtime', 'Goals']) {
      expect(screen.queryByRole('link', { name: label })).not.toBeInTheDocument()
    }
  })

  it('does not show the badge on organization-only routes', async () => {
    await renderShell('/app/acme/settings/members')

    expect(await screen.findByRole('heading', { name: 'Organization members' })).toBeVisible()
    expect(screen.queryByText(/live$/)).not.toBeInTheDocument()
    expect(useLiveSummary).not.toHaveBeenCalled()
  })

  it('renders exactly one 48px sticky bar above the content and no project tabs', async () => {
    const { container } = await renderShell('/app/acme/docs/settings/general')
    const header = await screen.findByRole('banner', { name: 'Application header' })
    expect(header).toHaveClass('sticky', 'top-0', 'h-12')
    expect(container.querySelectorAll('.sticky:not([data-slot="sidebar-header"])')).toHaveLength(1)
    expect(screen.queryByRole('navigation', { name: 'Projects' })).not.toBeInTheDocument()
  })

  it('switches projects and organisations only from the sidebar header', async () => {
    await renderShell('/app/acme/docs/settings/general')
    const sidebar = await screen.findByRole('complementary', { name: 'Application sidebar' })
    expect(screen.queryAllByRole('link', { name: 'Other' })).toHaveLength(0)
    expect(screen.queryByRole('link', { name: 'Add project' })).not.toBeInTheDocument()
    fireEvent.pointerDown(within(sidebar).getByRole('button', { name: /Docs\s*Acme/ }), { button: 0, ctrlKey: false, pointerType: 'mouse' })
    const menu = await screen.findByRole('menu')
    // Switching site keeps the page: settings/general of the other site.
    expect(within(menu).getByRole('menuitem', { name: /Other/ })).toHaveAttribute('href', '/app/acme/other/settings/general')
    expect(within(menu).getByRole('menuitem', { name: /Add project/ })).toHaveAttribute('href', '/app/acme/sites/new')
  })

  it('marks the current project and organization and keeps add actions free of a literal plus', async () => {
    await renderShell('/app/acme/docs/settings/general')
    const sidebar = await screen.findByRole('complementary', { name: 'Application sidebar' })
    fireEvent.pointerDown(within(sidebar).getByRole('button', { name: /Docs\s*Acme/ }), { button: 0, ctrlKey: false, pointerType: 'mouse' })
    const menu = await screen.findByRole('menu')
    const names = within(menu).getAllByRole('menuitem').map((item) => item.textContent)
    expect(names).toEqual(['OOther', 'DDocs(current)', 'Add project', 'AAcme(current)', 'Add organization'])
    expect(within(menu).getByRole('menuitem', { name: /Docs.*\(current\)/ })).toHaveAttribute('href', '/app/acme/docs/settings/general')
    expect(within(menu).queryByRole('menuitem', { name: /Other.*\(current\)/ })).toBeNull()
  })

  it.each(['viewer', 'editor'] as const)('hides Add project from the switcher for a %s', async (role) => {
    await renderShell('/app/acme/docs/settings/general', { ...membership, role })
    const sidebar = await screen.findByRole('complementary', { name: 'Application sidebar' })
    fireEvent.pointerDown(within(sidebar).getByRole('button', { name: /Docs\s*Acme/ }), { button: 0, ctrlKey: false, pointerType: 'mouse' })
    const menu = await screen.findByRole('menu')
    expect(within(menu).getByRole('menuitem', { name: /Other/ })).toBeInTheDocument()
    expect(within(menu).queryByRole('menuitem', { name: /Add project/ })).toBeNull()
  })

  it('pins the header to the top with no sites and keeps Add project in the switcher', async () => {
    await renderShell('/app/acme/settings/members', { ...membership, sites: [] })
    const header = await screen.findByRole('banner', { name: 'Application header' })
    expect(header).toHaveClass('top-0')
    const settings = screen.getByRole('navigation', { name: 'Settings' })
    // Organization settings is the section on screen, so its pages are listed under it.
    expect(within(settings).getAllByRole('link')[0]).toHaveTextContent('Organization settings')
    expect(within(settings).getAllByRole('link')).toHaveLength(9)
    fireEvent.pointerDown(screen.getByRole('button', { name: /Organization: Acme/ }), { button: 0, ctrlKey: false, pointerType: 'mouse' })
    expect(await screen.findByRole('menuitem', { name: /Add project/ })).toHaveAttribute('href', '/app/acme/sites/new')
  })

  it('orders focus as skip link, sidebar, header, then main', async () => {
    await renderShell('/app/acme/docs/settings/general')
    const skip = await screen.findByRole('link', { name: 'Skip to main content' })
    const sidebar = screen.getByRole('complementary', { name: 'Application sidebar' })
    const header = screen.getByRole('banner', { name: 'Application header' })
    const main = screen.getByRole('main', { name: 'Main content' })
    const follows = (a: Node, b: Node) => Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING)
    expect(follows(skip, sidebar)).toBe(true)
    expect(follows(sidebar, header)).toBe(true)
    expect(follows(header, main)).toBe(true)
  })

  it('lists every registered keyboard shortcut in the help dialog', async () => {
    await renderShell('/app/acme/docs/settings/general')
    fireEvent.keyDown(await screen.findByRole('button', { name: 'Help' }), { key: 'ArrowDown' })
    fireEvent.click(await screen.findByRole('menuitem', { name: 'Keyboard shortcuts' }))
    const dialog = await screen.findByRole('dialog', { name: 'Keyboard shortcuts' })
    expect(within(dialog).getAllByRole('listitem').map((item) => item.textContent)).toEqual([
      'D — Toggle dark mode',
      '? — Show this help',
      'Ctrl/⌘ B — Collapse or expand the sidebar',
      'Ctrl/⌘ K — Open the command palette',
      '/ — Filter the sidebar menu',
      'Ctrl/⌘ . — Show or hide the page context panel',
      'G then a letter — Go to a page: D dashboard, E events, S sessions, R realtime, P replays, J journeys, T retention, F funnels, O goals, V revenue, , settings',
      'M — Show the last 30 days (dashboard)',
      'C — Turn period comparison on or off (dashboard)',
    ])
  })

  it('renders account pages in the same shell with account links and no site switcher', async () => {
    const { container } = await renderAppShell('/app/account/profile')
    const header = await screen.findByRole('banner', { name: 'Application header' })
    expect(header).toHaveClass('sticky', 'top-0', 'h-12')
    expect(container.querySelectorAll('main')).toHaveLength(1)
    expect(screen.getByRole('main', { name: 'Main content' })).toHaveAttribute('id', 'main-content')
    expect(screen.getByRole('heading', { name: 'Profile' })).toBeVisible()
    const crumbs = within(header).getByRole('navigation', { name: 'Breadcrumb' })
    expect(within(crumbs).getByRole('link', { name: 'Account' })).toHaveAttribute('href', '/app/account')
    expect(within(crumbs).getByText('Profile')).toHaveAttribute('aria-current', 'page')
    const sidebar = screen.getByRole('complementary', { name: 'Application sidebar' })
    const account = within(sidebar).getByRole('navigation', { name: 'Account' })
    expect(within(account).getByRole('link', { name: 'Account settings' })).toHaveAttribute('aria-current', 'page')
    expect(within(account).queryByRole('link', { name: 'Instance administration' })).toBeNull()
    expect(within(sidebar).queryByRole('navigation', { name: 'Settings' })).toBeNull()
    expect(within(sidebar).queryByRole('button', { name: /Site/ })).toBeNull()
    expect(useLiveSummary).not.toHaveBeenCalled()
    expect(privateRequest).not.toHaveBeenCalled()
  })

  it('keeps the skip link first and focus order intact outside an organization', async () => {
    queryClient.setQueryData(['auth-config'], { signup: 'open', setup_required: false, homepage_url: '', managed: false })
    const { container } = await renderAppShell('/app/admin/users', { ...me, user: { ...me.user, instance_admin: true } })
    const skip = await screen.findByRole('link', { name: 'Skip to main content' })
    expect(container.querySelector('a,button,input,select,textarea,[tabindex]:not([tabindex="-1"])')).toBe(skip)
    const sidebar = screen.getByRole('complementary', { name: 'Application sidebar' })
    const follows = (a: Node, b: Node) => Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING)
    expect(follows(skip, sidebar)).toBe(true)
    expect(follows(sidebar, screen.getByRole('banner', { name: 'Application header' }))).toBe(true)
    expect(within(sidebar).getByRole('link', { name: 'Instance administration' })).toHaveAttribute('aria-current', 'page')
    expect(useUpdateStatus).toHaveBeenCalledWith(true)
    queryClient.clear()
  })

  it('opens the command palette from the header trigger and returns focus to it on Escape', async () => {
    await renderShell('/app/acme/docs/settings/general')
    const header = await screen.findByRole('banner', { name: 'Application header' })
    const trigger = within(header).getByRole('button', { name: 'Search or jump to…' })
    trigger.focus()
    fireEvent.click(trigger)
    const dialog = await screen.findByRole('dialog', { name: 'Command palette' })
    const input = within(dialog).getByRole('combobox', { name: 'Search commands' })
    await waitFor(() => expect(input).toHaveFocus())
    fireEvent.keyDown(input, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Command palette' })).not.toBeInTheDocument())
    await waitFor(() => expect(trigger).toHaveFocus())
  })

  it('registers Ctrl/⌘ K and navigates to a page from the palette', async () => {
    const { router } = await renderShell('/app/acme/docs/settings/general')
    await screen.findByRole('banner', { name: 'Application header' })
    act(() => shortcuts.current['mod+k']())
    const dialog = await screen.findByRole('dialog', { name: 'Command palette' })
    const input = within(dialog).getByRole('combobox', { name: 'Search commands' })
    fireEvent.change(input, { target: { value: 'Realtime' } })
    await waitFor(() => expect(within(dialog).getByRole('option', { name: 'Realtime' })).toHaveAttribute('aria-selected', 'true'))
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() => expect(router.state.location.pathname).toBe('/app/acme/docs/realtime'))
    expect(await screen.findByRole('heading', { name: 'Realtime page' })).toBeVisible()
    expect(screen.queryByRole('dialog', { name: 'Command palette' })).not.toBeInTheDocument()
  })

  it('lists settings destinations read from the router tree and remembers the command run as recent', async () => {
    const { router } = await renderShell('/app/acme/docs/realtime')
    fireEvent.click(await screen.findByRole('button', { name: 'Search or jump to…' }))
    const dialog = await screen.findByRole('dialog', { name: 'Command palette' })
    const settings = within(dialog).getByRole('group', { name: 'Settings' })
    expect(within(settings).getByRole('option', { name: 'Organization settings: Members' })).toBeVisible()
    // Project settings > General is already the Pages entry for site settings, so it is not listed twice.
    expect(within(settings).queryByRole('option', { name: 'Project settings: General' })).toBeNull()
    fireEvent.click(within(settings).getByRole('option', { name: 'Organization settings: Members' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/app/acme/settings/members'))
    expect(JSON.parse(localStorage.getItem('sm.palette.recent.v1.1') ?? '[]')).toEqual(['settings:/app/acme/settings/members'])
    fireEvent.click(await screen.findByRole('button', { name: 'Search or jump to…' }))
    const again = await screen.findByRole('dialog', { name: 'Command palette' })
    expect(within(within(again).getByRole('group', { name: 'Recent' })).getAllByRole('option').map((option) => option.textContent)).toEqual(['Organization settings: Members'])
  })

  const openPalette = async () => {
    fireEvent.click(screen.getByRole('button', { name: 'Search or jump to…' }))
    return screen.findByRole('dialog', { name: 'Command palette' })
  }

  it('lists the create, language, theme, help, about and sign-out actions and switches the theme', async () => {
    await renderShell('/app/acme/docs/settings/general')
    const actions = within(await openPalette()).getByRole('group', { name: 'Actions' })
    expect(within(actions).getAllByRole('option').map((option) => option.textContent)).toEqual([
      'Create API key', 'Invite member', 'Add project', 'Change language', 'Switch theme', 'Show keyboard shortcuts', 'About Supermetry', 'Log out',
    ])
    fireEvent.click(within(actions).getByRole('option', { name: 'Switch theme' }))
    expect(toggleTheme).toHaveBeenCalledOnce()
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Command palette' })).not.toBeInTheDocument())
  })

  it('shows the keyboard shortcuts from the palette', async () => {
    await renderShell('/app/acme/docs/settings/general')
    fireEvent.click(within(await openPalette()).getByRole('option', { name: 'Show keyboard shortcuts' }))
    expect(await screen.findByRole('dialog', { name: 'Keyboard shortcuts' })).toBeVisible()
    fireEvent.keyDown(screen.getByRole('dialog', { name: 'Keyboard shortcuts' }), { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Keyboard shortcuts' })).not.toBeInTheDocument())
  })

  it('signs out from the palette', async () => {
    await renderShell('/app/acme/docs/settings/general')
    fireEvent.click(within(await openPalette()).getByRole('option', { name: 'Log out' }))
    expect(requestLogout).toHaveBeenCalledOnce()
  })

  it('returns focus to the header trigger after the theme command when opened by the shortcut', async () => {
    await renderShell('/app/acme/docs/settings/general')
    const header = await screen.findByRole('banner', { name: 'Application header' })
    const trigger = within(header).getByRole('button', { name: 'Search or jump to…' })
    act(() => shortcuts.current['mod+k']())
    const dialog = await screen.findByRole('dialog', { name: 'Command palette' })
    fireEvent.click(within(dialog).getByRole('option', { name: 'Switch theme' }))
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Command palette' })).not.toBeInTheDocument())
    await waitFor(() => expect(trigger).toHaveFocus())
  })

  it('offers no blocked analytics screen in the palette for an anonymous site', async () => {
    const anonymousMembership: Membership = { ...membership, sites: membership.sites.map((site) => ({ ...site, tracking_policy: { instance_mode: 'anonymous', effective_mode: 'anonymous', configured_profiles_enabled: true, restrictions: ['instance_anonymous'] } })) }
    await renderShell('/app/acme/docs-public/settings/general', anonymousMembership)
    fireEvent.click(await screen.findByRole('button', { name: 'Search or jump to…' }))
    const pages = within(await screen.findByRole('dialog', { name: 'Command palette' })).getByRole('group', { name: 'Pages' })
    const names = within(pages).getAllByRole('option').map((option) => option.textContent)
    expect(names).toContain('Dashboard')
    for (const label of ['Events', 'Sessions', 'Profiles', 'Replays', 'Journeys', 'Retention', 'Heatmaps', 'Web Vitals', 'Funnels', 'Realtime', 'Goals', 'Revenue', 'Cohorts']) {
      expect(names).not.toContain(label)
    }
  })

  it.each(['/app/account/profile', '/app/admin/users'])('offers the language menu in the account menu on %s with the saved language checked', async (path) => {
    const withLocale: Me = { ...me, user: { ...me.user, instance_admin: true }, preferences: { landing_page: 'overview', sites_view: 'cards', locale: 'es' } }
    await renderAppShell(path, withLocale)
    const header = await screen.findByRole('banner', { name: 'Application header' })
    expect(within(header).queryByRole('button', { name: 'Language' })).toBeNull()
    fireEvent.keyDown(await screen.findByRole('button', { name: 'Account' }), { key: 'ArrowDown' })
    fireEvent.keyDown(await screen.findByRole('menuitem', { name: 'Language' }), { key: 'ArrowRight' })
    expect(await screen.findByRole('menuitemradio', { name: /^Español/ })).toHaveAttribute('aria-checked', 'true')
  })

  it('limits the palette to account pages and organizations outside an organization', async () => {
    await renderAppShell('/app/account/profile')
    fireEvent.click(await screen.findByRole('button', { name: 'Search or jump to…' }))
    const dialog = await screen.findByRole('dialog', { name: 'Command palette' })
    expect(within(within(dialog).getByRole('group', { name: 'Pages' })).getAllByRole('option').map((option) => option.textContent)).toEqual(['Account settings', 'GitHub stars'])
    expect(within(within(dialog).getByRole('group', { name: 'Organizations' })).getAllByRole('option').map((option) => option.textContent)).toEqual(['Acme'])
    expect(within(dialog).queryByRole('group', { name: 'Projects' })).toBeNull()
  })

  it('loads the palette code only when it is first opened', async () => {
    await renderShell('/app/acme/docs/settings/general')
    const header = await screen.findByRole('banner', { name: 'Application header' })
    fireEvent.keyDown(document, { key: 'x' })
    expect(loadPalette).not.toHaveBeenCalled()
    expect(screen.queryByRole('dialog', { name: 'Command palette' })).not.toBeInTheDocument()
    expect(document.querySelector('[cmdk-root]')).toBeNull()
    fireEvent.click(within(header).getByRole('button', { name: 'Search or jump to…' }))
    expect(await screen.findByRole('dialog', { name: 'Command palette' })).toBeVisible()
    expect(loadPalette).toHaveBeenCalledOnce()
  })

  it('keeps the shell usable when the palette code fails to load, and retries on the next open', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => undefined)
    try {
      loadPalette.mockRejectedValueOnce(new Error('Failed to fetch dynamically imported module'))
      await renderShell('/app/acme/docs/settings/general')
      const header = await screen.findByRole('banner', { name: 'Application header' })
      const trigger = within(header).getByRole('button', { name: 'Search or jump to…' })
      fireEvent.click(trigger)
      expect(await screen.findByText('The command palette could not be loaded. Check your connection and try again.')).toBeVisible()
      expect(screen.getByRole('banner', { name: 'Application header' })).toBeInTheDocument()
      expect(screen.queryByRole('dialog', { name: 'Command palette' })).not.toBeInTheDocument()

      fireEvent.click(trigger)
      expect(await screen.findByRole('dialog', { name: 'Command palette' })).toBeVisible()
      expect(loadPalette).toHaveBeenCalledTimes(2)
    } finally {
      consoleError.mockRestore()
    }
  })

  it('does not retry a failing palette load until the next open', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => undefined)
    try {
      loadPalette.mockRejectedValue(new Error('offline'))
      await renderShell('/app/acme/docs/settings/general')
      const header = await screen.findByRole('banner', { name: 'Application header' })
      const trigger = within(header).getByRole('button', { name: 'Search or jump to…' })
      fireEvent.click(trigger)
      await screen.findByText(ui.palette.loadFailed)
      await new Promise((resolve) => setTimeout(resolve, 300))
      expect(loadPalette).toHaveBeenCalledTimes(1)
      expect(screen.getAllByText(ui.palette.loadFailed)).toHaveLength(1)
      expect(screen.getByRole('banner', { name: 'Application header' })).toBeInTheDocument()

      loadPalette.mockImplementation(async () => (await vi.importActual<typeof import('./paletteLoader')>('./paletteLoader')).loadPalette())
      fireEvent.click(trigger)
      expect(await screen.findByRole('dialog', { name: 'Command palette' })).toBeVisible()
      expect(loadPalette).toHaveBeenCalledTimes(2)
    } finally {
      consoleError.mockRestore()
    }
  })

  it('ignores Ctrl/⌘ K while the shortcut help dialog is open', async () => {
    await renderShell('/app/acme/docs/settings/general')
    await screen.findByRole('banner', { name: 'Application header' })
    act(() => shortcuts.current['?']())
    expect(await screen.findByRole('dialog', { name: 'Keyboard shortcuts' })).toBeVisible()
    act(() => shortcuts.current['mod+k']())
    expect(screen.queryByRole('dialog', { name: 'Command palette' })).not.toBeInTheDocument()
    expect(loadPalette).not.toHaveBeenCalled()
  })

})
