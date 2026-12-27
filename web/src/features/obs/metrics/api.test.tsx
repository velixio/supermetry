import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { expect, it, vi } from 'vitest'

import { privateRequest } from '@/features/settings/privateApi'

import { useObsMetricQuery } from './api'
import type { ObsMetricQuery } from './metricQuery'

vi.mock('@/features/settings/privateApi', () => ({ privateRequest: vi.fn() }))

it('keeps the figures of a metric while it reloads, and clears them for another metric', async () => {
  const client = new QueryClient()
  const counter: ObsMetricQuery = {
    name: 'requests', agg: 'sum', interval: '1m',
    from: '2026-08-01T00:00:00Z', to: '2026-08-01T01:00:00Z',
  }
  const data = { series: [{ points: [{ value: 20 }] }] }
  vi.mocked(privateRequest).mockResolvedValueOnce(data).mockReturnValue(new Promise(() => {}))
  const { result, rerender, unmount } = renderHook((query: ObsMetricQuery) => useObsMetricQuery(1, query), {
    initialProps: counter,
    wrapper: ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
  })
  await waitFor(() => expect(result.current.data).toEqual(data))
  rerender({ ...counter, to: '2026-08-01T01:01:00Z' })
  expect(result.current.data).toEqual(data)
  rerender({ ...counter, name: 'latency', agg: 'p95' })
  expect(result.current.data).toBeUndefined()
  expect(result.current.isPending).toBe(true)
  unmount()
  client.clear()
})
