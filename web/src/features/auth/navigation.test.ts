import { describe, expect, it } from 'vitest'
import { safeAuthNext } from './navigation'

describe('safeAuthNext', () => {
  it.each([
    ['/app/acme/site?range=7d#top', '/app/acme/site?range=7d#top'],
    ['/app/../app/x', '/app/x'],
    ['/a//b', '/a//b'],
    ['https://other.test/', '/'],
    ['//other.test/x', '/'],
    ['/\\other.test', '/'],
    ['/\t/other.test', '/'],
    ['/\t/[', '/'],
    ['/\t/', '/'],
    ['/.//other.test/x', '/'],
    ['/a/..//other.test/x', '/'],
    ['/%2e//other.test/x', '/'],
    ['/%2E%2e//other.test/x', '/'],
    ['', '/'],
  ])('turns %j into %j', (next, want) => {
    const got = safeAuthNext(next)
    expect(got).toBe(want)
    expect(new URL(got, window.location.origin).origin).toBe(window.location.origin)
    expect(safeAuthNext(got)).toBe(got)
  })

  // Going on to the provider takes a click on our page.
  it.each([
    '/api/private/auth/oidc/start',
    '/api/private/auth/oidc/start?next=%2Fapp',
    '/api/private/auth/oidc',
    '/api/private/auth/oidc/',
    '/API/Private/auth/OIDC/start',
    '/api/private/auth/%6Fidc/start',
    '/api/private/auth/%6fIDC/start',
    '/api/private/auth/%256Fidc/start',
    '/api%2Fprivate%2fauth%2Foidc%2Fstart',
    '/api/private/auth/oidc%2Fstart',
    '/api/private/auth/oidc%5Cstart',
    '/api/private//auth///oidc/start',
    '/api/private/auth/x/../oidc/start',
    '/api/private/auth/x/%2e%2E/oidc/start',
    '/api/private/auth/x%2F..%2Foidc/start',
    '/app/../api/private/auth/oidc/start',
    '/api/private/auth/oidc/start%',
  ])('refuses %j', (next) => expect(safeAuthNext(next)).toBe('/'))

  it.each([
    '/api/private/auth/oidc-guide',
    '/api/private/integrations/callback?code=1',
    '/app/acme/api/private/auth/oidc',
    '/app/acme/100%/x%20y',
    '/login?next=%2Fapi%2Fprivate%2Fauth%2Foidc%2Fstart',
  ])('keeps %j', (next) => expect(safeAuthNext(next)).toBe(next))
})
