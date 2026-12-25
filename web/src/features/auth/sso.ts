import { useEffect, useState } from 'react'

import { ApiProblem, readApiProblem } from '@/lib/apiProblem'
import { en } from '@/messages/en'
import { sso } from '@/messages/sso'
import type { AuthConfig } from './api'
import type { SSOSearch } from './ssoSearch'

const texts: Record<string, (name: string) => string> = sso.errors

/** Keeps the outcome for this visit and calls `clean`, which must take it out of the address. */
export function useSSOOutcome(search: SSOSearch, clean: () => void): SSOSearch {
  const [outcome] = useState(() => ({ sso: search.sso, sso_error: search.sso_error }))
  const present = search.sso !== undefined || search.sso_error !== undefined
  useEffect(() => {
    if (present) clean()
    // Only the address decides whether there is something to take out.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [present])
  return outcome
}

/** The provider's name; the general term while the settings cannot be read. */
export const providerName = (config?: Pick<AuthConfig, 'sso'> | null) => config?.sso?.name || 'SSO'

export function ssoErrorText(reason: string, name: string, passwordSignIn?: AuthConfig['password_signin']): string {
  if (reason === 'exists' && passwordSignIn) return sso.errors.existsNoPassword(name)
  if (reason === 'no_account' && passwordSignIn) return sso.errors.noAccountNoPassword(name)
  return (Object.hasOwn(texts, reason) ? texts[reason]! : sso.errors.server)(name)
}

/** The reason in a refusal of a request that goes to the provider or ends a visit there. */
export function ssoReason(problem?: ApiProblem): string {
  if (problem?.status === 429) return 'rate_limited'
  if (problem?.code === 'setup_required') return 'setup'
  const reason = problem?.code?.startsWith('sso_') ? problem.code.slice('sso_'.length) : ''
  return Object.hasOwn(sso.errors, reason) ? reason : 'server'
}

export const ssoProblemText = (error: unknown, name: string) =>
  error instanceof ApiProblem ? ssoErrorText(ssoReason(error), name) : en.auth.networkError

/** A plain link, never fetched: it goes to the provider and comes back to `next`. */
export const startHref = (next: string) => `/api/private/auth/oidc/start?next=${encodeURIComponent(next)}`

async function post(path: string, body: Record<string, string>): Promise<Record<string, unknown>> {
  const response = await fetch(path, {
    method: 'POST',
    credentials: 'same-origin',
    headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
  if (!response.ok) throw await readApiProblem(response)
  return await response.json() as Record<string, unknown>
}

/** Checks the provider's address in an answer; the browser goes there next. */
export function providerURL(answer: unknown): string {
  const url = (answer as { url?: unknown } | undefined)?.url
  if (typeof url !== 'string' || !/^https?:\/\//i.test(url)) throw new ApiProblem(500)
  return url
}

/** Starts accepting an invitation through the provider; returns the address to open. */
export const startInvitation = async (token: string) => providerURL(await post('/api/private/auth/oidc/invite', { token }))

/** Sends the second factor that is still missing after `sso=code`; returns the page to go on to. */
export async function finishWithCode(code: string): Promise<string> {
  const answer = await post('/api/private/auth/oidc/code', { totp_code: code })
  return typeof answer.next === 'string' ? answer.next : ''
}
