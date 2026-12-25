import { afterEach, expect, it, vi } from 'vitest'

import { prefetchDashboard } from './dashboard-prefetch'
import { queryClient } from './queryClient'
import { dashboardSearch } from './search'

afterEach(() => {
  queryClient.clear()
  vi.restoreAllMocks()
})

it.each([['web', 1], ['app', 0], ['pixel', 0]] as const)('loads the chart early for a project of the kind %s: %i request', async (kind, requests) => {
  queryClient.setQueryData(['me'], {
    memberships: [{ org: { id: 1, slug: 'acme' }, sites: [{ id: 7, slug: 'shop', public_id: 'shop00000001', timezone: 'UTC', kind, tracking_policy: { instance_mode: 'identified' } }] }],
  })
  const prefetch = vi.spyOn(queryClient, 'prefetchQuery').mockResolvedValue()
  await prefetchDashboard('acme', 'shop', dashboardSearch.parse({}))
  expect(prefetch).toHaveBeenCalledTimes(requests)
})
