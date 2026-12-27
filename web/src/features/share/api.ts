import { createApi } from '@/lib/api'
import { secondsToWait } from '@/lib/apiProblem'
import { dataErrors } from '@/messages/dataErrors'

export type Problem = {
  type?: string
  title?: string
  status?: number
  detail?: string
}

export const shareSections = ['kpis', 'chart', 'pages', 'sources', 'locations', 'devices', 'where', 'weekly_rhythm', 'goals'] as const
export type ShareSection = (typeof shareSections)[number]

export type ShareQueryResult = {
  totals: Record<string, number>
  columns: string[]
  rows: Record<string, unknown>[]
  /** There are more rows than these. */
  next_cursor?: string
  meta?: { cohort_available_from?: string; names_grouped?: boolean }
}

export type ShareSummary = {
  sections: ShareSection[]
  theme: 'light' | 'dark' | 'system'
  date_label: string
  date?: { mode: 'rolling' | 'fixed'; days?: number; from?: string; to?: string }
  timezone?: string
  transparent_background: boolean
  read_only: boolean
  data: ShareQueryResult
}

export type CreateSiteInput = {
  name: string
  hosts: string[]
  timezone: string
  retention_days: 30
  revenue_currency: string
}

export type CreatedSite = {
  id: number
  org_id: number
  public_id: string
  name: string
  timezone: string
  retention_days: number
  allowed_hosts: string[]
  revenue_currency: string
  revenue_currency_state: 'configured'
}

type ApiResult = {
  data?: unknown
  error?: unknown
  response: Response
}

type TaskApi = {
  GET: (
    path: string,
    options?: { params?: { query?: Record<string, string | number> } },
  ) => Promise<ApiResult>
  POST: (path: string, options: { body: unknown }) => Promise<ApiResult>
}

export class ShareProblem extends Error {
  readonly type: string
  readonly status?: number
  /** After too many requests: the seconds that the server asks to wait. */
  readonly retryAfter?: number
  /** For a range that starts before the details still kept: the first day it may start on. */
  readonly availableFrom?: string

  constructor(type: string, message: string, status?: number, more: { retryAfter?: number; availableFrom?: string } = {}) {
    super(message)
    this.name = 'ShareProblem'
    this.type = type
    this.status = status
    this.retryAfter = more.retryAfter
    this.availableFrom = more.availableFrom
  }
}

function isObject(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === 'object'
}

function problemFrom(value: unknown, response: Response): ShareProblem {
  if (response.status === 429) {
    const wait = secondsToWait(response) ?? 60
    return new ShareProblem('share-rate-limited', dataErrors.common.rateLimited(Math.ceil(wait / 60)), 429, { retryAfter: wait })
  }
  const problem = isObject(value) ? value : {}
  const rawType = typeof problem.type === 'string' ? problem.type : ''
  const type =
    response.status === 401
      ? 'share-password-required'
      : rawType.split('/').pop() || 'share-unavailable'
  const detail =
    typeof problem.detail === 'string'
      ? problem.detail
      : dataErrors.share.unavailable
  return new ShareProblem(type, detail, response.status, { availableFrom: typeof problem.available_from === 'string' ? problem.available_from : undefined })
}

function sharePath(slug: string, suffix: string): string {
  return `/api/private/share/${encodeURIComponent(slug)}/${suffix}`
}

function isQueryResult(value: unknown): value is ShareQueryResult {
  if (!isObject(value) || !isObject(value.totals) || !Array.isArray(value.columns) || !Array.isArray(value.rows)) return false
  return value.columns.every((column) => typeof column === 'string') && value.rows.every(isObject) && Object.values(value.totals).every(
    (item) => typeof item === 'number' && Number.isFinite(item),
  )
}

function isSummary(value: unknown): value is ShareSummary {
  return isObject(value) && Array.isArray(value.sections) &&
    value.sections.every((section) => typeof section === 'string' && (shareSections as readonly string[]).includes(section)) &&
    (value.theme === 'light' || value.theme === 'dark' || value.theme === 'system') &&
    typeof value.date_label === 'string' && typeof value.transparent_background === 'boolean' &&
    (value.timezone === undefined || typeof value.timezone === 'string') && (value.date === undefined || isObject(value.date)) &&
    typeof value.read_only === 'boolean' && isQueryResult(value.data)
}

function isCreatedSite(value: unknown): value is CreatedSite {
  if (!isObject(value)) return false
  return (
    typeof value.id === 'number' &&
    typeof value.org_id === 'number' &&
    typeof value.public_id === 'string' &&
    typeof value.name === 'string' &&
    typeof value.timezone === 'string' &&
    typeof value.retention_days === 'number' &&
    Array.isArray(value.allowed_hosts) &&
    value.allowed_hosts.every((host) => typeof host === 'string') &&
    typeof value.revenue_currency === 'string' &&
    value.revenue_currency_state === 'configured'
  )
}

export function createShareApi(fetcher?: typeof globalThis.fetch) {
  const taskApi = createApi({
    fetch: fetcher,
    onUnauthorized: null,
  }) as unknown as TaskApi

  return {
    async loadSummary(slug: string): Promise<ShareSummary> {
      const result = await taskApi.GET(sharePath(slug, 'stats/summary'))
      if (result.error || !result.response.ok) {
        throw problemFrom(result.error, result.response)
      }
      if (!isSummary(result.data)) {
        throw new ShareProblem(
          'share-invalid-response',
          dataErrors.share.invalidDashboard,
          result.response.status,
        )
      }
      return result.data
    },

    async loadSection(slug: string, section: ShareSection): Promise<ShareQueryResult> {
      const result = await taskApi.POST(sharePath(slug, 'query'), { body: { section } })
      if (result.error || !result.response.ok) {
        throw problemFrom(result.error, result.response)
      }
      if (!isQueryResult(result.data)) {
        throw new ShareProblem('share-invalid-response', dataErrors.share.invalidSection, result.response.status)
      }
      return result.data
    },

    async open(slug: string, password: string): Promise<void> {
      const result = await taskApi.POST(sharePath(slug, 'open'), {
        body: { password },
      })
      if (result.error || !result.response.ok) {
        throw problemFrom(result.error, result.response)
      }
    },

    async createSite(input: CreateSiteInput): Promise<CreatedSite> {
      const result = await taskApi.POST('/api/private/sites', { body: input })
      if (result.error || !result.response.ok) {
        const problem = problemFrom(result.error, result.response)
        throw new Error(problem.message)
      }
      if (!isCreatedSite(result.data)) {
        throw new Error(dataErrors.share.invalidProject)
      }
      return result.data
    },
  }
}

const shareApi = createShareApi()

export const loadShareSummary = shareApi.loadSummary
export const loadShareSection = shareApi.loadSection
export const openSharedDashboard = shareApi.open
export const createFirstSite = shareApi.createSite
