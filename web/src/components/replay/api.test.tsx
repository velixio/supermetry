import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { useReplayAvailability, useReplayStorageShown } from './api'

const getReplaySettings = vi.fn()
const getReplayInUse = vi.fn()
const getLeftStorages = vi.fn()
vi.mock('@/lib/replay-api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/replay-api')>()),
  getLeftStorages: (...args: unknown[]) => getLeftStorages(...args),
  getReplayInUse: (...args: unknown[]) => getReplayInUse(...args),
  getReplaySettings: (...args: unknown[]) => getReplaySettings(...args),
}))

function wrapper({ children }: { children: ReactNode }) {
  return <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>
}

describe('useReplayAvailability', () => {
  it.each([true, false])('follows the environment switch (enabled=%s)', async (enabled) => {
    getReplaySettings.mockResolvedValueOnce({ enabled })
    const { result } = renderHook(() => useReplayAvailability(1), { wrapper })
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(result.current.enabled).toBe(enabled)
  })
})

describe('useReplayStorageShown', () => {
  beforeEach(() => vi.resetAllMocks())

  it('asks about the organization, and not at all without one', async () => {
    getReplayInUse.mockResolvedValueOnce(true)
    const { result } = renderHook(() => useReplayStorageShown(3), { wrapper })
    expect(result.current).toBe(false)
    await waitFor(() => expect(result.current).toBe(true))
    expect(getReplayInUse).toHaveBeenCalledWith(3, expect.anything())
    expect(renderHook(() => useReplayStorageShown(undefined), { wrapper }).result.current).toBe(false)
    expect(getReplayInUse).toHaveBeenCalledOnce()
    expect(getLeftStorages).not.toHaveBeenCalled()
  })

  it.each([
    ['a storage is on the list', { storages: [{}], earlier: [] }, true],
    ['the audit log knows one', { storages: [], earlier: [{}] }, true],
    ['there is none', { storages: [], earlier: [] }, false],
    ['the person may not see them', null, false],
  ])('without recordings it depends on the storages used before: %s', async (_, list, shown) => {
    getReplayInUse.mockResolvedValueOnce(false)
    if (list) getLeftStorages.mockResolvedValueOnce(list)
    else getLeftStorages.mockRejectedValueOnce(new Error('forbidden'))
    const { result } = renderHook(() => useReplayStorageShown(3), { wrapper })
    await waitFor(() => expect(getLeftStorages).toHaveBeenCalledOnce())
    if (shown) await waitFor(() => expect(result.current).toBe(true))
    else {
      await new Promise((resolve) => setTimeout(resolve, 20))
      expect(result.current).toBe(false)
    }
  })
})
