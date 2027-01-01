import { privateRequest } from '@/features/settings/privateApi'
import type { components } from '@/lib/api.gen'
import { api } from '@/lib/api'
import { apiProblem } from '@/lib/apiProblem'

import type { ManagedSite, SiteInput, SiteUpdate } from './types'
import type { DeletionResult } from '@/features/lifecycle/api'

export type OverviewPeriod = '24h' | '7d' | '30d'

export type OverviewSite = {
  id: number
  org_id: number
  public_id: string
  slug?: string
  is_demo?: boolean
  kind?: components['schemas']['SitesOverviewItem']['kind']
  has_data?: components['schemas']['SitesOverviewItem']['has_data']
  app?: components['schemas']['SitesOverviewItem']['app']
  name: string
  domain: string
  timezone: string
  icon_url?: string
  organization: { id: number; name: string; slug: string }
  role: 'owner' | 'admin' | 'editor' | 'viewer'
  created_at: string
  visitors: number
  previous_visitors: number
  change_percent: number | null
  sparkline: Array<{ start: string; visitors: number }>
  live_visitors: number
  last_event_at: string | null
  install_status: 'waiting' | 'receiving' | 'quiet'
  tracking_snippet: string
  /** Typed status-line facts, at most three, in priority order. */
  highlights?: ProjectHighlight[]
}

export type ProjectHighlight =
  | { kind: 'quiet'; hours: number }
  | { kind: 'new_issues'; count: number }
  | { kind: 'crash_free_drop'; points: number }
  | { kind: 'visitors_change'; percent: number }
  | { kind: 'top_source'; name: string; share: number }
  | { kind: 'steady' }

export type SitesOverviewResponse = {
  data: OverviewSite[]
  next_cursor?: string | null
}

export async function listSitesOverview(period: OverviewPeriod): Promise<SitesOverviewResponse> {
  const path = `/api/private/sites/overview?period=${period}&limit=200`
  let page = await privateRequest<SitesOverviewResponse>('GET', path)
  if (!page.next_cursor) return page

  const data = [...page.data]
  while (page.next_cursor) {
    page = await privateRequest<SitesOverviewResponse>('GET', `${path}&cursor=${encodeURIComponent(page.next_cursor)}`)
    data.push(...page.data)
  }
  return { data, next_cursor: page.next_cursor }
}

export function createSite(input: SiteInput, orgId: number): Promise<ManagedSite> {
  return privateRequest<ManagedSite>('POST', '/api/private/sites', {
    orgId,
    body: input,
  })
}

export type AppIngestKeyIssued = { key: string; prefix: string; previous_expires_at: string | null }

export function rotateAppIngestKey(siteId: number, orgId: number): Promise<AppIngestKeyIssued> {
  return privateRequest<AppIngestKeyIssued>('POST', `/api/private/sites/${siteId}/ingest-keys`, { orgId })
}

/** The first DSN of a new app: without a label, and open to every origin until some are set. */
export function createAppDsn(siteId: number, orgId: number): Promise<unknown> {
  return privateRequest('POST', `/api/private/sites/${siteId}/app/dsn-keys`, { orgId, body: { label: '', allowed_origins: [] } })
}

export async function deleteSite(siteId: number, orgId: number): Promise<DeletionResult> {
  return (await privateRequest<DeletionResult | undefined>('DELETE', `/api/private/sites/${siteId}`, { orgId })) ?? {
    scheduled: false,
    purge_at: null,
  }
}

export function getSite(siteId: number, orgId: number): Promise<ManagedSite> {
  return privateRequest<ManagedSite>('GET', `/api/private/sites/${siteId}`, { orgId })
}

export function updateSite(
  siteId: number,
  orgId: number,
  input: SiteUpdate,
): Promise<ManagedSite> {
  return privateRequest<ManagedSite>('PATCH', `/api/private/sites/${siteId}`, {
    orgId,
    body: input,
  })
}

export class SiteIconRefetchError extends Error {
  constructor(
    message: string,
    readonly status: number,
  ) {
    super(message)
    this.name = 'SiteIconRefetchError'
  }
}

export async function refetchSiteIcon(siteId: number, orgId: number): Promise<ManagedSite> {
  const { data, error, response } = await api.POST('/api/private/sites/{site}/icon/refetch', {
    params: {
      path: { site: siteId },
      header: { 'X-Supermetry-Org': String(orgId) },
    },
  })
  if (!response.ok || !data) {
    throw new SiteIconRefetchError(
      apiProblem(response, error).message,
      response.status,
    )
  }
  return data as ManagedSite
}
