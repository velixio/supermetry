import { useQuery } from '@tanstack/react-query'

import { privateRequest } from '@/features/settings/privateApi'

import type { ObsMetricInfo, ObsMetricQuery, ObsMetricResult } from './metricQuery'

const base = (siteId: number) => `/api/private/sites/${siteId}/obs/metrics`

/** Metric names of an app project with kind, unit, series count and attribute keys. */
export function useObsMetrics(siteId: number, enabled = true) {
  return useQuery({
    queryKey: ['obs-metrics', siteId],
    queryFn: async ({ signal }) => (await privateRequest<{ metrics: ObsMetricInfo[] }>('GET', base(siteId), { signal })).metrics,
    enabled,
    staleTime: 60_000,
  })
}

/** One metric query; idle while `query` is null. */
export function useObsMetricQuery(siteId: number, query: ObsMetricQuery | null) {
  return useQuery({
    queryKey: ['obs-metric-query', siteId, query] as const,
    queryFn: ({ signal }) => privateRequest<ObsMetricResult>('POST', `${base(siteId)}/query`, { body: query, signal }),
    enabled: query !== null,
    // Refreshing keeps the numbers on screen. Those of another metric would get the wrong name.
    placeholderData: (data, previous) => {
      const [, site, last] = previous?.queryKey ?? []
      return site === siteId && last?.name === query?.name && last?.agg === query?.agg ? data : undefined
    },
    staleTime: 30_000,
  })
}
