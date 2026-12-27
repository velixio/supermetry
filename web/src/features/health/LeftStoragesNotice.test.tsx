import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, expect, it, vi } from 'vitest'

import { getLeftStorages, ReplayApiError, type LeftStorage } from '@/lib/replay-api'

import { HealthPage } from './HealthPage'
import { LeftStoragesNotice } from './LeftStoragesNotice'

vi.mock('@tanstack/react-router', () => ({
  Link: ({ children, params }: { children: ReactNode; params: { org: string } }) => <a href={`/app/${params.org}/settings/replay-storage`}>{children}</a>,
}))
vi.mock('@/lib/replay-api', async (original) => ({ ...(await original<typeof import('@/lib/replay-api')>()), getLeftStorages: vi.fn() }))

vi.mock('@/features/settings/privateApi', () => ({ privateRequest: vi.fn(async () => ({ instance_scope: false, rollup_backfill: { status: 'finished' }, site_drops: [] })) }))

afterEach(() => { cleanup(); vi.clearAllMocks() })

const storage = (state: LeftStorage['state'], change: Partial<LeftStorage> = {}): LeftStorage => ({
  id: state, backend: 'disk', place: `/mnt/${state}`, left_at: '2026-10-01T10:00:00Z', reason: 'left_in_place', state,
  secret_key_set: false, pending_deletions: 0, error: null, error_at: null, last_ok_at: null,
  files: null, unknown_files: null, unknown_bytes: null, counted_at: null, count_tried_at: null, kept_reason: null, vanished_kinds: [], ...change,
})

function show() {
  render(<QueryClientProvider client={new QueryClient()}><LeftStoragesNotice org="acme" /></QueryClientProvider>)
}

it.each<[LeftStorage['state'], Partial<LeftStorage>?]>([
  ['away'], ['unconfirmed'], ['refuses_deletions'],
  ['away', { error: 'files_vanished', vanished_kinds: ['replay'] }],
  ['ok', { kept_reason: 'files_vanished' }],
  ['in_use', { error: 'used_storage_lost', pending_deletions: 1 }],
])('links to the storage that deletions do not reach: %s %j', async (state, change) => {
  vi.mocked(getLeftStorages).mockResolvedValue({ storages: [storage('ok'), storage(state, change)], earlier: [] })
  show()
  expect(await screen.findByRole('status')).toHaveTextContent('Deletions do not reach 1 storage that was used before. Files of deleted people can still be there.')
  expect(screen.getByRole('link', { name: 'Open Replay storage' })).toHaveAttribute('href', '/app/acme/settings/replay-storage')
})

it.each([
  ['deletions reach all', () => vi.mocked(getLeftStorages).mockResolvedValue({ storages: [storage('ok', { kept_reason: 'count_failed' }), storage('in_use')], earlier: [] })],
  ['the person may not see them', () => vi.mocked(getLeftStorages).mockRejectedValue(new ReplayApiError(403, 'forbidden'))],
])('says nothing if %s', async (_, prepare) => {
  prepare()
  show()
  await waitFor(() => expect(getLeftStorages).toHaveBeenCalledTimes(1))
  await Promise.resolve()
  expect(screen.queryByRole('status')).not.toBeInTheDocument()
})

it.each([['acme', 1], [undefined, 0]])('is on Data health for an owner who is no administrator of the instance: %s', async (storagesOrg, asked) => {
  vi.mocked(getLeftStorages).mockResolvedValue({ storages: [storage('away')], earlier: [] })
  render(<QueryClientProvider client={new QueryClient()}><HealthPage storagesOrg={storagesOrg} /></QueryClientProvider>)
  if (asked) expect(await screen.findByRole('link', { name: 'Open Replay storage' })).toBeVisible()
  else expect(await screen.findByRole('heading', { name: 'Data health' })).toBeVisible()
  expect(getLeftStorages).toHaveBeenCalledTimes(asked)
})
