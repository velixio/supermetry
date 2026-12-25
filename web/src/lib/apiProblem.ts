import { fmt } from '@/lib/format'
import { dataErrors } from '@/messages/dataErrors'
import { serverErrorText } from './serverError'

export type ApiProblemBody = { code?: string; params?: Record<string, string>; type?: string; title?: string; status?: number; detail?: string; position?: number; available_from?: string }

/** The one answer for a range that starts before the raw data still kept, in the user's language. */
export function rawRangeDetail(body: unknown): string | undefined {
  const from = body && typeof body === 'object' ? (body as ApiProblemBody).available_from : undefined
  return from ? dataErrors.common.rawRange(fmt.date(from, 'UTC')) : undefined
}

/** What went wrong in the user's language, or undefined if only the English detail of the server says it. */
export function localDetail(body: unknown): string | undefined {
  return rawRangeDetail(body) ?? serverErrorText(body)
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

/** The server's text for a limit whose delay is only in the header Retry-After. */
const delayInHeader = 'retry after the indicated delay'

/** True for a query that reached the server's time limit, or that got no place because too many others were running. */
export function isQueryTimeout(error: unknown): boolean {
  return error instanceof ApiProblem && error.status === 503 && /\/query-timeout$/.test(error.type ?? '')
}

/** One automatic retry, but not for a query that already took as long as the server allows. */
export function retryQuery(failures: number, error: unknown): boolean {
  return failures < 1 && !isQueryTimeout(error)
}

export function apiProblem(response: Response, body?: unknown, fallback?: string): ApiProblem {
  const value = body && typeof body === 'object' ? body as ApiProblemBody : {}
  const locked = value.code === 'second_factor_locked'
  if (locked || (response.status === 429 && value.detail === delayInHeader)) {
    const seconds = Number(response.headers.get('Retry-After'))
    const minutes = Number.isFinite(seconds) ? Math.ceil(seconds / 60) : 0
    if (locked && minutes > 0) return new ApiProblem(response.status, { ...value, detail: dataErrors.common.secondFactorLocked(minutes) }, fallback)
    // Many limits last only a second or two, and a proxy may drop the header: then the text of the code has to do.
    if (!locked && minutes > 0 && seconds >= 60) return new ApiProblem(response.status, { ...value, detail: dataErrors.common.rateLimited(minutes) }, fallback)
  }
  const detail = localDetail(value)
  if (detail) return new ApiProblem(response.status, { ...value, detail }, fallback)
  const problem = new ApiProblem(response.status, value, fallback)
  if (isQueryTimeout(problem)) return new ApiProblem(response.status, { ...value, detail: dataErrors.common.queryTimeout }, fallback)
  return problem
}

export async function readApiProblem(response: Response, fallback?: string): Promise<ApiProblem> {
  let body: unknown
  try { body = await response.clone().json() } catch { body = undefined }
  return apiProblem(response, body, fallback)
}
