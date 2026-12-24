import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { expect, it, vi } from 'vitest'

const privateRequest = vi.hoisted(() => vi.fn())
vi.mock('./privateApi', () => ({ privateRequest }))

import { useNotificationHistory } from './notificationHistoryApi'

it('joins the pages and keeps the filters', async () => {
  privateRequest.mockImplementation((_method: string, path: string) => Promise.resolve(path.includes('cursor=') ? { data: [{ id: 1 }], next_cursor: null } : { data: [{ id: 3 }, { id: 2 }], next_cursor: 'a+b' }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>
  const { result } = renderHook(() => useNotificationHistory(4, 3, { status: 'failed' }), { wrapper })
  await waitFor(() => expect(result.current.hasNextPage).toBe(true))
  await act(async () => { await result.current.fetchNextPage() })
  await waitFor(() => expect(result.current.data?.data.map((item) => item.id)).toEqual([3, 2, 1]))
  expect(result.current.hasNextPage).toBe(false)
  expect(privateRequest.mock.calls.map((call) => call[1])).toEqual([
    '/api/private/sites/4/notification-history?include=issue_webhooks&status=failed',
    '/api/private/sites/4/notification-history?include=issue_webhooks&status=failed&cursor=a%2Bb',
  ])
})
