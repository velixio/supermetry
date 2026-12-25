// Part of the first load, because routes read their address before their page is loaded: no texts in here.

/** What the server says in the address after a visit to the provider. */
export type SSOSearch = { sso?: 'code' | 'connected' | 'confirmed'; sso_error?: string }

const outcomes = ['code', 'connected', 'confirmed'] as const

export function parseSSOSearch(value: unknown): SSOSearch {
  const search = value && typeof value === 'object' ? value as Record<string, unknown> : {}
  const outcome = outcomes.find((item) => item === search.sso)
  const reason = search.sso_error
  return {
    ...(outcome ? { sso: outcome } : {}),
    // The value itself is never shown: ssoErrorText has one text for every reason that it does not know.
    ...(reason === undefined ? {} : { sso_error: typeof reason === 'string' && /^[a-z][a-z_]{0,39}$/.test(reason) ? reason : 'server' }),
  }
}

const nextKey = 'supermetry-sso-next'

// After a failure at the provider the server returns to the sign-in page without `next`. Every other page
// that loads ends the visit and forgets it (main.tsx), so that nobody else is offered this person's page.
export function rememberNext(next: string) {
  try { sessionStorage.setItem(nextKey, next) } catch { /* Storage may be disabled. */ }
}
export function rememberedNext(): string | undefined {
  try { return sessionStorage.getItem(nextKey) ?? undefined } catch { return undefined }
}
export function forgetNext() {
  try { sessionStorage.removeItem(nextKey) } catch { /* Storage may be disabled. */ }
}
