import { useQuery } from '@tanstack/react-query'

import { api } from '@/lib/api'
import type { components } from '@/lib/api.gen'
import { apiProblem, type ApiProblem } from '@/lib/apiProblem'
import type { Filter } from '@/lib/search'

import type { RetentionIdentity, RetentionInterval, RetentionResponse } from './types'
import { dataErrors } from '@/messages/dataErrors'

export function useRetentionReport(
  siteId: number,
  dateRange: { from: string; to: string },
  filters: Filter[],
  interval: RetentionInterval,
  identity: RetentionIdentity | undefined,
) {
  const body: components['schemas']['RetentionRequest'] = {
    site_id: siteId,
    date_range: dateRange,
    filters,
    interval,
    identity: identity ?? 'profile',
    fallback_to_anonymous: identity === undefined,
  }
  return useQuery<RetentionResponse, ApiProblem>({
    queryKey: ['retention', body],
    queryFn: async ({ signal }) => {
      const { data, error, response } = await api.POST('/api/private/retention/query', { body, signal })
      if (error) throw apiProblem(response, error)
      if (!data) throw new Error(dataErrors.retention.empty)
      return data as RetentionResponse
    },
  })
}
