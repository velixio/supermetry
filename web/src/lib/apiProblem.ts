import { fmt } from '@/lib/format'
import { dataErrors } from '@/messages/dataErrors'
import { serverErrors } from '@/messages/serverErrors'
import { serverErrorText } from './serverError'

export type ApiProblemBody = { code?: string; params?: Record<string, string>; type?: string; title?: string; status?: number; detail?: string; position?: number; available_from?: string }

/** The one answer for a range that starts before the raw data still kept, in the user's language. */
export function rawRangeDetail(body: unknown): string | undefined {
  const from = body && typeof body === 'object' ? (body as ApiProblemBody).available_from : undefined
  return from ? dataErrors.common.rawRange(fmt.date(from, 'UTC')) : undefined
}

/** What tells apart the answers of the server: also an XMLHttpRequest can give it. */
export type AnswerHead = { status: number; headers: Pick<Headers, 'get'> }

/** The server's text for a limit whose delay is only in the header Retry-After. */
const delayInHeader = 'retry after the indicated delay'

// The limits of the server that end by themselves. Its other codes for 429 and 503 name what has to end first.
const limits = new Set(['rate_limited', 'integration_rate_limited', 'channel_test_rate_limited', 'repository_sync_too_soon'])

/** The time in the header Retry-After, from a second to an hour: no limit of the server lasts longer. A proxy may drop the header or name a date; then undefined. */
export function secondsToWait({ headers }: AnswerHead): number | undefined {
  const seconds = Number(headers.get('Retry-After'))
  return Number.isFinite(seconds) && seconds > 0 ? Math.min(Math.max(seconds, 1), 3600) : undefined
}

/** For a request that the server refuses only for now: how long to wait. */
function waitDetail(value: ApiProblemBody, response: AnswerHead): string | undefined {
  const locked = value.code === 'second_factor_locked'
  // A proxy sends no code, and at most a title of its own.
  const unnamed = !value.code && (!value.detail || value.detail === delayInHeader)
  if (!locked && !(response.status === 429 && (unnamed || limits.has(value.code ?? '')))) return undefined
  const seconds = secondsToWait(response) ?? 0
  const minutes = Math.ceil(seconds / 60)
  if (locked) return minutes ? dataErrors.common.secondFactorLocked(minutes) : undefined
  // Many limits last only a second or two: then the text of the code has to do, as without a time.
  if (seconds >= 60) return dataErrors.common.rateLimited(minutes)
  return unnamed ? serverErrors.rate_limited : undefined
}

/** The server names a goal filter that it cannot use only in English, without a code. */
function goalFilterDetail({ detail }: ApiProblemBody): string | undefined {
  if (detail === 'invalid filter "goal_id"') return dataErrors.goalFilter.gone
  return detail?.startsWith('invalid filter "goal_id"') && detail.endsWith('require an event goal') ? dataErrors.goalFilter.needsEvent : undefined
}

/** What went wrong in the user's language, or undefined if only the English detail of the server says it. */
export function localDetail(body: unknown, response: AnswerHead): string | undefined {
  const value = body && typeof body === 'object' ? body as ApiProblemBody : {}
  // A code says more than the date alone, for example that a goal was changed.
  return waitDetail(value, response) ?? serverErrorText(value) ?? rawRangeDetail(value) ?? goalFilterDetail(value)
}

export class ApiProblem extends Error {
  readonly status: number
  readonly type?: string
  /** Machine-readable error code from the body, e.g. "reauth_required". */
  readonly code?: string
  readonly title?: string
  readonly detail?: string
  /** For a rejected search: the character offset of the problem. */
  readonly position?: number
  /** For a range that starts before the raw data still kept: its first available date. */
  readonly available_from?: string

  constructor(status: number, body: ApiProblemBody = {}, fallback?: string) {
    super(body.detail || body.title || fallback || dataErrors.common.requestFailed(status))
    this.name = 'ApiProblem'
    this.status = status
    this.type = body.type
    this.code = typeof body.code === 'string' ? body.code : undefined
    this.title = body.title
    this.detail = body.detail
    this.position = typeof body.position === 'number' ? body.position : undefined
    this.available_from = typeof body.available_from === 'string' ? body.available_from : undefined
  }
}

/** True for a query that reached the server's time limit, or that got no place because too many others were running. */
export function isQueryTimeout(error: unknown): boolean {
  return error instanceof ApiProblem && error.status === 503 && /\/query-timeout$/.test(error.type ?? '')
}

/** One automatic retry, but not for a query that already took as long as the server allows. */
export function retryQuery(failures: number, error: unknown): boolean {
  return failures < 1 && !isQueryTimeout(error)
}

export function apiProblem(response: AnswerHead, body?: unknown, fallback?: string): ApiProblem {
  const value = body && typeof body === 'object' ? body as ApiProblemBody : {}
  const detail = localDetail(value, response)
  if (detail) return new ApiProblem(response.status, { ...value, detail }, fallback)
  // Without a word from the server: a proxy, or a server that is starting.
  const problem = new ApiProblem(response.status, value, fallback ?? (response.status === 503 ? serverErrors.server_busy : undefined))
  if (isQueryTimeout(problem)) return new ApiProblem(response.status, { ...value, detail: dataErrors.common.queryTimeout }, fallback)
  return problem
}

export async function readApiProblem(response: Response, fallback?: string): Promise<ApiProblem> {
  let body: unknown
  try { body = await response.clone().json() } catch { body = undefined }
  return apiProblem(response, body, fallback)
}
