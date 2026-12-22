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
})
