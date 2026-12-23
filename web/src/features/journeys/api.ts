import { useQuery } from '@tanstack/react-query'

import { api } from '@/lib/api'
import type { components } from '@/lib/api.gen'
import { apiProblem, type ApiProblem } from '@/lib/apiProblem'
import type { Filter } from '@/lib/search'

import type { JourneyDirection, JourneyResponse } from './types'
import { dataErrors } from '@/messages/dataErrors'


export function useJourneyReport(
  siteId: number,
  dateRange: { from: string; to: string },
  filters: Filter[],
  direction: JourneyDirection,
  path: string,
  steps: number,
) {
  const anchor = path.trim()
  const body = {
    site_id: siteId,
    date_range: dateRange,
    filters,
    ...(anchor === '' ? {} : direction === 'start' ? { start_path: anchor } : { end_path: anchor }),
    steps,
    limit: 10,
  }
  return useQuery<JourneyResponse, ApiProblem>({
    queryKey: ['journeys', body],
    queryFn: async ({ signal }) => {
      const { data, error, response } = await api.POST('/api/private/journeys/query', { body, signal })
      if (error) throw apiProblem(response, error)
      if (!data) throw new Error(dataErrors.journeys.empty)
      return data
    },
  })
}
