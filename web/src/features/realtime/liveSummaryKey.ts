import type { QueryClient } from '@tanstack/react-query'

import type { components } from '@/lib/api.gen'

import { clockChangeMs, settlePoll } from './liveConnection'

type Summary = components['schemas']['RealtimeSummary']
export type TimedSummary = Summary & { at?: number }

export const liveSummaryKey = (siteId: number) => ['realtime-summary', siteId] as const

export function pollSummary(client: QueryClient, siteId: number, data: Summary, response: Response, requestedAt: number) {
  const at = Date.parse(response.headers?.get('X-Realtime-At') ?? '')
  if (!Number.isFinite(at)) return settlePoll('summary', siteId, data, requestedAt)
  const previous = client.getQueryData<TimedSummary>(liveSummaryKey(siteId))
  // Far older counts mean that the server's clock was set back, not that the answer is late.
  const late = previous?.at !== undefined && previous.at > at && previous.at - at < clockChangeMs
  const newest = late ? previous : { ...data, at }
  return settlePoll('summary', siteId, newest, requestedAt)
}
