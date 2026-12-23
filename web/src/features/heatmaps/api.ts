import { useQuery } from '@tanstack/react-query'

import { privateRequest } from '@/features/settings/privateApi'
import { api } from '@/lib/api'
import type { components } from '@/lib/api.gen'
import { apiProblem, type ApiProblem } from '@/lib/apiProblem'

import type { HeatmapDevice, HeatmapResponse, HeatmapSite } from './types'
import { dataErrors } from '@/messages/dataErrors'

type DateRange = { from: string; to: string }

export function useHeatmapSite(siteId: number, orgId: number) {
  return useQuery<HeatmapSite, ApiProblem>({
    queryKey: ['site', siteId],
    queryFn: () => privateRequest<HeatmapSite>('GET', `/api/private/sites/${siteId}`, { orgId }),
  })
}

export function useHeatmapReport(
  siteId: number,
  dateRange: DateRange,
  path: string,
  device: HeatmapDevice,
  enabled: boolean,
) {
  const body = {
    site_id: siteId,
    date_range: dateRange,
    path,
    device,
  }
  return useQuery<HeatmapResponse, ApiProblem>({
    queryKey: ['heatmap', body],
    queryFn: async ({ signal }) => {
      const result = await api.POST('/api/private/heatmaps/query', { body, signal })
      if (result.error) throw apiProblem(result.response, result.error)
      if (!result.data) throw new Error(dataErrors.heatmaps.empty)
      return result.data
    },
    enabled: enabled && path !== '',
    staleTime: 300_000,
  })
}
