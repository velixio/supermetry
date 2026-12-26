import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { Onboarding } from './Onboarding'
import * as sitesApi from './api'
import type { Me } from '@/routes/app.$org'

afterEach(cleanup)
beforeEach(() => vi.restoreAllMocks())

const me = {
  demo_prompt_dismissed: true,
  memberships: [{ org: { id: 1, slug: 'acme', name: 'Acme' }, role: 'owner', sites: [], site_ids: [], capabilities: [], effective_capabilities: [] }],
} as unknown as Me

const wrap = (node: ReactNode) => <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{node}</QueryClientProvider>

function start(createSite = vi.fn().mockResolvedValue({ id: 9, slug: 'desk', public_id: 'pub123', kind: 'app' })) {
  const navigate = vi.fn()
  render(wrap(<Onboarding me={me} createSite={createSite} navigate={navigate} />))
  fireEvent.click(screen.getByRole('radio', { name: /App/ }))
  fireEvent.change(screen.getByLabelText('App name'), { target: { value: 'Desk' } })
  fireEvent.click(screen.getByRole('button', { name: 'Create app' }))
  return { createSite, navigate }
}

describe('creating an app', () => {
  it('creates the app with a DSN, and opens the setup page', async () => {
    const dsn = vi.spyOn(sitesApi, 'createAppDsn').mockResolvedValue({})
    const { createSite, navigate } = start()
    await waitFor(() => expect(navigate).toHaveBeenCalledExactlyOnceWith('/app/acme/desk/settings/installation'))
    expect(createSite).toHaveBeenCalledWith({ kind: 'app', name: 'Desk', timezone: expect.any(String), retention_days: 90 })
    expect(dsn).toHaveBeenCalledExactlyOnceWith(9, 1)
  })

  it('opens the setup page also when the DSN could not be created', async () => {
    vi.spyOn(sitesApi, 'createAppDsn').mockRejectedValue(new Error('boom'))
    const { createSite, navigate } = start()
    await waitFor(() => expect(navigate).toHaveBeenCalledWith('/app/acme/desk/settings/installation'))
    expect(createSite).toHaveBeenCalledOnce()
  })
})
