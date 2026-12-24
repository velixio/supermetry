import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { renderWithRouter } from '@/features/onboarding/testUtils'
import { Onboarding } from '@/features/sites/Onboarding'
import { landingTarget } from '@/features/sites/landingTarget'

afterEach(cleanup)

const wrap = (node: ReactNode) => <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{node}</QueryClientProvider>

describe('onboarding', () => {
  it('defaults to the last visited site, or the first site, unless overview is chosen', () => {
    const single = {
      user: { id: 1, name: 'Owner', email: 'owner@example.com' },
      memberships: [{ org: { id: 1, name: 'Acme', slug: 'acme' }, role: 'owner' as const, sites: [{ id: 7, name: 'Docs', public_id: 'docs-public' }] }],
    }
    expect(landingTarget(single)).toBe('/app/acme/docs-public')
    expect(landingTarget({ ...single, memberships: [{ ...single.memberships[0], sites: [...single.memberships[0].sites, { id: 8, name: 'Shop', public_id: 'shop-public' }] }] })).toBe('/app/acme/docs-public')
  })

  it('honors overview and last-site preferences', () => {
    const me = {
      user: { id: 1, name: 'Owner', email: 'owner@example.com' },
      memberships: [{ org: { id: 1, name: 'Acme', slug: 'acme' }, role: 'owner' as const, sites: [{ id: 7, name: 'Docs', public_id: 'docs-public' }, { id: 8, name: 'Shop', public_id: 'shop-public' }] }],
    }
    expect(landingTarget({ ...me, preferences: { landing_page: 'overview', sites_view: 'cards' } })).toBeUndefined()
    expect(landingTarget({ ...me, preferences: { landing_page: 'last_site', sites_view: 'cards', last_site_id: 8 } })).toBe('/app/acme/shop-public')
  })

  it('sends members without projects to the organization, and keeps those who can add one', () => {
    const user = { id: 1, name: 'Member', email: 'member@example.com' }
    const acme = { org: { id: 1, name: 'Acme', slug: 'acme' }, role: 'viewer' as const, sites: [] }
    expect(landingTarget({ user, memberships: [acme] })).toBe('/app/acme/settings')
    expect(landingTarget({ user, memberships: [acme, { ...acme, org: { id: 2, name: 'Own', slug: 'own' }, role: 'owner' }] })).toBeUndefined()
    expect(landingTarget({ user, memberships: [] })).toBeUndefined()
  })

  it('creates a first site from a domain and opens Installation', async () => {
    const createSite = vi.fn().mockResolvedValue({
      id: 7,
      org_id: 1,
      public_id: 'site_public_123',
      name: 'Docs',
      timezone: 'Asia/Kolkata',
      retention_days: 30,
      allowed_hosts: ['docs.supermetry.com'],
      revenue_currency: 'USD',
      revenue_currency_state: 'configured',
    })
    const navigate = vi.fn()
    await renderWithRouter(
      <Onboarding
        me={{
          user: { id: 1, name: 'Owner', email: 'owner@example.com' },
          memberships: [
            {
              org: { id: 1, name: 'Acme', slug: 'acme' },
              role: 'owner',
              sites: [],
            },
          ],
        }}
        createSite={createSite}
        navigate={navigate}
      />,
    )

    fireEvent.change(screen.getByLabelText('Domain'), {
      target: { value: 'docs.supermetry.com' },
    })
    fireEvent.change(screen.getByLabelText('Raw data retention'), {
      target: { value: '90' },
    })
    fireEvent.change(screen.getByLabelText('Revenue currency (optional)'), {
      target: { value: 'usd' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Create project' }))

    await waitFor(() =>
      expect(createSite).toHaveBeenCalledWith({
        name: 'docs.supermetry.com',
        hosts: ['docs.supermetry.com', 'www.docs.supermetry.com'],
        timezone: Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC',
        retention_days: 90,
        revenue_currency: 'USD',
      }),
    )
    // The install step replaces the form: snippet tabs and the waiting status, no redirect.
    expect(await screen.findByRole('heading', { name: 'Install the tracker' })).toBeInTheDocument()
    expect(screen.getByRole('tablist', { name: 'Installation method' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Go to dashboard' })).toHaveAttribute('href', '/app/acme/site_public_123')
    expect(navigate).not.toHaveBeenCalledWith('/app/acme/site_public_123/settings/installation')
  })

  it('skips site creation and opens the organization empty state', () => {
    const navigate = vi.fn()
    render(wrap(
      <Onboarding
        me={{
          user: { id: 1, name: 'Owner', email: 'owner@example.com' },
          memberships: [
            {
              org: { id: 1, name: 'Acme', slug: 'acme' },
              role: 'owner',
              sites: [],
            },
          ],
        }}
        createSite={vi.fn()}
        navigate={navigate}
      />,
    ))

    fireEvent.click(screen.getByRole('button', { name: 'Skip for now' }))
    expect(navigate).toHaveBeenCalledWith('/app/acme/sites')
  })
})
