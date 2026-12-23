import { useQuery, type UseQueryResult } from '@tanstack/react-query'

import { api } from '@/lib/api'
import type { components } from '@/lib/api.gen'
import { apiProblem, type ApiProblem } from '@/lib/apiProblem'
import type { Filter } from '@/lib/search'
import { dataErrors } from '@/messages/dataErrors'

export type VitalMetric = components['schemas']['VitalMetric']
export type VitalTrendMetric = components['schemas']['VitalTrendMetric']
export type VitalMetricName = 'lcp' | 'cls' | 'inp' | 'fcp' | 'ttfb'
export type VitalsDimension = components['schemas']['VitalsDimension']
export type VitalsResponse = components['schemas']['VitalsResponse']

export type VitalsQuery = {
  siteId: number
  dateRange: { from: string; to: string }
  filters: Filter[]
  dimension: VitalsDimension
}

export function useVitals(query: VitalsQuery): UseQueryResult<VitalsResponse, ApiProblem> {
  const body = {
    site_id: query.siteId,
    date_range: { ...query.dateRange },
    filters: query.filters.map((filter) => ({
      dimension: filter.dimension,
      operator: filter.operator,
      values: [...filter.values],
    })),
    dimension: query.dimension,
  } satisfies components['schemas']['VitalsRequest']
  return useQuery<VitalsResponse, ApiProblem>({
    queryKey: ['vitals', query.siteId, body],
    queryFn: async ({ signal }) => {
      const { data, error, response } = await api.POST('/api/private/vitals/query', { body, signal })
      if (error) throw apiProblem(response, error)
      if (!data || typeof data === 'string') {
        throw apiProblem(response, undefined, dataErrors.common.emptyApiResponse)
      }
      return data
    },
    staleTime: 300_000,
  })
}
