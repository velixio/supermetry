import createClient, { type Middleware } from 'openapi-fetch'
import { queryClient } from './queryClient'

import { expireSession } from './session-lifecycle'
import { withoutUserSearch } from './userSearch'

import type { paths } from './api.gen'
import { localDetail } from './apiProblem'

type PrivatePaths = {
  [Path in keyof paths as Path extends `/api/public/v1${infer Rest}`
    ? `/api/private${Rest}`
    : Path extends `/api/v1${infer Rest}`
      ? `/api/private${Rest}`
    : Path extends `/api/private${string}`
      ? Path
      : never]: paths[Path]
} & {
  '/api/private/auth/config': {
    get: {
      responses: {
        200: {
          content: {
            'application/json': {
              signup: 'open' | 'invite'
              setup_required: boolean
              homepage_url: string
              geoip_source?: string
              default_retention_days?: number
              retention_forever?: boolean
              support_url?: string
              managed?: boolean
            }
          }
        }
      }
    }
  }
  '/api/private/auth/signup': {
    post: {
      requestBody: {
        content: {
          'application/json': {
            email: string
            name: string
            password: string
            org_name: string
          }
        }
      }
      responses: {
        201: {
          content: {
            'application/json': { authenticated: boolean }
          }
        }
      }
    }
  }
  '/api/private/me': {
    get: {
      responses: {
        200: {
          content: {
            'application/json': unknown
          }
        }
      }
    }
  }
  // Private-only endpoint, typed by hand like /auth/* above (not part of the public OpenAPI spec).
  '/api/private/sites/{site}/icon/refetch': {
    post: {
      parameters: {
        path: { site: number }
        header: { 'X-Supermetry-Org': string }
      }
      responses: {
        200: {
          content: {
            'application/json': {
              id: number
              public_id: string
              name: string
              timezone: string
              retention_days?: number
              allowed_hosts?: string[]
              profiles_enabled?: boolean
              install_status?: 'waiting' | 'receiving' | 'quiet'
              last_seen_at?: string | null
              icon_url: string
            }
          }
        }
        403: { content: { 'application/problem+json': { detail?: string } } }
        429: { content: { 'application/problem+json': { detail?: string } } }
      }
    }
  }
}

type ApiOptions = {
  fetch?: typeof globalThis.fetch
  /** Leaves the page after the session ended; null for a client that has no session of its own. */
  onUnauthorized?: ((loginURL: string) => void) | null
}

const csrfCookie = 'supermetry_csrf'

function readCookie(name: string): string | undefined {
  const prefix = `${encodeURIComponent(name)}=`
  const cookie = document.cookie
    .split(';')
    .map((part) => part.trim())
    .find((part) => part.startsWith(prefix))
  if (!cookie) return undefined
  try {
    return decodeURIComponent(cookie.slice(prefix.length))
  } catch {
    return undefined
  }
}

function loginURL(): string {
  const next = withoutUserSearch(`${window.location.pathname}${window.location.search}${window.location.hash}`)
  return `/login?next=${encodeURIComponent(next)}`
}

const globalFetch: typeof globalThis.fetch = (...args) => globalThis.fetch(...args)

/**
 * The server answers 401 both to an ended session and to a wrong password or code in a protected
 * form. Only the session itself can tell them apart. No clear answer counts as ended, so that
 * private data never stays on screen. Answers that arrive together share one question.
 */
function createSessionCheck(fetcher: typeof globalThis.fetch): () => Promise<boolean> {
  let asking: Promise<boolean> | undefined
  async function ended() {
    const signal = AbortSignal.timeout(10_000)
    try {
      const response = await fetcher('/api/private/me', { credentials: 'same-origin', cache: 'no-store', signal })
      return !response.ok
    } catch (error) {
      // Aborted by a sign-out that has cleared the page already.
      if (!signal.aborted && error instanceof DOMException && error.name === 'AbortError') throw error
      return true
    }
  }
  return () => (asking ??= ended().finally(() => { asking = undefined }))
}

const sessionEnded = createSessionCheck(globalFetch)

/** For a protected form that does not use the client: leaves the page if a 401 means the session ended. */
export async function leaveIfSessionEnded() {
  if (await sessionEnded()) expireSession(loginURL())
}

export function createApi(options: ApiOptions = {}) {
  const fetcher = options.fetch ?? globalFetch
  const ended = options.fetch ? createSessionCheck(options.fetch) : sessionEnded
  const client = createClient<PrivatePaths>({ baseUrl: window.location.origin, fetch: fetcher })
  const { onUnauthorized = (url: string) => expireSession(url) } = options
  const middleware: Middleware = {
    async onRequest({ request }) {
      if (!request.headers.has('X-Supermetry-Org')) {
        const me = queryClient.getQueryData<{ memberships: { org: { id: number; slug: string } }[] }>(['me'])
        let slug = ''
        try { slug = decodeURIComponent(window.location.pathname.split('/')[2] ?? '') } catch { /* Invalid paths have no tenant context. */ }
        const membership = me?.memberships.find((item) => item.org.slug === slug)
        if (membership) request.headers.set('X-Supermetry-Org', String(membership.org.id))
      }
      if (request.method !== 'GET') {
        const token = readCookie(csrfCookie)
        if (token) {
          request.headers.set('X-CSRF-Token', token)
        }
      }
      return request
    },
    async onResponse({ request, response }) {
      // Forms never send a password with GET, so a 401 there is always the session.
      if (response.status === 401 && onUnauthorized && (request.method === 'GET' || await ended())) {
        onUnauthorized(loginURL())
      }
      if (response.ok || !response.headers.get('Content-Type')?.includes('json')) return response
      const body: unknown = await response.clone().json().catch(() => undefined)
      const detail = localDetail(body, response)
      if (!detail) return response
      const headers = new Headers(response.headers)
      headers.delete('Content-Length')
      headers.delete('Content-Encoding')
      return new Response(JSON.stringify({ ...body as object, detail }), { status: response.status, statusText: response.statusText, headers })
    },
  }
  client.use(middleware)
  return client
}

export const api = createApi()
