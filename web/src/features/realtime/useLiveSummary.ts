import { useEffect, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import { api } from '@/lib/api'
import type { components } from '@/lib/api.gen'

type LiveSummary = components['schemas']['RealtimeSummary']

class LiveSummaryError extends Error {
  constructor(readonly status: number, message: string) {
    super(message)
    this.name = 'LiveSummaryError'
  }
}

import { refusePoll, usePollingNeeded } from './liveConnection'
import { liveSummaryKey, pollSummary, type TimedSummary } from './liveSummaryKey'
import { dataErrors } from '@/messages/dataErrors'

export { liveSummaryKey }

export function useLiveSummary(siteId: number) {
  const client = useQueryClient()
  const polling = usePollingNeeded()
  const [visible, setVisible] = useState(() => !document.hidden)

  useEffect(() => {
    const onVisibilityChange = () => setVisible(!document.hidden)
    document.addEventListener('visibilitychange', onVisibilityChange)
    return () => document.removeEventListener('visibilitychange', onVisibilityChange)
  }, [])

  return useQuery<TimedSummary, LiveSummaryError, LiveSummary>({
    queryKey: liveSummaryKey(siteId),
    queryFn: async () => {
      const requestedAt = performance.now()
      const result = await api.GET('/api/private/realtime/summary', {
        params: { query: { site_id: siteId } },
      })
      const status = result.response.status
      if (result.error) {
        refusePoll(siteId, status, requestedAt)
        throw new LiveSummaryError(status, result.error.detail ?? result.error.title)
      }
      if (!result.data) {
        throw new LiveSummaryError(status, dataErrors.realtime.emptySummary)
      }
      return pollSummary(client, siteId, result.data, result.response, requestedAt)
    },
    select: ({ active_visitors, visitors_last_30m }) => ({ active_visitors, visitors_last_30m }),
    staleTime: 15_000,
    refetchInterval: visible && polling ? 30_000 : false,
    refetchIntervalInBackground: false,
    retry: (failureCount, error) => error.status !== 403 && failureCount < 1,
  })
}
