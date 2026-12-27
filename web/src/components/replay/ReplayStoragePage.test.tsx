import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { getLeftStorages, getReplayStorage, ReplayApiError, stopOldReplayStorage, type ReplayStorageSettings } from '@/lib/replay-api'

import { ReplayStoragePage } from './ReplayStoragePage'

vi.mock('@/lib/replay-api', async (original) => ({
  ...(await original<typeof import('@/lib/replay-api')>()),
  getLeftStorages: vi.fn(async () => ({ storages: [], earlier: [] })),
  getReplayStorage: vi.fn(),
  stopOldReplayStorage: vi.fn(),
}))

afterEach(cleanup)

const settings: ReplayStorageSettings = {
  backend: { value: 'disk', locked: false },
  dir: { value: '/mnt/new', locked: false },
  s3: { value: { endpoint: '', bucket: '', region: '', access_key: '', prefix: '', secret_key_set: false }, locked: false },
}

it('asks for the confirmation of the account before it stops the use of the old storage', async () => {
  vi.mocked(getReplayStorage).mockResolvedValue({ ...settings, old_storage: { backend: 'disk', place: '/mnt/old', state: 'files_left', files: 1, not_copied: 1, refused_files: 0, failed_files: 0, failed_names: [], other_files: 0, other_names: [] } })
  vi.mocked(stopOldReplayStorage)
    .mockRejectedValueOnce(new ReplayApiError(403, 'confirm', 'reauth_required'))
    .mockResolvedValueOnce(settings)
  vi.stubGlobal('fetch', vi.fn(async () => new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } })))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['me'], { user: { password_set: true } })
  render(<QueryClientProvider client={client}><ReplayStoragePage /></QueryClientProvider>)

  fireEvent.click(await screen.findByRole('button', { name: 'Stop using the old storage' }))
  fireEvent.click(screen.getByRole('button', { name: 'Stop using the old storage' }))
  fireEvent.change(await screen.findByLabelText('Password'), { target: { value: 'secret' } })
  fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))

  await waitFor(() => expect(stopOldReplayStorage).toHaveBeenCalledTimes(2))
  expect(stopOldReplayStorage).toHaveBeenLastCalledWith('/mnt/old', 1)
  await waitFor(() => expect(screen.queryByText('Old storage')).toBeNull())
  // The storage is on the list of those used before now.
  await waitFor(() => expect(getLeftStorages).toHaveBeenCalledTimes(2))
  vi.unstubAllGlobals()
})
