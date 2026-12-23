import { fmt } from '@/lib/format'
import { dataErrors } from '@/messages/dataErrors'
export type ApiProblemBody = { code?: string; type?: string; title?: string; status?: number; detail?: string; position?: number; available_from?: string }

/** The one answer for a range that starts before the raw data still kept, in the user's language. */
export function rawRangeDetail(body: unknown): string | undefined {
  const from = body && typeof body === 'object' ? (body as ApiProblemBody).available_from : undefined
  return from ? dataErrors.common.rawRange(fmt.date(from, 'UTC')) : undefined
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

  constructor(status: number, body: ApiProblemBody = {}, fallback?: string) {
    super(body.detail || body.title || fallback || dataErrors.common.requestFailed(status))
    this.name = 'ApiProblem'
    this.status = status
    this.type = body.type
    this.code = typeof body.code === 'string' ? body.code : undefined
    this.title = body.title
    this.detail = body.detail
    this.position = typeof body.position === 'number' ? body.position : undefined
  }
}

export function apiProblem(response: Response, body?: unknown, fallback?: string): ApiProblem {
  const value = body && typeof body === 'object' ? body as ApiProblemBody : {}
  if (value.code === 'second_factor_locked') {
    const minutes = Math.ceil(Number(response.headers.get('Retry-After')) / 60)
    if (minutes > 0) return new ApiProblem(response.status, { ...value, detail: dataErrors.common.secondFactorLocked(minutes) }, fallback)
  }
  return new ApiProblem(response.status, value, fallback)
}

export async function readApiProblem(response: Response, fallback?: string): Promise<ApiProblem> {
  let body: unknown
  try { body = await response.clone().json() } catch { body = undefined }
  return apiProblem(response, body, fallback)
}
