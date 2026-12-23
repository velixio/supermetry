import type { PropsWithChildren } from 'react'
import { QueryClientProvider } from '@tanstack/react-query'
import { renderHook, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { useFunnelResult } from '@/features/funnels/api'
import { useHeatmapReport } from '@/features/heatmaps/api'
import { useJourneyReport } from '@/features/journeys/api'
import { useRetentionReport } from '@/features/retention/api'
import { useRevenueBreakdown, useRevenueCustomers } from '@/features/revenue/revenueReportApi'
import { useSession, useSessions } from '@/features/sessions/api'
import { useVitals } from '@/features/vitals/api'
import { dataErrors } from '@/messages/dataErrors'

import { ApiProblem } from './apiProblem'
import { downloadStatsCSV } from './csv'
import { queryClient } from './queryClient'
import { useBreakdown, useRealtime, useStats, useTimeseries, type StatsQuery } from './stats'

const range = { from: '2026-09-01', to: '2026-09-30' }
const query: StatsQuery = { siteId: 7, dateRange: range, metrics: ['visitors'], filters: [], timezone: 'UTC' }
const steps = [{ type: 'page', match: 'prefix', value: '/' }, { type: 'page', match: 'prefix', value: '/b' }] as never[]
const fetchMock = vi.fn()

beforeEach(() => {
  queryClient.clear()
  fetchMock.mockReset().mockImplementation(async () => new Response(
    JSON.stringify({ type: 'https://supermetry.com/problems/query-timeout', title: 'Query timed out', status: 503, detail: 'too many other queries are running; try again in a moment' }),
    { status: 503, headers: { 'Content-Type': 'application/problem+json' } },
  ))
  vi.stubGlobal('fetch', fetchMock)
})
afterEach(() => vi.unstubAllGlobals())

const wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>

// The app's own query client: a refused report must not be asked for again on
// its own, and its text must come from the catalogue.
it.each<[string, () => { error: unknown }]>([
  ['stats', () => useStats(query)],
  ['timeseries', () => useTimeseries(query, 'day')],
  ['breakdown', () => useBreakdown({ ...query, dimensions: ['page'] })],
  ['realtime', () => useRealtime(7)],
  ['funnel', () => useFunnelResult(7, range, steps, 'visitors' as never, 'session' as never)],
  ['journeys', () => useJourneyReport(7, range, [], 'start', '/', 3)],
  ['retention', () => useRetentionReport(7, range, [], 'week' as never, 'visitor' as never)],
  ['sessions', () => useSessions(7, range, [])],
  ['session', () => useSession(7, '42')],
  ['vitals', () => useVitals({ siteId: 7, dateRange: range, filters: [], dimension: 'page' })],
  ['heatmap', () => useHeatmapReport(7, range, '/', 'desktop' as never, true)],
  ['revenue', () => useRevenueBreakdown(7, 1, { ...range, breakdown: 'source', attribution: 'event', lookbackDays: 30 })],
  ['revenue customers', () => useRevenueCustomers(7, 1, range.from, range.to, '', true)],
])('%s: a refused report is asked for once and has a translated text', async (_, hook) => {
  const { result, unmount } = renderHook(hook, { wrapper })
  await waitFor(() => expect(result.current.error).toBeInstanceOf(ApiProblem), { timeout: 4000 })
  expect((result.current.error as ApiProblem).message).toBe(dataErrors.common.queryTimeout)
  expect((result.current.error as ApiProblem).detail).toBe(dataErrors.common.queryTimeout)
  expect(fetchMock).toHaveBeenCalledTimes(1)
  unmount()
})

it('a refused CSV export has a translated text', async () => {
  await expect(downloadStatsCSV(query)).rejects.toThrow(dataErrors.common.queryTimeout)
})
