import '@testing-library/jest-dom/vitest'

import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

vi.mock('@tanstack/react-router', () => ({
  Link: ({ children, to, params = {} }: { children: React.ReactNode; to: string; params?: Record<string, string> }) => <a href={to.replace('$org', params.org ?? '').replace('$site', params.site ?? '')}>{children}</a>,
}))

import { AppEmptyState, AppListEmpty } from './AppEmptyState'
import { AuthorizationProvider } from '@/lib/authorization'
import { siteNeedsDetails } from '@/lib/me'

afterEach(cleanup)

const as = (role: string, children: React.ReactNode) => render(<AuthorizationProvider membership={{ role }}>{children}</AuthorizationProvider>)

describe('AppEmptyState', () => {
  it('invites setup and links to the installation page', () => {
    as('owner', <AppEmptyState org="acme" site="desk" />)
    expect(screen.getByText('No reports yet')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Set up this app' })).toHaveAttribute('href', '/app/acme/desk/settings/installation')
  })
  it('leads from an empty list to the setup, but not when a filter may have emptied it', () => {
    as('admin', <AppListEmpty text="No issues here." org="acme" site="desk" />)
    expect(screen.getByRole('link', { name: 'Open the setup steps' })).toHaveAttribute('href', '/app/acme/desk/settings/installation')
    cleanup()
    render(<AppListEmpty text="No issues here." org="acme" site="desk" filtered />)
    expect(screen.getByText('No issues here.')).toBeInTheDocument()
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
  })
  it.each(['editor', 'viewer'])('tells a person who may not set up the app whom to ask: %s', (role) => {
    as(role, <><AppEmptyState org="acme" site="desk" /><AppListEmpty text="No issues here." org="acme" site="desk" /></>)
    expect(screen.getAllByText(/An owner or admin of the organization can set it up\.$/)).toHaveLength(2)
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
  })
  it('treats app as a known kind that needs no extra site fetch', () => {
    expect(siteNeedsDetails('app')).toBe(false)
    expect(siteNeedsDetails('web')).toBe(false)
    expect(siteNeedsDetails('pixel')).toBe(false)
    expect(siteNeedsDetails(undefined)).toBe(true)
  })
})
