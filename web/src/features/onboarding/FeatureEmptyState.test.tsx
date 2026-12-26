import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { Outlet, RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from '@tanstack/react-router'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { uiOnboarding } from '@/messages/uiOnboarding'

import { FeatureEmptyState, type EmptyKind } from './FeatureEmptyState'

const installed = vi.hoisted(() => ({ value: false }))
const project = vi.hoisted(() => ({ kind: 'web' }))
const member = vi.hoisted(() => ({ role: 'owner' }))
vi.mock('@/features/settings/routeContext', () => ({ useSite: () => ({ site: project, membership: member }) }))
vi.mock('./useSiteInstalled', () => ({ useSiteInstalled: () => installed.value }))

async function renderAt(ui: React.ReactNode) {
  const root = createRootRoute({ component: Outlet })
  const page = createRoute({ getParentRoute: () => root, path: '/app/$org/$site/page', component: () => <>{ui}</> })
  const router = createRouter({ routeTree: root.addChildren([page]), history: createMemoryHistory({ initialEntries: ['/app/acme/example/page'] }) })
  await router.load()
  render(<QueryClientProvider client={new QueryClient()}><RouterProvider router={router} /></QueryClientProvider>)
}

const kinds = Object.keys(uiOnboarding.empty).filter((key) => key !== 'docs') as EmptyKind[]

describe('FeatureEmptyState', () => {
  afterEach(() => {
    cleanup()
    installed.value = false
    project.kind = 'web'
    member.role = 'owner'
  })

  it.each(kinds)('renders %s with a purpose, one action and a docs link', async (kind) => {
    await renderAt(<FeatureEmptyState kind={kind} />)
    const copy = uiOnboarding.empty[kind]
    expect(await screen.findByRole('heading', { name: copy.title })).toBeVisible()
    expect(screen.getByText(copy.purpose)).toBeVisible()
    expect(screen.getAllByRole('link', { name: copy.action })).toHaveLength(1)
    expect(screen.getByRole('link', { name: 'Read the docs' })).toHaveAttribute('href', 'https://supermetry.com/docs')
  })

  it('links the action to the settings page that turns the feature on', async () => {
    await renderAt(<FeatureEmptyState kind="heatmaps" />)
    expect(await screen.findByRole('link', { name: 'Turn on heatmaps' })).toHaveAttribute('href', '/app/acme/example/settings/tracking')
  })

  it('says why a feature is off and leads to the setting', async () => {
    await renderAt(<FeatureEmptyState kind="replays" off={{ reason: 'Nothing is recorded.', action: 'Replay settings' }} />)
    expect(await screen.findByRole('link', { name: 'Replay settings' })).toHaveAttribute('href', '/app/acme/example/settings/replay')
    expect(screen.getByText('Nothing is recorded.')).toBeVisible()
    expect(screen.queryByRole('link', { name: 'Turn on replays' })).not.toBeInTheDocument()
  })

  it('uses the page handler when the page can create the thing itself', async () => {
    const create = vi.fn()
    await renderAt(<FeatureEmptyState kind="funnels" onAction={create} />)
    expect(await screen.findByText('See where visitors drop off between steps.')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Create funnel' }))
    expect(create).toHaveBeenCalledOnce()
  })

  it.each(['events', 'journeys', 'retention'] as const)('explains an empty %s page without the install action once the site receives data', async (kind) => {
    installed.value = true
    await renderAt(<FeatureEmptyState kind={kind} />)
    const copy = uiOnboarding.empty[kind]
    expect(await screen.findByRole('heading', { name: copy.title })).toBeVisible()
    expect(screen.getByText(copy.installed)).toBeVisible()
    expect(screen.queryByRole('link', { name: 'Install the tracker' })).not.toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Read the docs' })).toBeVisible()
  })

  it.each(['events', 'journeys', 'retention'] as const)('speaks of the app, not of a website, on an empty %s page of an app', async (kind) => {
    project.kind = 'app'
    await renderAt(<FeatureEmptyState kind={kind} />)
    expect(await screen.findByText(uiOnboarding.emptyApp[kind])).toBeVisible()
    expect(screen.getByRole('link', { name: 'Set up this app' })).toHaveAttribute('href', '/app/acme/example/settings/installation')
    expect(document.body).not.toHaveTextContent(/website|tracker/)
  })

  it.each(['editor', 'viewer'])('does not lead a person to the setup of an app who may not do it: %s', async (role) => {
    project.kind = 'app'
    member.role = role
    await renderAt(<FeatureEmptyState kind="events" />)
    expect(await screen.findByText(`${uiOnboarding.emptyApp.events} An owner or admin of the organization can set it up.`)).toBeVisible()
    expect(screen.queryByRole('link', { name: 'Set up this app' })).not.toBeInTheDocument()
  })

  it('keeps the settings action for features that must be turned on, even when data arrives', async () => {
    installed.value = true
    await renderAt(<FeatureEmptyState kind="heatmaps" />)
    expect(await screen.findByRole('link', { name: 'Turn on heatmaps' })).toBeVisible()
  })
})
