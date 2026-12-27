import { queryOptions, useQuery, useQueryClient, type QueryKey, type UseQueryOptions, type UseQueryResult } from '@tanstack/react-query'

import { api } from './api'
import type { components } from './api.gen'
import { apiProblem, retryQuery, type ApiProblem } from './apiProblem'
import { useCohortStart } from './cohortStart'
import { serializeFilters } from './search'
import { activeLocale } from '@/lib/i18n/intl'
import { dataErrors } from '@/messages/dataErrors'

type DateRange = components['schemas']['DateRange']
type Metric = components['schemas']['Metric']
type Dimension = string
type Filter = components['schemas']['Filter']
type OrderBy = components['schemas']['OrderBy']
type QueryResponse = components['schemas']['QueryResponse']
type Realtime = components['schemas']['RealtimeResponse']
type Problem = components['schemas']['Problem']
type Compare = 'off' | 'previous_period' | 'previous_year'
export type TimeseriesInterval = 'hour' | 'day' | 'week' | 'month'
type TimeseriesApi = {
  GET: (
    path: '/api/private/stats/timeseries',
    options: {
      params: { query: Record<string, string | number | boolean | string[] | undefined> }
      signal?: AbortSignal
    },
  ) => Promise<{ data?: QueryResponse | string; error?: Problem; response: Response }>
}
type BreakdownApi = {
  GET: (
    path: '/api/private/stats/breakdown',
    options: { params: { query: Record<string, string | number | boolean | string[] | undefined> }; signal?: AbortSignal },
  ) => Promise<{ data?: QueryResponse | string; error?: Problem; response: Response }>
}

const timeseriesApi = api as unknown as TimeseriesApi
const breakdownApi = api as unknown as BreakdownApi

export type StatsQuery = {
  siteId: number
  trackingMode?: 'anonymous' | 'identified'
  dateRange: DateRange
  metrics: Metric[]
  dimensions?: Dimension[]
  filters: Filter[]
  orderBy?: OrderBy[]
  limit?: number
  cursor?: string
  compare?: Compare
  /** With `compare`: in a range that ends today, the last day of the comparison counts only until this time of day. */
  compareUntilNow?: boolean
  timezone?: string
  live?: boolean
  includeImported?: boolean
}

type QueryBody = components['schemas']['QueryRequest']

function normalizedBody(query: StatsQuery): QueryBody {
  return {
    site_id: query.siteId,
    date_range: { ...query.dateRange },
    metrics: [...query.metrics],
    ...(query.dimensions ? { dimensions: [...query.dimensions] } : {}),
    filters: query.filters.map((filter) => ({
      dimension: filter.dimension,
      operator: filter.operator,
      values: [...filter.values],
    })),
    ...(query.orderBy
      ? { order_by: query.orderBy.map((order) => ({ ...order })) }
      : {}),
    ...(query.limit === undefined ? {} : { limit: query.limit }),
    ...(query.cursor === undefined ? {} : { cursor: query.cursor }),
    ...(query.compare && query.compare !== 'off'
      ? { compare: query.compare, ...(query.compareUntilNow ? { compare_until: 'now' as const } : {}) }
      : {}),
    ...(query.timezone === undefined ? {} : { timezone: query.timezone }),
    include_imported: query.includeImported !== false,
  }
}

function localToday(timeZone: string): string {
  let formatter: Intl.DateTimeFormat
  try {
    formatter = new Intl.DateTimeFormat(activeLocale(), {
      timeZone,
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
    })
  } catch {
    formatter = new Intl.DateTimeFormat(activeLocale(), {
      timeZone: 'UTC',
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
    })
  }
  const parts = formatter.formatToParts(new Date())
  const read = (type: Intl.DateTimeFormatPartTypes) =>
    parts.find((part) => part.type === type)?.value ?? ''
  return `${read('year')}-${read('month')}-${read('day')}`
}

function includesToday(query: StatsQuery): boolean {
  const today = localToday(query.timezone ?? 'UTC')
  return query.dateRange.from <= today && today <= query.dateRange.to
}

function missingResponse(response: Response): ApiProblem {
  return apiProblem(response, { type: 'about:blank', title: dataErrors.common.emptyApiResponse })
}

/** Asking again gives the same answer: no access, or a range before the raw data kept. */
function terminalError(error: ApiProblem | null): boolean {
  return error?.status === 401 || error?.status === 403 || error?.available_from !== undefined
}

/** A report. The page around learns from which day on a cohort in its filter is complete. */
function useReport(options: UseQueryOptions<QueryResponse, ApiProblem>): UseQueryResult<QueryResponse, ApiProblem> {
  const result = useQuery<QueryResponse, ApiProblem>(options)
  useCohortStart(result.data?.meta?.cohort_available_from)
  return result
}

function useStatsRetry(queryKey: QueryKey) {
  const client = useQueryClient()
  const retry = (client.getQueryDefaults(queryKey).retry
    ?? client.getDefaultOptions().queries?.retry
    ?? 3) as NonNullable<UseQueryOptions<unknown, ApiProblem>['retry']>
  return (failureCount: number, error: ApiProblem) => {
    if (terminalError(error)) return false
    if (typeof retry === 'function') return retry(failureCount, error)
    return retry === true || (typeof retry === 'number' && failureCount < retry)
  }
}

export function useStats(
  query: StatsQuery,
): UseQueryResult<QueryResponse, ApiProblem> {
  const body = normalizedBody(query)
  const current = includesToday(query)
  const queryKey = ['stats', query.siteId, body, ...(query.trackingMode ? [query.trackingMode] : [])]
  const retry = useStatsRetry(queryKey)
  return useReport({
    queryKey,
    retry,
    queryFn: async ({ signal }) => {
      const { data, error, response } = await api.POST('/api/private/query', {
        body,
        signal,
      })
      if (error) throw apiProblem(response, error)
      if (!data || typeof data === 'string') {
        throw missingResponse(response)
      }
      return data
    },
    staleTime: current ? 30_000 : 300_000,
    refetchInterval: query.live === true && current
      ? (state) => terminalError(state.state.error) ? false : 30_000
      : false,
  })
}

export function useTimeseries(
  query: StatsQuery,
  interval: TimeseriesInterval,
  enabled = true,
): UseQueryResult<QueryResponse, ApiProblem> {
  const options = timeseriesQueryOptions(query, interval)
  const retry = useStatsRetry(options.queryKey)
  return useReport({ ...options, enabled, retry })
}

export function timeseriesParams(query: StatsQuery, interval: TimeseriesInterval) {
  return {
    site_id: query.siteId,
    period: 'custom' as const,
    date_from: query.dateRange.from,
    date_to: query.dateRange.to,
    timezone: query.timezone,
    metrics: query.metrics.join(','),
    filter: serializeFilters(query.filters),
    ...(query.compare && query.compare !== 'off' ? { compare: query.compare } : {}),
    interval,
    include_imported: query.includeImported !== false,
  }
}

export function timeseriesQueryOptions(query: StatsQuery, interval: TimeseriesInterval) {
  const params = timeseriesParams(query, interval)
  const current = includesToday(query)
  const queryKey = ['stats', query.siteId, 'timeseries', params, ...(query.trackingMode ? [query.trackingMode] : [])]
  return queryOptions<QueryResponse, ApiProblem>({
    queryKey,
    retry: (failureCount, error) => !terminalError(error) && retryQuery(failureCount, error),
    queryFn: async ({ signal }) => {
      const { data, error, response } = await timeseriesApi.GET(
        '/api/private/stats/timeseries',
        { params: { query: params }, signal },
      )
      if (error) throw apiProblem(response, error)
      if (!data || typeof data === 'string') throw missingResponse(response)
      return data
    },
    staleTime: current ? 30_000 : 300_000,
    refetchInterval: query.live === true && current
      ? (state) => terminalError(state.state.error) ? false : 30_000
      : false,
  })
}

export function useBreakdown(query: StatsQuery, enabled = true): UseQueryResult<QueryResponse, ApiProblem> {
  const params = {
    site_id: query.siteId,
    period: 'custom' as const,
    date_from: query.dateRange.from,
    date_to: query.dateRange.to,
    timezone: query.timezone,
    metrics: query.metrics.join(','),
    filter: serializeFilters(query.filters),
    ...(query.compare && query.compare !== 'off' ? { compare: query.compare } : {}),
    dimension: query.dimensions ?? [],
    ...(query.limit === undefined ? {} : { limit: String(query.limit) }),
    include_imported: query.includeImported !== false,
    cursor: query.cursor,
  }
  const current = includesToday(query)
  const queryKey = ['stats', query.siteId, 'breakdown', params, ...(query.trackingMode ? [query.trackingMode] : [])]
  const retry = useStatsRetry(queryKey)
  return useReport({
    queryKey,
    enabled,
    retry,
    queryFn: async ({ signal }) => {
      const { data, error, response } = await breakdownApi.GET('/api/private/stats/breakdown', { params: { query: params }, signal })
      if (error) throw apiProblem(response, error)
      if (!data || typeof data === 'string') throw missingResponse(response)
      return data
    },
    staleTime: current ? 30_000 : 300_000,
  })
}

export function useRealtime(
  siteId: number,
  trackingMode?: StatsQuery['trackingMode'],
): UseQueryResult<Realtime, ApiProblem> {
  const queryKey = ['realtime', siteId, ...(trackingMode ? [trackingMode] : [])]
  const retry = useStatsRetry(queryKey)
  return useQuery<Realtime, ApiProblem>({
    queryKey,
    retry,
    queryFn: async () => {
      const { data, error, response } = await api.GET(
        '/api/private/realtime',
        { params: { query: { site_id: siteId } } },
      )
      if (error) throw apiProblem(response, error)
      return data
    },
    staleTime: 30_000,
    refetchInterval: (state) => terminalError(state.state.error) ? false : 30_000,
  })
}
