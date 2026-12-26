import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

const entry = { target_type: 'site', target_id: 7, created_at: '2026-10-12T08:00:00Z' }
vi.mock('./privateApi', async (original) => ({
  ...await original<typeof import('./privateApi')>(),
  privateRequest: async () => ({ data: [
    { ...entry, id: 3, action: 'site.replay_settings_changed', metadata: { changes: [
      { setting: 'mask', old: false, new: true },
      { setting: 'triggers.url_patterns', old: [], new: ['/shop/*'] },
    ] } },
    { ...entry, id: 2, action: 'site.updated', metadata: { fields: 1 } },
    { ...entry, id: 1, action: 'site.deleted', metadata: null },
  ] }),
}))

import { AuditPage } from './SettingsPages'

afterEach(cleanup)

it('shows the old and the new value of each changed setting', async () => {
  render(<QueryClientProvider client={new QueryClient()}><AuditPage orgId={1} /></QueryClientProvider>)
  expect(await screen.findByText('mask: false → true')).toBeVisible()
  expect(screen.getByText('triggers.url_patterns: [] → ["/shop/*"]')).toBeVisible()
  expect(screen.getAllByText(/→/)).toHaveLength(2)
  expect(screen.getByText('site.updated')).toBeVisible()
  expect(screen.getByText('site.deleted')).toBeVisible()
})
