import { useQuery, useQueryClient } from '@tanstack/react-query'

import { api } from '@/lib/api'
import type { components } from '@/lib/api.gen'
import { apiProblem, type ApiProblem } from '@/lib/apiProblem'

import { livePageStaleMs, pageIsLive, refusePoll, settlePoll, usePollingNeeded } from './liveConnection'
import { liveSummaryKey, pollSummary } from './liveSummaryKey'
import { realtimePageKey } from './realtimePageKey'
import { dataErrors } from '@/messages/dataErrors'

type Problem = components['schemas']['Problem']
type Realtime = components['schemas']['RealtimeResponse']
type RealtimeApi = {
  GET: (
    path: '/api/private/realtime',
    options: { params: { query: { site_id: number } } },
  ) => Promise<{ data?: Realtime; error?: Problem; response: Response }>
}

const realtimeApi = api as unknown as RealtimeApi

export function useRealtimePage(siteId: number) {
  const queryClient = useQueryClient()
  const polling = usePollingNeeded()

  return useQuery<Realtime, ApiProblem>({
    queryKey: realtimePageKey(siteId),
    queryFn: async () => {
      const requestedAt = performance.now()
      const { data, error, response } = await realtimeApi.GET('/api/private/realtime', {
        params: { query: { site_id: siteId } },
      })
      if (error) {
        refusePoll(siteId, response.status, requestedAt)
        throw apiProblem(response, error)
      }
      if (!data) throw new Error(dataErrors.realtime.empty)
      queryClient.setQueryData(liveSummaryKey(siteId), pollSummary(queryClient, siteId, {
        active_visitors: data.active_visitors,
        visitors_last_30m: data.visitors_last_30m,
      }, response, requestedAt))
      return settlePoll('page', siteId, data, requestedAt)
    },
    staleTime: () => pageIsLive(siteId) ? livePageStaleMs : 5_000,
    refetchInterval: () => document.hidden || !polling ? false : 5_000,
    refetchIntervalInBackground: false,
  })
}
