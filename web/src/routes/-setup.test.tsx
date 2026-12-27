import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { SetupForm } from '@/features/auth/SetupForm'
import { setupRouteDestination } from './setup'

afterEach(cleanup)

function setupFetch(options: { signedIn?: boolean; available?: boolean; status?: number } = {}) {
  return vi.fn<typeof globalThis.fetch>(async (input) => {
    const path = new URL(input instanceof Request ? input.url : String(input), window.location.origin).pathname
    if (path === '/api/private/me') {
      return options.signedIn
        ? new Response('{"user":{"id":1},"memberships":[]}', {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        : new Response(null, { status: 401 })
    }
    if (path === '/api/private/setup/status') {
      return new Response(JSON.stringify({ available: options.available ?? false }), {
        status: options.status ?? 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }
    throw new Error(`Unexpected request: ${path}`)
  })
}

describe('setup route', () => {
  it('redirects a signed-in user to the app even without a token', async () => {
    const fetch = setupFetch({ signedIn: true })

    await expect(setupRouteDestination(undefined, fetch)).resolves.toBe('/app')
    expect(fetch).toHaveBeenCalledOnce()
  })

  it('marks a signed-out visitor without a token as invalid without probing availability', async () => {
    const fetch = setupFetch()

    await expect(setupRouteDestination(undefined, fetch)).resolves.toBe('invalid')
    expect(fetch).toHaveBeenCalledOnce()
  })

  it('marks setup as invalid when setup is unavailable', async () => {
    const fetch = setupFetch({ available: false })

    await expect(setupRouteDestination('setup-token', fetch)).resolves.toBe('invalid')
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  it('renders the existing form only when setup is available and a token is present', async () => {
    const fetch = setupFetch({ available: true })

    await expect(setupRouteDestination('setup-token', fetch)).resolves.toBeNull()
    render(<SetupForm token="setup-token" />)
    expect(screen.getByRole('button', { name: /complete setup/i })).toBeVisible()
  })

  it('fails closed when setup availability cannot be checked', async () => {
    const fetch = setupFetch({ status: 503 })

    await expect(setupRouteDestination('setup-token', fetch)).resolves.toBe('unavailable')
    expect(fetch).toHaveBeenCalledTimes(2)
  })

  it.each([
    ['is signed in', { user_id: 1, org_id: 1, authenticated: true }, '/app'],
    ['has to sign in', { user_id: 1, org_id: 1, authenticated: false }, '/login?notice=setup'],
    ['has to sign in on an older server', { user_id: 1, org_id: 1 }, '/login?notice=setup'],
  ])('goes on where the first person %s', async (_, body, target) => {
    vi.stubGlobal('fetch', vi.fn(async () => Response.json(body, { status: 201 })))
    const assign = vi.fn()
    vi.stubGlobal('location', { origin: 'https://stats.example.com', assign })
    try {
      const { container } = render(<SetupForm token="setup-token" />)
      fireEvent.submit(container.querySelector('form')!)
      await waitFor(() => expect(assign).toHaveBeenCalledExactlyOnceWith(target))
    } finally {
      vi.unstubAllGlobals()
    }
  })
})
