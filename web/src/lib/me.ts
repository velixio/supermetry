import { queryOptions, useQuery } from '@tanstack/react-query'

import type { Role } from '@/components/Sidebar'
import type { ManagedSite, TrackingPolicy } from '@/features/sites/types'
import { api } from '@/lib/api'
import { apiProblem } from '@/lib/apiProblem'
import { dataErrors } from '@/messages/dataErrors'

/** web, pixel and app sites carry everything the shell needs; other kinds need a details fetch. */
export function siteNeedsDetails(kind: Site['kind']): boolean {
  return kind !== 'web' && kind !== 'pixel' && kind !== 'app'
}

export type Site = {
  install_status?: ManagedSite['install_status']
  tracking_policy?: TrackingPolicy
  id: number
  kind?: 'web' | 'pixel' | 'app'
  name: string
  slug?: string
  public_id?: string
  timezone?: string
  retention_days?: number
  profiles_enabled?: boolean
  icon_url?: string
  allowed_hosts?: string[]
  revenue_currency?: string
  revenue_currency_state?: 'unconfigured' | 'configured' | 'conflict'
  is_demo?: boolean
  demo_ready?: boolean
}

export type Membership = {
  org: { id: number; name: string; slug: string }
  role: Role
  site_ids?: number[] | null
  capabilities?: string[]
  billing_admin?: boolean
  replay_visible?: boolean
  effective_capabilities?: string[]
  sites: Site[]
}

export function canCreateSites(role: Role): boolean {
  return role === 'owner' || role === 'admin'
}

export type Me = {
  user: { id: number; name: string; email: string; totp_enabled?: boolean; password_set?: boolean; sso_linked?: boolean; instance_admin?: boolean }
  memberships: Membership[]
  demo_prompt_dismissed?: boolean
  preferences?: UserPreferences
  version?: string
  /** Set while an instance admin is signed in as this user. */
  impersonated_by_email?: string | null
  /** When the admin's session as this user ends; activity never extends it. */
  impersonation_expires_at?: string
}

export type UserPreferences = {
  landing_page: 'overview' | 'last_site'
  sites_view: 'cards' | 'table'
  last_site_id?: number | null
  /** Hides the dashboard's "In short" summary; absent means shown. */
  summary_collapsed?: boolean
  locale?: '' | 'en' | 'es' | 'de' | 'bn' | 'hi' | 'ru' | 'zh' | 'en-XA'
}

export class AuthenticationRequired extends Error {}

function isMe(value: unknown): value is Me {
  if (!value || typeof value !== 'object') return false
  const candidate = value as Partial<Me>
  return Boolean(candidate.user && Array.isArray(candidate.memberships))
}

export async function fetchMe(): Promise<Me> {
  const { data, response } = await api.GET('/api/private/me', {})
  if (response.status === 401) throw new AuthenticationRequired()
  if (!response.ok) throw apiProblem(response, data)
  if (!isMe(data)) throw new Error(dataErrors.common.invalidAccount)
  return data
}

export const meQueryOptions = queryOptions({
  queryKey: ['me'],
  queryFn: fetchMe,
  staleTime: 30_000,
  retry: (count, error) => !(error instanceof AuthenticationRequired) && count < 1,
})

export function useMe() {
  return useQuery(meQueryOptions)
}
